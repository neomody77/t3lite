package terminal

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
	"unicode/utf8"
	"unsafe"

	"github.com/creack/pty"
)

type Config struct {
	BaseDir                    string
	Emit                       func(map[string]any)
	Shell                      string
	ShellArgs                  []string
	MaxHistoryBytes            int
	MaxSubscriptionBytes       int
	RunnerBinary               string
	ResolveProviderEnvironment func(context.Context, string, map[string]string) (map[string]string, bool, error)
}
type Error struct {
	Tag                string
	Category           string
	ThreadID           string
	TerminalID         string
	Cwd                string
	Cause              error
	PID                int
	Cols               int
	Rows               int
	ProviderInstanceID string
}

func (e *Error) Error() string { return e.Tag + ": " + e.Category }
func (e *Error) Unwrap() error { return e.Cause }
func (e *Error) Wire() map[string]any {
	out := map[string]any{"_tag": e.Tag, "message": e.Error(), "threadId": e.ThreadID, "terminalId": e.TerminalID, "cwd": e.Cwd}
	if e.Cause != nil {
		out["cause"] = map[string]any{"name": "Error", "message": e.Category}
	}
	switch e.Tag {
	case "TerminalWriteError":
		out["terminalPid"] = e.PID
	case "TerminalResizeError":
		out["terminalPid"] = e.PID
		out["cols"] = e.Cols
		out["rows"] = e.Rows
	case "TerminalProviderInstanceNotFoundError", "TerminalProviderEnvironmentError":
		out["providerInstanceId"] = e.ProviderInstanceID
	}
	return out
}

type session struct {
	thread, id, cwd      string
	worktree             any
	runtimeEnv           map[string]string
	cmd                  *exec.Cmd
	ptmx                 *os.File
	remote               *remoteSession
	pid                  int
	status               string
	history              string
	droppedSequence      int
	exitCode, exitSignal any
	cols, rows, sequence int
	updated              string
	done                 chan struct{}
	closed               bool
	stopOnSettle         bool
	writeMu              sync.Mutex
}
type Manager struct {
	admission sync.RWMutex
	mu        sync.Mutex
	config    Config
	sessions  map[string]*session
	// A closed terminal remains known to reconnecting clients even when its history was deleted.
	closedHistory map[string]string
	subs          map[*subscription]struct{}
	closed        bool
	events        []map[string]any
	eventBytes    int
	cond          *sync.Cond
	emitDone      chan struct{}
	shutdown      chan struct{}
	subWG         sync.WaitGroup
}

func New(c Config) (*Manager, error) {
	if c.BaseDir == "" {
		c.BaseDir = "."
	}
	base, e := filepath.Abs(c.BaseDir)
	if e != nil {
		return nil, e
	}
	st, e := os.Stat(base)
	if e != nil {
		return nil, e
	}
	if !st.IsDir() {
		return nil, fmt.Errorf("base directory is not a directory")
	}
	c.BaseDir = base
	if c.Shell == "" && c.ShellArgs == nil {
		c.ShellArgs = []string{"-i"}
	}
	if c.MaxHistoryBytes <= 0 {
		c.MaxHistoryBytes = 512 * 1024
	}
	if c.MaxSubscriptionBytes <= 0 {
		c.MaxSubscriptionBytes = DefaultMaxSubscriptionBytes
	}
	m := &Manager{config: c, sessions: map[string]*session{}, closedHistory: map[string]string{}, subs: map[*subscription]struct{}{}, emitDone: make(chan struct{}), shutdown: make(chan struct{})}
	m.cond = sync.NewCond(&m.mu)
	go m.emitLoop()
	return m, nil
}

var methods = []string{"terminal.open", "terminal.attach", "terminal.observe", "terminal.write", "terminal.resize", "terminal.clear", "terminal.close", "terminal.getSnapshot", "subscribeTerminalMetadata"}

