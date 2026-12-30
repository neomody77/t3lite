package terminal

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/creack/pty"

	"t3lite.local/server/internal/runtimeipc"
)

const InternalPTYRunnerFlag = "--internal-pty-runner"

type ptyRunnerMeta struct {
	ThreadID             string            `json:"threadId"`
	TerminalID           string            `json:"terminalId"`
	Cwd                  string            `json:"cwd"`
	WorktreePath         any               `json:"worktreePath"`
	RuntimeEnv           map[string]string `json:"runtimeEnv,omitempty"`
	StopOnSettle         bool              `json:"stopOnSettle"`
	DroppedSequence      int               `json:"droppedSequence"`
	HasRunningSubprocess bool              `json:"hasRunningSubprocess"`
	RunnerPID            int               `json:"runnerPid"`
}

type ptyRunnerCmd struct {
	Type            string            `json:"type"`
	ThreadID        string            `json:"threadId,omitempty"`
	TerminalID      string            `json:"terminalId,omitempty"`
	Cwd             string            `json:"cwd,omitempty"`
	WorktreePath    any               `json:"worktreePath,omitempty"`
	Shell           string            `json:"shell,omitempty"`
	ShellArgs       []string          `json:"shellArgs,omitempty"`
	Env             map[string]string `json:"env,omitempty"`
	RuntimeEnv      map[string]string `json:"runtimeEnv,omitempty"`
	StopOnSettle    *bool             `json:"stopOnSettle,omitempty"`
	Cols            int               `json:"cols,omitempty"`
	Rows            int               `json:"rows,omitempty"`
	MaxHistoryBytes int               `json:"maxHistoryBytes,omitempty"`
	InitialHistory  string            `json:"initialHistory,omitempty"`
	InitialSequence int               `json:"initialSequence,omitempty"`
	Data            string            `json:"data,omitempty"`
	Binary          bool              `json:"binary,omitempty"`
}

type ptyRunnerEvent struct {
	Type       string         `json:"type"`
	Seq        int            `json:"seq"`
	Fields     map[string]any `json:"fields,omitempty"`
	History    string         `json:"history,omitempty"`
	UpdatedAt  string         `json:"updatedAt,omitempty"`
	Status     string         `json:"status,omitempty"`
	ExitCode   any            `json:"exitCode,omitempty"`
	ExitSignal any            `json:"exitSignal,omitempty"`
	Cols       int            `json:"cols,omitempty"`
	Rows       int            `json:"rows,omitempty"`
	Subprocess bool           `json:"hasRunningSubprocess,omitempty"`
}

type ptyRunner struct {
	sockPath string
	ln       net.Listener

	mu              sync.Mutex
	writeMu         sync.Mutex
	started         bool
	stopping        bool
	thread          string
	id              string
	cwd             string
	worktree        any
	runtimeEnv      map[string]string
	stopOnSettle    bool
	maxHistoryBytes int
	cols            int
	rows            int
	status          string
	pid             int
	history         string
	droppedSequence int
	exitCode        any
	exitSignal      any
	sequence        int
	updated         string
	cmd             *exec.Cmd
	ptmx            *os.File
	done            chan struct{}
	exitTimer       *time.Timer
	startTimer      *time.Timer

	attachMu   sync.Mutex
	attachConn net.Conn
	attachEnc  *json.Encoder

	shutdownOnce sync.Once
	shutdownCh   chan struct{}
}

