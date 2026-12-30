package terminal

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"t3lite.local/server/internal/runtimeipc"
)

type remoteSession struct {
	sockPath   string
	runnerPID  int
	attachMu   sync.Mutex
	attachConn net.Conn
	subprocess bool
	detached   bool
	lastSeq    int
}

func dialUnixWithTimeout(sockPath string, timeout time.Duration) (net.Conn, error) {
	return net.DialTimeout("unix", sockPath, timeout)
}

func callPTYRunner(sockPath string, cmd ptyRunnerCmd, timeout time.Duration) (map[string]any, error) {
	conn, err := dialUnixWithTimeout(sockPath, timeout)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(timeout))
	if err := json.NewEncoder(conn).Encode(cmd); err != nil {
		return nil, err
	}
	var resp map[string]any
	if err := json.NewDecoder(bufio.NewReader(conn)).Decode(&resp); err != nil {
		return nil, err
	}
	if ok, _ := resp["ok"].(bool); !ok {
		msg, _ := resp["error"].(string)
		if msg == "" {
			msg = "pty runner error"
		}
		return resp, errors.New(msg)
	}
	return resp, nil
}

func waitForPTYRunnerSocket(sockPath string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		conn, err := dialUnixWithTimeout(sockPath, 200*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out waiting for pty runner socket: %w", err)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func (m *Manager) openRemoteLocked(p map[string]any, thread, id, cwd string, worktree any, overrides map[string]string, stopOnSettle bool, cols, rows int, old *session, exists bool) (*session, error) {
	sockPath, err := runtimeipc.TerminalSocket(m.config.BaseDir, thread, id)
	if err != nil {
		return nil, &Error{Tag: "TerminalNotRunningError", Category: "pty_spawn_failed", ThreadID: thread, TerminalID: id, Cwd: cwd, Cause: err}
	}
	// Avoid reusing a socket path owned by an unwinding previous session for the same key.
	if exists && old.remote != nil {
		stopRemote(old)
	}
	_ = os.Remove(sockPath)
	runnerCmd := exec.Command(m.config.RunnerBinary, InternalPTYRunnerFlag, "--socket", sockPath)
	runnerCmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	runnerCmd.Stdin = nil
	runnerCmd.Stdout = nil
	runnerCmd.Stderr = nil
	if err := runnerCmd.Start(); err != nil {
		return nil, &Error{Tag: "TerminalNotRunningError", Category: "pty_spawn_failed", ThreadID: thread, TerminalID: id, Cwd: cwd, Cause: err}
	}
	runnerPID := runnerCmd.Process.Pid
	_ = runnerCmd.Process.Release()

	if err := waitForPTYRunnerSocket(sockPath, 5*time.Second); err != nil {
		_ = syscall.Kill(runnerPID, syscall.SIGTERM)
		return nil, &Error{Tag: "TerminalNotRunningError", Category: "pty_spawn_failed", ThreadID: thread, TerminalID: id, Cwd: cwd, Cause: err}
	}

	if m.config.Shell == "" {
		m.config.Shell = defaultShell(accountShell)
	}
	k := key(thread, id)
	initialHistory := m.closedHistory[k]
	initialSeq := 0
	if exists {
		initialSeq = old.sequence
	}
	startResp, err := callPTYRunner(sockPath, ptyRunnerCmd{
		Type:            "start",
		ThreadID:        thread,
		TerminalID:      id,
		Cwd:             cwd,
		WorktreePath:    worktree,
		Shell:           m.config.Shell,
		ShellArgs:       m.config.ShellArgs,
		Env:             overrides,
		RuntimeEnv:      overrides,
		StopOnSettle:    &stopOnSettle,
		Cols:            cols,
		Rows:            rows,
		MaxHistoryBytes: m.config.MaxHistoryBytes,
		InitialHistory:  initialHistory,
		InitialSequence: initialSeq,
	}, 5*time.Second)
	if err != nil {
		_, _ = callPTYRunner(sockPath, ptyRunnerCmd{Type: "stop"}, 1*time.Second)
		_ = syscall.Kill(runnerPID, syscall.SIGTERM)
		return nil, &Error{Tag: "TerminalNotRunningError", Category: "pty_spawn_failed", ThreadID: thread, TerminalID: id, Cwd: cwd, Cause: err}
	}

	s, err := m.attachRemoteSession(sockPath, startResp, exists, old)
	if err != nil {
		_, _ = callPTYRunner(sockPath, ptyRunnerCmd{Type: "stop"}, 1*time.Second)
		_ = syscall.Kill(runnerPID, syscall.SIGTERM)
		return nil, &Error{Tag: "TerminalNotRunningError", Category: "pty_spawn_failed", ThreadID: thread, TerminalID: id, Cwd: cwd, Cause: err}
	}
	delete(m.closedHistory, k)
	if exists {
		old.closed = true
		m.cond.Broadcast()
	}
	m.sessions[k] = s
	m.publishLocked(s, "started", nil)
	return s, nil
}

func (m *Manager) attachRemoteSession(sockPath string, _ map[string]any, _ bool, _ *session) (*session, error) {
	conn, err := dialUnixWithTimeout(sockPath, 2*time.Second)
	if err != nil {
		return nil, err
	}
	if err := json.NewEncoder(conn).Encode(ptyRunnerCmd{Type: "attach"}); err != nil {
		_ = conn.Close()
		return nil, err
	}
	br := bufio.NewReader(conn)
	dec := json.NewDecoder(br)
	var header struct {
		Type     string         `json:"type"`
		Snapshot map[string]any `json:"snapshot"`
		Meta     ptyRunnerMeta  `json:"meta"`
		Error    string         `json:"error"`
	}
	if err := dec.Decode(&header); err != nil {
		_ = conn.Close()
		return nil, err
	}
	if header.Type != "attached" {
		_ = conn.Close()
		if header.Error == "" {
			header.Error = "unexpected attach response"
		}
		return nil, errors.New(header.Error)
	}
	snap := header.Snapshot
	status := stringValue(snap, "status")
	if status == "" {
		status = "running"
	}
	pid := intValue(snap, "pid", 0)
	s := &session{
		thread:          header.Meta.ThreadID,
		id:              header.Meta.TerminalID,
		cwd:             header.Meta.Cwd,
		worktree:        header.Meta.WorktreePath,
		runtimeEnv:      maps.Clone(header.Meta.RuntimeEnv),
		stopOnSettle:    header.Meta.StopOnSettle,
		status:          status,
		pid:             pid,
		history:         stringValue(snap, "history"),
		droppedSequence: header.Meta.DroppedSequence,
		exitCode:        snap["exitCode"],
		exitSignal:      snap["exitSignal"],
		cols:            intValue(snap, "cols", 80),
		rows:            intValue(snap, "rows", 24),
		sequence:        intValue(snap, "sequence", 0),
		updated:         stringValue(snap, "updatedAt"),
		done:            make(chan struct{}),
		remote: &remoteSession{
			sockPath:   sockPath,
			runnerPID:  header.Meta.RunnerPID,
			attachConn: conn,
			subprocess: header.Meta.HasRunningSubprocess,
			lastSeq:    intValue(snap, "sequence", 0),
		},
	}
	go m.remoteReadLoop(s, dec)
	return s, nil
}

func (m *Manager) remoteReadLoop(s *session, dec *json.Decoder) {
	defer close(s.done)
	defer func() {
		s.remote.attachMu.Lock()
		conn := s.remote.attachConn
		s.remote.attachConn = nil
		s.remote.attachMu.Unlock()
		if conn != nil {
			_ = conn.Close()
		}
	}()
	for {
		var frame struct {
			Type  string         `json:"type"`
			Event ptyRunnerEvent `json:"event"`
		}
		if err := dec.Decode(&frame); err != nil {
			m.mu.Lock()
			detached := s.remote.detached || s.closed || m.closed
			alreadyDone := s.status != "running"
			if !detached && !alreadyDone {
				s.status = "exited"
				s.exitCode = nil
				s.exitSignal = nil
				m.publishLocked(s, "exited", map[string]any{"exitCode": s.exitCode, "exitSignal": s.exitSignal})
			}
			m.mu.Unlock()
			return
		}
		if frame.Type != "event" {
			continue
		}
		ev := frame.Event
		retire := false
		m.mu.Lock()
		for m.eventBytes >= 8*1024*1024 && !m.closed && !s.closed && !s.remote.detached {
			m.cond.Wait()
		}
		if s.closed || s.remote.detached {
			m.mu.Unlock()
			return
		}
		if ev.Seq > s.remote.lastSeq {
			s.remote.lastSeq = ev.Seq
			if ev.UpdatedAt != "" {
				s.updated = ev.UpdatedAt
			}
			switch ev.Type {
			case "output":
				if data, ok := ev.Fields["data"].(string); ok && data != "" {
					s.appendHistory(data, m.config.MaxHistoryBytes)
					m.publishLocked(s, "output", map[string]any{"data": data})
				}
			case "activity":
				if ev.Cols > 0 {
					s.cols = ev.Cols
				}
				if ev.Rows > 0 {
					s.rows = ev.Rows
				}
				s.remote.subprocess = ev.Subprocess
				m.publishLocked(s, "activity", ev.Fields)
			case "cleared":
				s.history = ""
				s.droppedSequence = 0
				m.publishLocked(s, "cleared", nil)
			case "exited":
				s.status = ev.Status
				if s.status == "" {
					s.status = "exited"
				}
				s.exitCode = ev.ExitCode
				s.exitSignal = ev.ExitSignal
				m.publishLocked(s, "exited", map[string]any{"exitCode": s.exitCode, "exitSignal": s.exitSignal})
				retire = true
			}
		}
		m.mu.Unlock()
		if retire {
			go func(sock string) {
				_, _ = callPTYRunner(sock, ptyRunnerCmd{Type: "stop"}, 2*time.Second)
			}(s.remote.sockPath)
			return
		}
	}
}

func stopRemote(s *session) {
	if s.remote == nil {
		return
	}
	_, err := callPTYRunner(s.remote.sockPath, ptyRunnerCmd{Type: "stop"}, 2*time.Second)
	if err != nil && s.remote.runnerPID > 0 {
		_ = syscall.Kill(s.remote.runnerPID, syscall.SIGTERM)
		timer := time.NewTimer(750 * time.Millisecond)
		select {
		case <-s.done:
			timer.Stop()
		case <-timer.C:
			_ = syscall.Kill(s.remote.runnerPID, syscall.SIGKILL)
		}
	}
	s.remote.attachMu.Lock()
	conn := s.remote.attachConn
	s.remote.attachConn = nil
	s.remote.attachMu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
	<-s.done
}

func (m *Manager) Recover() error {
	if m.config.RunnerBinary == "" {
		return nil
	}
	dir, err := runtimeipc.TerminalSocketDir(m.config.BaseDir)
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sock") {
			continue
		}
		sockPath := filepath.Join(dir, entry.Name())
		if _, probeErr := callPTYRunner(sockPath, ptyRunnerCmd{Type: "probe"}, 500*time.Millisecond); probeErr != nil {
			_ = os.Remove(sockPath)
			continue
		}
		s, attachErr := m.attachRemoteSession(sockPath, nil, false, nil)
		if attachErr != nil {
			_ = os.Remove(sockPath)
			continue
		}
		m.mu.Lock()
		k := key(s.thread, s.id)
		if _, exists := m.sessions[k]; exists {
			s.remote.detached = true
			s.remote.attachMu.Lock()
			if s.remote.attachConn != nil {
				_ = s.remote.attachConn.Close()
			}
			s.remote.attachMu.Unlock()
			m.mu.Unlock()
			continue
		}
		m.sessions[k] = s
		exited := s.status != "running"
		m.mu.Unlock()
		if exited {
			go func(sock string) {
				_, _ = callPTYRunner(sock, ptyRunnerCmd{Type: "stop"}, 2*time.Second)
			}(sockPath)
		}
	}
	return nil
}

func (m *Manager) CloseForUpgrade() error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	var localTargets []*session
	var remoteTargets []*session
	for _, s := range m.sessions {
		s.closed = true
		if s.remote != nil {
			s.remote.detached = true
			s.remote.attachMu.Lock()
			conn := s.remote.attachConn
			s.remote.attachConn = nil
			s.remote.attachMu.Unlock()
			if conn != nil {
				_ = conn.Close()
			}
			remoteTargets = append(remoteTargets, s)
		} else {
			localTargets = append(localTargets, s)
		}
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
	for _, s := range localTargets {
		stop(s)
	}
	for _, s := range remoteTargets {
		<-s.done
	}
	m.subWG.Wait()
	<-m.emitDone
	return nil
}