func Methods() []string { return append([]string(nil), methods...) }
func HasMethod(method string) bool {
	for _, m := range methods {
		if m == method {
			return true
		}
	}
	return false
}
func (m *Manager) Methods() []string                { return Methods() }
func (m *Manager) HasMethod(method string) bool     { return HasMethod(method) }
func stringValue(p map[string]any, k string) string { v, _ := p[k].(string); return v }
func boolValue(p map[string]any, k string) bool     { v, _ := p[k].(bool); return v }
func intValue(p map[string]any, k string, d int) int {
	switch v := p[k].(type) {
	case int:
		return v
	case float64:
		if float64(int(v)) == v {
			return int(v)
		}
	}
	return d
}
func key(thread, id string) string { return thread + "\x00" + id }
func now() string                  { return time.Now().UTC().Format(time.RFC3339Nano) }
func (s *session) snapshot(maxHistory int) map[string]any {
	var pid any
	if s.status == "running" && s.pid > 0 {
		pid = s.pid
	}
	history := s.history
	if maxHistory >= 0 {
		history = retainHistory(history, maxHistory)
	}
	return map[string]any{"threadId": s.thread, "terminalId": s.id, "cwd": s.cwd, "worktreePath": s.worktree, "status": s.status, "pid": pid, "history": history, "exitCode": s.exitCode, "exitSignal": s.exitSignal, "label": s.id, "updatedAt": s.updated, "sequence": s.sequence, "cols": s.cols, "rows": s.rows}
}
func (s *session) summary() map[string]any {
	x := s.snapshot(-1)
	delete(x, "history")
	delete(x, "sequence")
	delete(x, "cols")
	delete(x, "rows")
	x["hasRunningSubprocess"] = s.hasRunningSubprocess()
	return x
}
func foregroundGroup(s *session) int {
	if s.ptmx == nil {
		return 0
	}
	var group int32
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, s.ptmx.Fd(), uintptr(syscall.TIOCGPGRP), uintptr(unsafe.Pointer(&group)))
	if errno != 0 {
		return 0
	}
	return int(group)
}
func (s *session) hasRunningSubprocess() bool {
	if s.remote != nil {
		return s.status == "running" && s.remote.subprocess
	}
	return s.status == "running" && s.pid > 0 && foregroundGroup(s) > 0 && foregroundGroup(s) != s.pid
}
func (m *Manager) publishLocked(s *session, kind string, fields map[string]any) {
	s.sequence++
	s.updated = now()
	event := map[string]any{"threadId": s.thread, "terminalId": s.id, "type": kind, "sequence": s.sequence}
	for k, v := range fields {
		event[k] = v
	}
	if kind == "started" || kind == "restarted" {
		event["snapshot"] = s.snapshot(-1)
	}
	for sub := range m.subs {
		if sub.metadata {
			continue
		}
		if sub.thread == s.thread && sub.id == s.id {
			x := event
			if kind == "started" {
				x = map[string]any{"type": "snapshot", "snapshot": s.snapshot(-1)}
			}
			if !sub.enqueue(x) {
				delete(m.subs, sub)
			}
		}
	}
	if m.config.Emit != nil {
		m.events = append(m.events, event)
		if data, ok := event["data"].(string); ok {
			m.eventBytes += len(data)
		}
		m.cond.Signal()
	}
	if kind == "started" || kind == "restarted" || kind == "exited" || kind == "closed" || kind == "activity" {
		var meta map[string]any
		if kind == "closed" {
			meta = map[string]any{"type": "remove", "threadId": s.thread, "terminalId": s.id}
		} else {
			meta = map[string]any{"type": "upsert", "terminal": s.summary()}
		}
		for sub := range m.subs {
			if !sub.metadata {
				continue
			}
			if !sub.enqueue(meta) {
				delete(m.subs, sub)
			}
		}
	}
}
func (m *Manager) emitLoop() {
	defer close(m.emitDone)
	m.mu.Lock()
	defer m.mu.Unlock()
	for {
		for len(m.events) == 0 && !m.closed {
			m.cond.Wait()
		}
		if len(m.events) == 0 && m.closed {
			return
		}
		event := m.events[0]
		m.events[0] = nil
		m.events = m.events[1:]
		if data, ok := event["data"].(string); ok {
			m.eventBytes -= len(data)
		}
		m.cond.Broadcast()
		m.mu.Unlock()
		m.config.Emit(event)
		m.mu.Lock()
	}
}
func validateIDs(p map[string]any) (string, string, error) {
	thread, id := stringValue(p, "threadId"), stringValue(p, "terminalId")
	if strings.TrimSpace(thread) == "" || strings.ContainsRune(thread, 0) || strings.TrimSpace(id) == "" || len(utf16.Encode([]rune(id))) > 128 || strings.ContainsRune(id, 0) {
		return "", "", &Error{Tag: "TerminalSessionLookupError", Category: "invalid_terminal_identifiers", ThreadID: thread, TerminalID: id}
	}
	return thread, id, nil
}
func (m *Manager) lookup(p map[string]any) (*session, error) {
	thread, id, e := validateIDs(p)
	if e != nil {
		return nil, e
	}
	s, ok := m.sessions[key(thread, id)]
	if !ok {
		return nil, &Error{Tag: "TerminalSessionLookupError", Category: "terminal_not_found", ThreadID: thread, TerminalID: id}
	}
	return s, nil
}