func RunPTYRunner(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("t3lite-pty-runner", flag.ContinueOnError)
	sockPath := fs.String("socket", "", "unix socket path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*sockPath) == "" {
		return errors.New("pty runner requires --socket")
	}
	signal.Ignore(syscall.SIGHUP)
	ln, err := runtimeipc.ListenUnix(*sockPath)
	if err != nil {
		return err
	}
	r := &ptyRunner{
		sockPath:        *sockPath,
		ln:              ln,
		maxHistoryBytes: 512 * 1024,
		cols:            80,
		rows:            24,
		status:          "pending",
		updated:         now(),
		done:            make(chan struct{}),
		shutdownCh:      make(chan struct{}),
	}
	r.startTimer = time.AfterFunc(10*time.Second, func() {
		r.mu.Lock()
		started := r.started
		r.mu.Unlock()
		if !started {
			r.shutdown()
		}
	})
	defer r.cleanup()

	go func() {
		select {
		case <-ctx.Done():
			r.stopProcess()
			r.shutdown()
		case <-r.shutdownCh:
		}
	}()

	for {
		conn, acceptErr := ln.Accept()
		if acceptErr != nil {
			select {
			case <-r.shutdownCh:
				return nil
			default:
				if errors.Is(acceptErr, net.ErrClosed) {
					return nil
				}
				return acceptErr
			}
		}
		go r.handleConn(conn)
	}
}

func (r *ptyRunner) cleanup() {
	r.mu.Lock()
	if r.startTimer != nil {
		r.startTimer.Stop()
	}
	if r.exitTimer != nil {
		r.exitTimer.Stop()
	}
	r.mu.Unlock()
	r.attachMu.Lock()
	if r.attachConn != nil {
		_ = r.attachConn.Close()
		r.attachConn = nil
		r.attachEnc = nil
	}
	r.attachMu.Unlock()
	_ = r.ln.Close()
	_ = os.Remove(r.sockPath)
}

func (r *ptyRunner) shutdown() {
	r.shutdownOnce.Do(func() {
		close(r.shutdownCh)
		_ = r.ln.Close()
	})
}

func (r *ptyRunner) foregroundGroupLocked() int {
	if r.ptmx == nil {
		return 0
	}
	var group int32
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, r.ptmx.Fd(), uintptr(syscall.TIOCGPGRP), uintptr(unsafe.Pointer(&group)))
	if errno != 0 {
		return 0
	}
	return int(group)
}

func (r *ptyRunner) hasRunningSubprocessLocked() bool {
	if r.status != "running" || r.pid <= 0 {
		return false
	}
	fg := r.foregroundGroupLocked()
	return fg > 0 && fg != r.pid
}

func (r *ptyRunner) snapshotLocked() map[string]any {
	var pid any
	if r.status == "running" && r.pid > 0 {
		pid = r.pid
	}
	return map[string]any{
		"threadId":     r.thread,
		"terminalId":   r.id,
		"cwd":          r.cwd,
		"worktreePath": r.worktree,
		"status":       r.status,
		"pid":          pid,
		"history":      r.history,
		"exitCode":     r.exitCode,
		"exitSignal":   r.exitSignal,
		"label":        r.id,
		"updatedAt":    r.updated,
		"sequence":     r.sequence,
		"cols":         r.cols,
		"rows":         r.rows,
	}
}

func (r *ptyRunner) metaLocked() ptyRunnerMeta {
	return ptyRunnerMeta{
		ThreadID:             r.thread,
		TerminalID:           r.id,
		Cwd:                  r.cwd,
		WorktreePath:         r.worktree,
		RuntimeEnv:           maps.Clone(r.runtimeEnv),
		StopOnSettle:         r.stopOnSettle,
		DroppedSequence:      r.droppedSequence,
		HasRunningSubprocess: r.hasRunningSubprocessLocked(),
		RunnerPID:            os.Getpid(),
	}
}

func (r *ptyRunner) pushEvent(ev ptyRunnerEvent) {
	r.attachMu.Lock()
	defer r.attachMu.Unlock()
	if r.attachEnc == nil {
		return
	}
	if err := r.attachEnc.Encode(map[string]any{
		"type":  "event",
		"event": ev,
	}); err != nil {
		_ = r.attachConn.Close()
		r.attachConn = nil
		r.attachEnc = nil
	}
}