// Both open and attach can release mu during provider resolution. Cover the
// entire operation, not the lifetime of the resulting subscription.
func (m *Manager) TryDrain() (func(), error) {
	if !m.admission.TryLock() {
		return nil, errors.New("terminal operation in progress")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.sessions {
		if s.status == "running" && s.remote == nil {
			m.admission.Unlock()
			return nil, errors.New("terminal is still running")
		}
	}
	return m.admission.Unlock, nil
}

func (m *Manager) Dispatch(ctx context.Context, method string, p map[string]any) (any, error) {
	if !m.admission.TryRLock() {
		return nil, errors.New("terminal manager is draining")
	}
	defer m.admission.RUnlock()
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	if !HasMethod(method) {
		return nil, &Error{Tag: "TerminalSessionLookupError", Category: "unsupported_method", ThreadID: stringValue(p, "threadId"), TerminalID: stringValue(p, "terminalId")}
	}
	if method == "terminal.close" {
		thread := stringValue(p, "threadId")
		if strings.TrimSpace(thread) == "" {
			return nil, &Error{Tag: "TerminalSessionLookupError", Category: "thread_required"}
		}
		m.closeSessions(thread, stringValue(p, "terminalId"), boolValue(p, "deleteHistory"), false)
		return nil, nil
	}
	if method == "terminal.open" {
		environment, err := m.launchEnvironment(ctx, p)
		if err != nil {
			return nil, err
		}
		m.mu.Lock()
		previous := m.sessions[key(stringValue(p, "threadId"), stringValue(p, "terminalId"))]
		s, err := m.openLocked(p, environment)
		if err != nil {
			m.mu.Unlock()
			return nil, err
		}
		snapshot := s.snapshot(intValue(p, "maxHistoryBytes", -1))
		m.mu.Unlock()
		// The retired PTY's reader needs the manager lock to finish.
		if previous != nil && previous != s {
			stop(previous)
		}
		return snapshot, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, &Error{Tag: "TerminalNotRunningError", Category: "manager_closed", ThreadID: stringValue(p, "threadId"), TerminalID: stringValue(p, "terminalId")}
	}
	if method == "subscribeTerminalMetadata" {
		return m.metadataLocked(), nil
	}
	if method == "terminal.attach" {
		return m.attachLocked(ctx, p)
	}
	s, e := m.lookup(p)
	if e != nil {
		return nil, e
	}
	switch method {
	case "terminal.getSnapshot":
		return s.snapshot(intValue(p, "maxHistoryBytes", -1)), nil
	case "terminal.observe":
		return map[string]any{"type": "snapshot", "snapshot": s.snapshot(-1)}, nil
	case "terminal.clear":
		if s.remote != nil {
			sock := s.remote.sockPath
			m.mu.Unlock()
			resp, err := callPTYRunner(sock, ptyRunnerCmd{Type: "clear"}, 2*time.Second)
			m.mu.Lock()
			if err != nil {
				return nil, &Error{Tag: "TerminalNotRunningError", Category: "terminal_clear_failed", ThreadID: s.thread, TerminalID: s.id, Cause: err}
			}
			seq := intValue(resp, "seq", s.remote.lastSeq)
			if seq > s.remote.lastSeq {
				s.remote.lastSeq = seq
				s.history = ""
				s.droppedSequence = 0
				m.publishLocked(s, "cleared", nil)
			}
			return nil, nil
		}
		s.history = ""
		s.droppedSequence = 0
		m.publishLocked(s, "cleared", nil)
		return nil, nil
	case "terminal.resize":
		if s.status != "running" {
			return nil, notRunning(s)
		}
		cols, rows := intValue(p, "cols", 0), intValue(p, "rows", 0)
		if cols < 1 || cols > 1000 || rows < 1 || rows > 500 {
			return nil, &Error{Tag: "TerminalResizeError", Category: "invalid_size", ThreadID: s.thread, TerminalID: s.id, PID: s.pid, Cols: s.cols, Rows: s.rows, Cause: errors.New("invalid terminal size")}
		}
		if s.remote != nil {
			sock := s.remote.sockPath
			m.mu.Unlock()
			resp, err := callPTYRunner(sock, ptyRunnerCmd{Type: "resize", Cols: cols, Rows: rows}, 2*time.Second)
			m.mu.Lock()
			if err != nil {
				return nil, &Error{Tag: "TerminalResizeError", Category: "pty_resize_failed", ThreadID: s.thread, TerminalID: s.id, Cause: err, PID: s.pid, Cols: cols, Rows: rows}
			}
			sub, _ := resp["hasRunningSubprocess"].(bool)
			seq := intValue(resp, "seq", s.remote.lastSeq)
			if seq > s.remote.lastSeq {
				s.remote.lastSeq = seq
				s.cols, s.rows = cols, rows
				s.remote.subprocess = sub
				m.publishLocked(s, "activity", map[string]any{"hasRunningSubprocess": sub, "label": s.id, "cols": cols, "rows": rows})
			}
			return nil, nil
		}
		if e := pty.Setsize(s.ptmx, &pty.Winsize{Cols: uint16(cols), Rows: uint16(rows)}); e != nil {
			return nil, &Error{Tag: "TerminalResizeError", Category: "pty_resize_failed", ThreadID: s.thread, TerminalID: s.id, Cause: e, PID: s.pid, Cols: cols, Rows: rows}
		}
		s.cols, s.rows = cols, rows
		m.publishLocked(s, "activity", map[string]any{"hasRunningSubprocess": s.hasRunningSubprocess(), "label": s.id, "cols": cols, "rows": rows})
		return nil, nil
	case "terminal.write":
		if s.status != "running" {
			return nil, notRunning(s)
		}
		data := stringValue(p, "data")
		if data == "" || len(utf16.Encode([]rune(data))) > 65536 {
			return nil, &Error{Tag: "TerminalWriteError", Category: "invalid_data", ThreadID: s.thread, TerminalID: s.id, PID: s.pid, Cause: errors.New("invalid terminal input")}
		}
		binary := boolValue(p, "binary")
		if s.remote != nil {
			sock := s.remote.sockPath
			m.mu.Unlock()
			s.writeMu.Lock()
			_, e = callPTYRunner(sock, ptyRunnerCmd{Type: "write", Data: data, Binary: binary}, 3*time.Second)
			s.writeMu.Unlock()
			m.mu.Lock()
			if e != nil {
				return nil, &Error{Tag: "TerminalWriteError", Category: "pty_write_failed", ThreadID: s.thread, TerminalID: s.id, Cause: e, PID: s.pid}
			}
			return nil, nil
		}
		b := ptyInput(data, binary)
		m.mu.Unlock()
		s.writeMu.Lock()
		_, e = s.ptmx.Write(b)
		s.writeMu.Unlock()
		m.mu.Lock()
		if e != nil {
			return nil, &Error{Tag: "TerminalWriteError", Category: "pty_write_failed", ThreadID: s.thread, TerminalID: s.id, Cause: e, PID: s.pid}
		}
		return nil, nil
	}
	return nil, &Error{Tag: "TerminalSessionLookupError", Category: "unsupported_operation", ThreadID: stringValue(p, "threadId"), TerminalID: stringValue(p, "terminalId")}
}
func notRunning(s *session) error {
	return &Error{Tag: "TerminalNotRunningError", Category: "terminal_not_running", ThreadID: s.thread, TerminalID: s.id}
}

var envKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func (m *Manager) attachLocked(ctx context.Context, p map[string]any) (map[string]any, error) {
	thread, id, err := validateIDs(p)
	if err != nil {
		return nil, err
	}
	k := key(thread, id)
	resume := boolValue(p, "resume")
	var env map[string]string
	for resolved := false; ; resolved = true {
		if m.closed {
			return nil, &Error{Tag: "TerminalNotRunningError", Category: "manager_closed", ThreadID: thread, TerminalID: id}
		}
		s := m.sessions[k]
		if s == nil {
			if _, closed := m.closedHistory[k]; resume && closed {
				return map[string]any{"type": "closed", "threadId": thread, "terminalId": id}, nil
			}
			if stringValue(p, "cwd") == "" {
				return nil, &Error{Tag: "TerminalSessionLookupError", Category: "terminal_not_found", ThreadID: thread, TerminalID: id}
			}
		} else if s.status == "running" || resume || !boolValue(p, "restartIfNotRunning") || stringValue(p, "cwd") == "" {
			if value, ok := p["stopOnSettle"].(bool); ok {
				s.stopOnSettle = value
				if s.remote != nil {
					sock := s.remote.sockPath
					m.mu.Unlock()
					_, _ = callPTYRunner(sock, ptyRunnerCmd{Type: "set_meta", StopOnSettle: &value}, 1*time.Second)
					m.mu.Lock()
				}
			}
			return snapshotFrame(s, p), nil
		}
		if resolved {
			s, err = m.openLocked(p, env)
			if err != nil {
				return nil, err
			}
			return snapshotFrame(s, p), nil
		}
		// Provider resolution may call back into the manager. Recheck the session after relocking.
		m.mu.Unlock()
		env, err = m.launchEnvironment(ctx, p)
		m.mu.Lock()
		if err != nil {
			return nil, err
		}
	}
}

func snapshotFrame(s *session, p map[string]any) map[string]any {
	return map[string]any{"type": "snapshot", "snapshot": s.snapshot(intValue(p, "maxHistoryBytes", -1))}
}

func (m *Manager) openLocked(p map[string]any, overrides map[string]string) (*session, error) {
	thread, id, e := validateIDs(p)
	if e != nil {
		return nil, e
	}
	if m.closed {
		return nil, &Error{Tag: "TerminalNotRunningError", Category: "manager_closed", ThreadID: thread, TerminalID: id}
	}
	old, exists := m.sessions[key(thread, id)]
	stopOnSettle, explicit := p["stopOnSettle"].(bool)
	if exists && !explicit {
		stopOnSettle = old.stopOnSettle
	}
	cwd := stringValue(p, "cwd")
	if cwd == "" && exists {
		cwd = old.cwd
	}
	if cwd == "" {
		return nil, &Error{Tag: "TerminalCwdNotFoundError", Category: "cwd_required", Cwd: cwd}
	}
	if !filepath.IsAbs(cwd) {
		cwd = filepath.Join(m.config.BaseDir, cwd)
	}
	var worktree any
	if value := stringValue(p, "worktreePath"); value != "" {
		worktree = value
	} else if _, specified := p["worktreePath"]; !specified && exists {
		worktree = old.worktree
	}
	cols, rows := 80, 24
	if exists {
		cols, rows = old.cols, old.rows
		if old.status == "running" && old.cwd == cwd && old.worktree == worktree && maps.Equal(old.runtimeEnv, overrides) {
			old.stopOnSettle = stopOnSettle
			if old.remote != nil {
				sock := old.remote.sockPath
				m.mu.Unlock()
				_, _ = callPTYRunner(sock, ptyRunnerCmd{Type: "set_meta", StopOnSettle: &stopOnSettle}, 1*time.Second)
				m.mu.Lock()
			}
			return old, nil
		}
	}
	st, e := os.Stat(cwd)
	if e != nil {
		tag := "TerminalCwdStatError"
		if errors.Is(e, os.ErrNotExist) {
			tag = "TerminalCwdNotFoundError"
		}
		return nil, &Error{Tag: tag, Category: "cwd_unavailable", Cwd: cwd, Cause: e}
	}
	if !st.IsDir() {
		return nil, &Error{Tag: "TerminalCwdNotDirectoryError", Category: "cwd_not_directory", Cwd: cwd}
	}
	cols, rows = intValue(p, "cols", cols), intValue(p, "rows", rows)
	if cols < 1 || cols > 1000 || rows < 1 || rows > 500 {
		return nil, &Error{Tag: "TerminalNotRunningError", Category: "invalid_size", ThreadID: thread, TerminalID: id, Cause: errors.New("invalid terminal size")}
	}
	if m.config.RunnerBinary != "" {
		return m.openRemoteLocked(p, thread, id, cwd, worktree, overrides, stopOnSettle, cols, rows, old, exists)
	}
	if m.config.Shell == "" {
		m.config.Shell = defaultShell(accountShell)
	}
	cmd := exec.Command(m.config.Shell, m.config.ShellArgs...)
	cmd.Dir = cwd
	env := map[string]string{}
	for _, v := range os.Environ() {
		if k, v, ok := strings.Cut(v, "="); ok {
			env[k] = v
		}
	}
	env["TERM"] = "xterm-256color"
	env["COLORTERM"] = "truecolor"
	for name, value := range overrides {
		env[name] = value
	}
	env["SHELL"] = cmd.Path
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	ptmx, e := pty.StartWithSize(cmd, &pty.Winsize{Cols: uint16(cols), Rows: uint16(rows)})
	if e != nil {
		return nil, &Error{Tag: "TerminalNotRunningError", Category: "pty_spawn_failed", ThreadID: thread, TerminalID: id, Cwd: cwd, Cause: e}
	}
	s := &session{thread: thread, id: id, cwd: cwd, worktree: worktree, runtimeEnv: maps.Clone(overrides), stopOnSettle: stopOnSettle, cmd: cmd, ptmx: ptmx, pid: cmd.Process.Pid, status: "running", cols: cols, rows: rows, updated: now(), done: make(chan struct{})}
	k := key(thread, id)
	s.history = m.closedHistory[k]
	delete(m.closedHistory, k)
	if exists {
		old.closed = true
		m.cond.Broadcast()
		s.sequence = old.sequence
	}
	m.sessions[k] = s
	m.publishLocked(s, "started", nil)
	go m.readLoop(s)
	return s, nil
}
func decodeChunk(data []byte, final bool) (string, []byte) {
	var out strings.Builder
	for len(data) > 0 {
		if !final && !utf8.FullRune(data) {
			break
		}
		r, size := utf8.DecodeRune(data)
		out.WriteRune(r)
		data = data[size:]
	}
	return out.String(), append([]byte(nil), data...)
}
func (m *Manager) readLoop(s *session) {
	defer close(s.done)
	buf := make([]byte, 16*1024)
	pending := []byte{}
	for {
		n, e := s.ptmx.Read(buf)
		if n > 0 {
			pending = append(pending, buf[:n]...)
			text, rest := decodeChunk(pending, false)
			pending = rest
			if text != "" {
				m.mu.Lock()
				for m.eventBytes >= 8*1024*1024 && !m.closed && !s.closed {
					m.cond.Wait()
				}
				if !s.closed {
					s.appendHistory(text, m.config.MaxHistoryBytes)
					m.publishLocked(s, "output", map[string]any{"data": text})
				}
				m.mu.Unlock()
			}
		}
		if e != nil {
			break
		}
	}
	s.ptmx.Close()
	e := s.cmd.Wait()
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(pending) > 0 && !s.closed {
		text := strings.ToValidUTF8(string(pending), "�")
		s.appendHistory(text, m.config.MaxHistoryBytes)
		m.publishLocked(s, "output", map[string]any{"data": text})
	}
	s.status = "exited"
	s.exitCode = 0
	s.exitSignal = nil
	if e != nil {
		var exit *exec.ExitError
		if errors.As(e, &exit) {
			if ws, ok := exit.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
				s.exitCode = nil
				s.exitSignal = int(ws.Signal())
			} else {
				s.exitCode = exit.ExitCode()
			}
		} else {
			s.status = "error"
			s.exitCode = nil
		}
	}
	if !s.closed {
		m.publishLocked(s, "exited", map[string]any{"exitCode": s.exitCode, "exitSignal": s.exitSignal})
	}
}