func (r *ptyRunner) appendHistoryLocked(text string) {
	if r.droppedSequence != 0 {
		consumed := 0
		for consumed < len(text) && r.droppedSequence != 0 {
			r.droppedSequence = sequenceState(r.droppedSequence, text[consumed])
			consumed++
		}
		text = text[consumed:]
	}
	combined := r.history + text
	r.history = retainHistory(combined, r.maxHistoryBytes)
	if r.history == "" && len(combined) > r.maxHistoryBytes {
		for i := 0; i < len(combined); i++ {
			r.droppedSequence = sequenceState(r.droppedSequence, combined[i])
		}
	}
}

func (r *ptyRunner) startSession(req ptyRunnerCmd) (map[string]any, ptyRunnerMeta, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.started {
		return r.snapshotLocked(), r.metaLocked(), nil
	}
	if strings.TrimSpace(req.ThreadID) == "" || strings.TrimSpace(req.TerminalID) == "" || strings.TrimSpace(req.Cwd) == "" {
		return nil, ptyRunnerMeta{}, errors.New("threadId, terminalId and cwd are required")
	}
	shell := req.Shell
	if shell == "" {
		shell = defaultShell(accountShell)
	}
	cols, rows := req.Cols, req.Rows
	if cols < 1 || cols > 1000 {
		cols = 80
	}
	if rows < 1 || rows > 500 {
		rows = 24
	}
	maxHist := req.MaxHistoryBytes
	if maxHist <= 0 {
		maxHist = 512 * 1024
	}
	cmd := exec.Command(shell, req.ShellArgs...)
	cmd.Dir = req.Cwd
	env := map[string]string{}
	for _, v := range os.Environ() {
		if k, val, ok := strings.Cut(v, "="); ok {
			env[k] = val
		}
	}
	env["TERM"] = "xterm-256color"
	env["COLORTERM"] = "truecolor"
	for k, v := range req.Env {
		env[k] = v
	}
	env["SHELL"] = cmd.Path
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: uint16(cols), Rows: uint16(rows)})
	if err != nil {
		return nil, ptyRunnerMeta{}, fmt.Errorf("pty_spawn_failed: %w", err)
	}
	if r.startTimer != nil {
		r.startTimer.Stop()
	}
	r.started = true
	r.thread = req.ThreadID
	r.id = req.TerminalID
	r.cwd = req.Cwd
	r.worktree = req.WorktreePath
	r.runtimeEnv = maps.Clone(req.RuntimeEnv)
	if req.StopOnSettle != nil {
		r.stopOnSettle = *req.StopOnSettle
	}
	r.maxHistoryBytes = maxHist
	r.cols = cols
	r.rows = rows
	r.cmd = cmd
	r.ptmx = ptmx
	r.pid = cmd.Process.Pid
	r.status = "running"
	r.history = req.InitialHistory
	r.sequence = req.InitialSequence
	r.updated = now()
	go r.readLoop()
	return r.snapshotLocked(), r.metaLocked(), nil
}

func (r *ptyRunner) readLoop() {
	defer close(r.done)
	buf := make([]byte, 16*1024)
	pending := []byte{}
	for {
		n, err := r.ptmx.Read(buf)
		if n > 0 {
			pending = append(pending, buf[:n]...)
			text, rest := decodeChunk(pending, false)
			pending = rest
			if text != "" {
				r.mu.Lock()
				r.appendHistoryLocked(text)
				r.sequence++
				r.updated = now()
				ev := ptyRunnerEvent{
					Type:      "output",
					Seq:       r.sequence,
					Fields:    map[string]any{"data": text},
					UpdatedAt: r.updated,
					Status:    r.status,
				}
				r.mu.Unlock()
				r.pushEvent(ev)
			}
		}
		if err != nil {
			break
		}
	}
	_ = r.ptmx.Close()
	waitErr := r.cmd.Wait()

	var flushed *ptyRunnerEvent
	r.mu.Lock()
	if len(pending) > 0 {
		text := strings.ToValidUTF8(string(pending), "")
		r.appendHistoryLocked(text)
		r.sequence++
		r.updated = now()
		ev := ptyRunnerEvent{
			Type:      "output",
			Seq:       r.sequence,
			Fields:    map[string]any{"data": text},
			UpdatedAt: r.updated,
			Status:    r.status,
		}
		flushed = &ev
	}
	r.status = "exited"
	r.exitCode = 0
	r.exitSignal = nil
	if waitErr != nil {
		var exit *exec.ExitError
		if errors.As(waitErr, &exit) {
			if ws, ok := exit.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
				r.exitCode = nil
				r.exitSignal = int(ws.Signal())
			} else {
				r.exitCode = exit.ExitCode()
			}
		} else {
			r.status = "error"
			r.exitCode = nil
		}
	}
	r.sequence++
	r.updated = now()
	exitEv := ptyRunnerEvent{
		Type:       "exited",
		Seq:        r.sequence,
		Fields:     map[string]any{"exitCode": r.exitCode, "exitSignal": r.exitSignal},
		UpdatedAt:  r.updated,
		Status:     r.status,
		ExitCode:   r.exitCode,
		ExitSignal: r.exitSignal,
	}
	stopping := r.stopping
	if !stopping {
		r.exitTimer = time.AfterFunc(2*time.Minute, func() {
			r.shutdown()
		})
	}
	r.mu.Unlock()
	if flushed != nil {
		r.pushEvent(*flushed)
	}
	r.pushEvent(exitEv)
	if stopping {
		r.shutdown()
	}
}

func (r *ptyRunner) stopProcess() {
	r.mu.Lock()
	r.stopping = true
	if !r.started {
		r.mu.Unlock()
		return
	}
	pid := r.pid
	group := r.foregroundGroupLocked()
	ptmx := r.ptmx
	done := r.done
	r.mu.Unlock()

	select {
	case <-done:
		return
	default:
	}
	if group > 0 && group != pid {
		_ = syscall.Kill(-group, syscall.SIGTERM)
	}
	if pid > 0 {
		_ = syscall.Kill(-pid, syscall.SIGTERM)
	}
	if ptmx != nil {
		_ = ptmx.Close()
	}
	select {
	case <-done:
		return
	case <-time.After(750 * time.Millisecond):
	}
	if pid > 0 {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
	}
	<-done
}