func (m *Manager) CloseThread(threadID string) {
	m.closeSessions(threadID, "", true, false)
}

func (m *Manager) StopOnSettle(thread string) {
	m.closeSessions(thread, "", false, true)
}

func (m *Manager) closeSessions(thread, id string, deleteHistory, settling bool) {
	m.mu.Lock()
	targets := []*session{}
	for _, s := range m.sessions {
		if s.thread == thread && (id == "" || s.id == id) && (!settling || s.stopOnSettle) {
			s.closed = true
			m.publishLocked(s, "closed", nil)
			m.closedHistory[key(s.thread, s.id)] = s.history
			delete(m.sessions, key(s.thread, s.id))
			targets = append(targets, s)
		}
	}
	if deleteHistory {
		for k := range m.closedHistory {
			if strings.HasPrefix(k, thread+"\x00") && (id == "" || k == key(thread, id)) {
				m.closedHistory[k] = ""
			}
		}
	}
	m.cond.Broadcast()
	m.mu.Unlock()
	for _, s := range targets {
		stop(s)
	}
}

func stop(s *session) {
	if s.remote != nil {
		stopRemote(s)
		return
	}
	select {
	case <-s.done:
		return
	default:
	}
	group := foregroundGroup(s)
	if group > 0 && group != s.pid {
		_ = syscall.Kill(-group, syscall.SIGTERM)
	}
	if s.cmd.Process != nil {
		_ = syscall.Kill(-s.pid, syscall.SIGTERM)
	}
	_ = s.ptmx.Close()
	select {
	case <-s.done:
		return
	case <-time.After(750 * time.Millisecond):
	}
	if s.cmd.Process != nil {
		_ = syscall.Kill(-s.pid, syscall.SIGKILL)
	}
	<-s.done
}
func (m *Manager) Close() error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	targets := []*session{}
	for _, s := range m.sessions {
		s.closed = true
		targets = append(targets, s)
	}
	m.sessions = map[string]*session{}
	for sub := range m.subs {
		sub.close()
		delete(m.subs, sub)
	}
	m.closed = true
	close(m.shutdown)
	m.cond.Broadcast()
	m.mu.Unlock()
	for _, s := range targets {
		stop(s)
	}
	m.subWG.Wait()
	<-m.emitDone
	return nil
}
func (m *Manager) metadataLocked() map[string]any {
	all := []map[string]any{}
	for _, s := range m.sessions {
		all = append(all, s.summary())
	}
	sort.Slice(all, func(i, j int) bool {
		return all[i]["threadId"].(string)+all[i]["terminalId"].(string) < all[j]["threadId"].(string)+all[j]["terminalId"].(string)
	})
	return map[string]any{"type": "snapshot", "terminals": all}
}