func (r *ptyRunner) handleConn(conn net.Conn) {
	dec := json.NewDecoder(bufio.NewReader(conn))
	enc := json.NewEncoder(conn)
	var cmd ptyRunnerCmd
	if err := dec.Decode(&cmd); err != nil {
		_ = conn.Close()
		return
	}
	switch cmd.Type {
	case "start":
		snap, meta, err := r.startSession(cmd)
		if err != nil {
			_ = enc.Encode(map[string]any{"ok": false, "error": err.Error()})
			_ = conn.Close()
			return
		}
		_ = enc.Encode(map[string]any{"ok": true, "snapshot": snap, "meta": meta})
		_ = conn.Close()
	case "attach":
		// Hold both mutexes briefly so the snapshot and subsequent pushed events
		// cannot reorder or drop a byte across worker handoff.
		r.mu.Lock()
		if !r.started {
			r.mu.Unlock()
			_ = enc.Encode(map[string]any{"ok": false, "error": "terminal not started"})
			_ = conn.Close()
			return
		}
		r.attachMu.Lock()
		if r.attachConn != nil && r.attachConn != conn {
			_ = r.attachConn.Close()
		}
		r.attachConn = conn
		r.attachEnc = enc
		err := enc.Encode(map[string]any{
			"type":     "attached",
			"snapshot": r.snapshotLocked(),
			"meta":     r.metaLocked(),
		})
		r.attachMu.Unlock()
		r.mu.Unlock()
		if err != nil {
			_ = conn.Close()
			return
		}
		buf := make([]byte, 1)
		_, _ = conn.Read(buf)
		r.attachMu.Lock()
		if r.attachConn == conn {
			r.attachConn = nil
			r.attachEnc = nil
		}
		r.attachMu.Unlock()
		_ = conn.Close()
	case "write":
		r.mu.Lock()
		started := r.started
		status := r.status
		ptmx := r.ptmx
		r.mu.Unlock()
		if !started || status != "running" || ptmx == nil {
			_ = enc.Encode(map[string]any{"ok": false, "error": "terminal_not_running"})
			_ = conn.Close()
			return
		}
		b := ptyInput(cmd.Data, cmd.Binary)
		r.writeMu.Lock()
		_, err := ptmx.Write(b)
		r.writeMu.Unlock()
		if err != nil {
			_ = enc.Encode(map[string]any{"ok": false, "error": err.Error()})
		} else {
			_ = enc.Encode(map[string]any{"ok": true})
		}
		_ = conn.Close()
	case "resize":
		r.mu.Lock()
		if !r.started || r.status != "running" || r.ptmx == nil {
			r.mu.Unlock()
			_ = enc.Encode(map[string]any{"ok": false, "error": "terminal_not_running"})
			_ = conn.Close()
			return
		}
		if cmd.Cols < 1 || cmd.Cols > 1000 || cmd.Rows < 1 || cmd.Rows > 500 {
			r.mu.Unlock()
			_ = enc.Encode(map[string]any{"ok": false, "error": "invalid_size"})
			_ = conn.Close()
			return
		}
		if err := pty.Setsize(r.ptmx, &pty.Winsize{Cols: uint16(cmd.Cols), Rows: uint16(cmd.Rows)}); err != nil {
			r.mu.Unlock()
			_ = enc.Encode(map[string]any{"ok": false, "error": err.Error()})
			_ = conn.Close()
			return
		}
		r.cols = cmd.Cols
		r.rows = cmd.Rows
		sub := r.hasRunningSubprocessLocked()
		r.sequence++
		r.updated = now()
		seq := r.sequence
		ev := ptyRunnerEvent{
			Type:       "activity",
			Seq:        seq,
			Fields:     map[string]any{"hasRunningSubprocess": sub, "label": r.id, "cols": cmd.Cols, "rows": cmd.Rows},
			UpdatedAt:  r.updated,
			Status:     r.status,
			Cols:       cmd.Cols,
			Rows:       cmd.Rows,
			Subprocess: sub,
		}
		r.mu.Unlock()
		r.pushEvent(ev)
		_ = enc.Encode(map[string]any{"ok": true, "seq": seq, "hasRunningSubprocess": sub})
		_ = conn.Close()
	case "clear":
		r.mu.Lock()
		if !r.started {
			r.mu.Unlock()
			_ = enc.Encode(map[string]any{"ok": false, "error": "terminal_not_running"})
			_ = conn.Close()
			return
		}
		r.history = ""
		r.droppedSequence = 0
		r.sequence++
		r.updated = now()
		seq := r.sequence
		ev := ptyRunnerEvent{
			Type:      "cleared",
			Seq:       seq,
			UpdatedAt: r.updated,
			Status:    r.status,
		}
		r.mu.Unlock()
		r.pushEvent(ev)
		_ = enc.Encode(map[string]any{"ok": true, "seq": seq})
		_ = conn.Close()
	case "set_meta":
		r.mu.Lock()
		if cmd.StopOnSettle != nil {
			r.stopOnSettle = *cmd.StopOnSettle
		}
		r.mu.Unlock()
		_ = enc.Encode(map[string]any{"ok": true})
		_ = conn.Close()
	case "probe":
		r.mu.Lock()
		resp := map[string]any{
			"ok":                   true,
			"started":              r.started,
			"status":               r.status,
			"pid":                  r.pid,
			"hasRunningSubprocess": r.hasRunningSubprocessLocked(),
		}
		r.mu.Unlock()
		_ = enc.Encode(resp)
		_ = conn.Close()
	case "stop":
		r.stopProcess()
		_ = enc.Encode(map[string]any{"ok": true})
		_ = conn.Close()
		r.shutdown()
	default:
		_ = enc.Encode(map[string]any{"ok": false, "error": "unknown command"})
		_ = conn.Close()
	}
}