// Subscribe atomically queues the initial snapshot and subsequent events. Each
// subscriber has an independent byte budget and an ACK-independent delivery pump.
func (m *Manager) Subscribe(ctx context.Context, method string, p map[string]any) (<-chan map[string]any, error) {
	if !m.admission.TryRLock() {
		return nil, errors.New("terminal manager is draining")
	}
	defer m.admission.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, &Error{Tag: "TerminalNotRunningError", Category: "manager_closed", ThreadID: stringValue(p, "threadId"), TerminalID: stringValue(p, "terminalId")}
	}
	sub := newSubscription(m.config.MaxSubscriptionBytes)
	var initial map[string]any
	if method == "subscribeTerminalMetadata" {
		sub.metadata = true
		initial = m.metadataLocked()
	} else {
		var err error
		switch method {
		case "terminal.attach":
			initial, err = m.attachLocked(ctx, p)
		case "terminal.observe":
			var s *session
			s, err = m.lookup(p)
			if err == nil {
				initial = snapshotFrame(s, p)
			}
		default:
			return nil, &Error{Tag: "TerminalSessionLookupError", Category: "unsupported_subscription", ThreadID: stringValue(p, "threadId"), TerminalID: stringValue(p, "terminalId")}
		}
		if err != nil {
			return nil, err
		}
		sub.thread, sub.id = stringValue(p, "threadId"), stringValue(p, "terminalId")
	}
	if sub.enqueue(initial) {
		m.subs[sub] = struct{}{}
	}
	m.subWG.Add(1)
	go func() {
		defer func() {
			sub.close()
			m.mu.Lock()
			delete(m.subs, sub)
			m.mu.Unlock()
			close(sub.ch)
			close(sub.done)
			m.subWG.Done()
		}()
		sub.run(ctx, m.shutdown)
	}()
	return sub.ch, nil
}

// A retained suffix begins at both a UTF-8 code point and a complete escape-sequence boundary.
func retainHistory(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	cut := len(s) - maxBytes
	for cut < len(s) && !utf8.RuneStart(s[cut]) {
		cut++
	}
	state := 0
	for i := 0; i < len(s); i++ {
		if i >= cut && state == 0 {
			return s[i:]
		}
		state = sequenceState(state, s[i])
	}
	return ""
}
func sequenceState(state int, b byte) int {
	if b == 0x1b {
		return 1
	}
	if b == 0x18 || b == 0x1a {
		return 0
	}
	switch state {
	case 1:
		switch b {
		case '[':
			return 2
		case ']':
			return 3
		case 'P', 'X', '^', '_':
			return 4
		}
		if b >= 0x30 {
			return 0
		}
		if b >= 0x20 {
			return 5
		}
	case 2:
		if b >= 0x40 && b <= 0x7e {
			return 0
		}
	case 3:
		if b == 7 {
			return 0
		}
	case 5:
		if b >= 0x30 && b <= 0x7e {
			return 0
		}
	}
	return state
}
func (s *session) appendHistory(text string, limit int) {
	if s.droppedSequence != 0 {
		consumed := 0
		for consumed < len(text) && s.droppedSequence != 0 {
			s.droppedSequence = sequenceState(s.droppedSequence, text[consumed])
			consumed++
		}
		text = text[consumed:]
	}
	combined := s.history + text
	s.history = retainHistory(combined, limit)
	if s.history == "" && len(combined) > limit {
		for i := 0; i < len(combined); i++ {
			s.droppedSequence = sequenceState(s.droppedSequence, combined[i])
		}
	}
}
