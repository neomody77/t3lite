package turnrunner

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"t3lite.local/server/internal/provider"
	"t3lite.local/server/internal/runtimeipc"
)

type Manager struct {
	// Hosts with a durable outbox acknowledge done only after settlement commits.
	DeferDoneAck        bool
	OnControlRegistered func(string)
	baseDir             string
	runnerBin           string

	mu                  sync.Mutex
	sockets             map[string]string
	conns               map[string]net.Conn
	runnerPIDs          map[string]int
	detachingForUpgrade bool
	awaitingCommit      map[string]bool
}

func NewManager(baseDir, runnerBin string) *Manager {
	return &Manager{
		baseDir:        baseDir,
		runnerBin:      runnerBin,
		sockets:        make(map[string]string),
		conns:          make(map[string]net.Conn),
		runnerPIDs:     make(map[string]int),
		awaitingCommit: make(map[string]bool),
	}
}

func (m *Manager) isDetaching() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.detachingForUpgrade
}

func (m *Manager) DetachAllForUpgrade() {
	m.mu.Lock()
	m.detachingForUpgrade = true
	conns := make([]net.Conn, 0, len(m.conns))
	for _, c := range m.conns {
		conns = append(conns, c)
	}
	m.conns = make(map[string]net.Conn)
	m.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
}

func (m *Manager) ResumeFromUpgrade() {
	m.mu.Lock()
	m.detachingForUpgrade = false
	m.mu.Unlock()
}

func (m *Manager) StopAll() {
	m.mu.Lock()
	sockets := make(map[string]string, len(m.sockets))
	pids := make(map[string]int, len(m.runnerPIDs))
	for k, v := range m.sockets {
		sockets[k] = v
	}
	for k, v := range m.runnerPIDs {
		pids[k] = v
	}
	conns := make([]net.Conn, 0, len(m.conns))
	for _, c := range m.conns {
		conns = append(conns, c)
	}
	m.conns = make(map[string]net.Conn)
	m.mu.Unlock()

	for _, c := range conns {
		_ = c.Close()
	}
	for runID, sock := range sockets {
		if _, err := callRunner(sock, runnerCommand{Type: "interrupt", RunID: runID}, 2*time.Second); err != nil {
			if pid := pids[runID]; pid > 0 {
				_ = syscall.Kill(pid, syscall.SIGTERM)
			}
		}
	}
}

func callRunner(sockPath string, cmd runnerCommand, timeout time.Duration) (runnerFrame, error) {
	conn, err := net.DialTimeout("unix", sockPath, timeout)
	if err != nil {
		return runnerFrame{}, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(timeout))
	if err := json.NewEncoder(conn).Encode(cmd); err != nil {
		return runnerFrame{}, err
	}
	var resp runnerFrame
	if err := json.NewDecoder(bufio.NewReader(conn)).Decode(&resp); err != nil {
		return runnerFrame{}, err
	}
	if !resp.OK {
		if resp.Error == "" {
			resp.Error = "turn runner error"
		}
		return resp, errors.New(resp.Error)
	}
	return resp, nil
}

func waitForRunnerSocket(sockPath string, pid int, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		// A previous attempt can still be serving receipts on this path.
		// Before start the pong deliberately reports OK=false, but includes PID.
		pong, _ := callRunner(sockPath, runnerCommand{Type: "ping"}, 200*time.Millisecond)
		if pong.Type == "pong" && pong.RunnerPID == pid {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out waiting for turn runner %d", pid)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func (m *Manager) sockForRun(runID string) (string, error) {
	m.mu.Lock()
	if sock := m.sockets[runID]; sock != "" {
		m.mu.Unlock()
		return sock, nil
	}
	m.mu.Unlock()
	return runtimeipc.RunSocket(m.baseDir, runID)
}

func (m *Manager) Probe(runID string) bool {
	sockPath, err := runtimeipc.RunSocket(m.baseDir, runID)
	if err != nil {
		return false
	}
	resp, err := callRunner(sockPath, runnerCommand{Type: "ping"}, 400*time.Millisecond)
	if err != nil || (resp.RunID != "" && resp.RunID != runID) {
		return false
	}
	m.mu.Lock()
	m.sockets[runID] = sockPath
	if resp.RunnerPID > 0 {
		m.runnerPIDs[runID] = resp.RunnerPID
	}
	m.mu.Unlock()
	return true
}

func (m *Manager) StartAndRun(ctx context.Context, req StartRequest, emit func(seq int64, ev provider.Event) error) error {
	return m.StartAndRunBatch(ctx, req, func(batch []SequencedEvent) error {
		if emit == nil {
			return nil
		}
		for _, ev := range batch {
			if err := emit(ev.Seq, ev.Event); err != nil {
				return err
			}
		}
		return nil
	})
}

func (m *Manager) StartAndRunBatch(ctx context.Context, req StartRequest, emitBatch func([]SequencedEvent) error) error {
	sockPath, err := runtimeipc.RunSocket(m.baseDir, req.RunID)
	if err != nil {
		return err
	}
	cmd := exec.Command(m.runnerBin, InternalTurnRunnerFlag, "--base-dir", m.baseDir, "--socket", sockPath)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	if err := cmd.Start(); err != nil {
		return err
	}
	pid := cmd.Process.Pid
	_ = cmd.Process.Release()

	if err := waitForRunnerSocket(sockPath, pid, 5*time.Second); err != nil {
		_ = syscall.Kill(pid, syscall.SIGTERM)
		return err
	}
	resp, err := callRunner(sockPath, runnerCommand{Type: "start", Start: &req}, 5*time.Second)
	if err != nil {
		_ = syscall.Kill(pid, syscall.SIGTERM)
		return err
	}
	if resp.RunnerPID > 0 {
		pid = resp.RunnerPID
	}
	m.mu.Lock()
	m.sockets[req.RunID] = sockPath
	m.runnerPIDs[req.RunID] = pid
	m.mu.Unlock()
	return m.streamAttach(ctx, req.RunID, sockPath, 0, emitBatch)
}

func (m *Manager) ReattachAndRun(ctx context.Context, runID string, afterSeq int64, emit func(seq int64, ev provider.Event) error) error {
	return m.ReattachAndRunBatch(ctx, runID, afterSeq, func(batch []SequencedEvent) error {
		if emit == nil {
			return nil
		}
		for _, ev := range batch {
			if err := emit(ev.Seq, ev.Event); err != nil {
				return err
			}
		}
		return nil
	})
}

func (m *Manager) ReattachAndRunBatch(ctx context.Context, runID string, afterSeq int64, emitBatch func([]SequencedEvent) error) error {
	sockPath, err := runtimeipc.RunSocket(m.baseDir, runID)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.sockets[runID] = sockPath
	m.mu.Unlock()
	return m.streamAttach(ctx, runID, sockPath, afterSeq, emitBatch)
}

type readFrame struct {
	frame runnerFrame
	err   error
}

func (m *Manager) streamAttach(ctx context.Context, runID, sockPath string, afterSeq int64, emitBatch func([]SequencedEvent) error) error {
	conn, err := net.DialTimeout("unix", sockPath, 2*time.Second)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(conn)
	var writeMu sync.Mutex
	if err := enc.Encode(runnerCommand{Type: "attach", AfterSeq: afterSeq}); err != nil {
		_ = conn.Close()
		return err
	}
	m.mu.Lock()
	if m.detachingForUpgrade {
		m.mu.Unlock()
		_ = conn.Close()
		return ErrDetachedForUpgrade
	}
	m.conns[runID] = conn
	m.mu.Unlock()

	defer func() {
		m.mu.Lock()
		if m.conns[runID] == conn {
			delete(m.conns, runID)
		}
		m.mu.Unlock()
		_ = conn.Close()
	}()

	stopWatch := make(chan struct{})
	defer close(stopWatch)
	go func() {
		select {
		case <-ctx.Done():
			if m.isDetaching() {
				_ = conn.Close()
				return
			}
			_, _ = callRunner(sockPath, runnerCommand{Type: "interrupt", RunID: runID}, 2*time.Second)
			timer := time.NewTimer(3 * time.Second)
			select {
			case <-stopWatch:
				timer.Stop()
			case <-timer.C:
				_ = conn.Close()
			}
		case <-stopWatch:
		}
	}()

	dec := json.NewDecoder(bufio.NewReaderSize(conn, 64<<10))
	framesCh := make(chan readFrame, 512)
	go func() {
		defer close(framesCh)
		for {
			var frame runnerFrame
			if err := dec.Decode(&frame); err != nil {
				select {
				case framesCh <- readFrame{err: err}:
				case <-stopWatch:
				}
				return
			}
			select {
			case framesCh <- readFrame{frame: frame}:
			case <-stopWatch:
				return
			}
		}
	}()

	var pending *readFrame
	for {
		var item readFrame
		if pending != nil {
			item = *pending
			pending = nil
		} else {
			var ok bool
			item, ok = <-framesCh
			if !ok {
				if m.isDetaching() {
					return ErrDetachedForUpgrade
				}
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return io.EOF
			}
		}
		if item.err != nil {
			if m.isDetaching() {
				return ErrDetachedForUpgrade
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return item.err
		}
		switch item.frame.Type {
		case "event":
			raw := []SequencedEvent{{Seq: item.frame.Seq, Event: item.frame.Event}}
		drain:
			for len(raw) < 512 {
				select {
				case next, ok := <-framesCh:
					if !ok {
						break drain
					}
					if next.err != nil || next.frame.Type != "event" {
						n := next
						pending = &n
						break drain
					}
					raw = append(raw, SequencedEvent{Seq: next.frame.Seq, Event: next.frame.Event})
				default:
					break drain
				}
			}
			coalesced, maxSeq := coalesceWireBatch(raw)
			if emitBatch != nil {
				if err := emitBatch(coalesced); err != nil {
					if m.isDetaching() {
						return ErrDetachedForUpgrade
					}
					_, _ = callRunner(sockPath, runnerCommand{Type: "interrupt", RunID: runID}, 2*time.Second)
					return err
				}
			}
			writeMu.Lock()
			_ = enc.Encode(runnerCommand{Type: "ack", Seq: maxSeq})
			writeMu.Unlock()
		case "done":
			m.mu.Lock()
			m.awaitingCommit[runID] = true
			m.mu.Unlock()
			if !m.DeferDoneAck {
				m.AckDone(runID)
			}
			if item.frame.Cancelled {
				return context.Canceled
			}
			if item.frame.Error != "" {
				return errors.New(item.frame.Error)
			}
			return nil
		case "error":
			if m.isDetaching() {
				return ErrDetachedForUpgrade
			}
			return errors.New(item.frame.Error)
		}
	}
}

func (m *Manager) AckDone(runID string) {
	m.mu.Lock()
	if !m.awaitingCommit[runID] {
		m.mu.Unlock()
		return
	}
	delete(m.awaitingCommit, runID)
	sock := m.sockets[runID]
	delete(m.sockets, runID)
	delete(m.runnerPIDs, runID)
	m.mu.Unlock()
	if sock != "" {
		_, _ = callRunner(sock, runnerCommand{Type: "ack_done"}, 2*time.Second)
	}
}

func (m *Manager) AckControl(runID, effectID string) {
	if sock, err := m.sockForRun(runID); err == nil {
		_, _ = callRunner(sock, runnerCommand{Type: "ack_control", EffectID: effectID}, 2*time.Second)
	}
}

func (m *Manager) Respond(runID, requestID string, result map[string]any) error {
	sockPath, err := m.sockForRun(runID)
	if err != nil {
		return err
	}
	_, err = callRunner(sockPath, runnerCommand{
		Type:      "respond",
		RunID:     runID,
		RequestID: requestID,
		Result:    result,
	}, 5*time.Second)
	return err
}

func (m *Manager) Steer(ctx context.Context, runID string, req provider.Request) error {
	return m.SteerEffect(ctx, runID, "", req)
}

func (m *Manager) RespondEffect(ctx context.Context, runID, effectID, requestID string, result map[string]any) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return m.control(ctx, runID, runnerCommand{Type: "respond", EffectID: effectID, RunID: runID, RequestID: requestID, Result: result}, nil)
}

func (m *Manager) ObserveControl(ctx context.Context, runID, effectID string, submitted func()) error {
	return m.control(ctx, runID, runnerCommand{Type: "observe", EffectID: effectID}, submitted)
}

func (m *Manager) SteerEffect(ctx context.Context, runID, effectID string, req provider.Request) error {
	return m.control(ctx, runID, runnerCommand{
		Type: "steer", EffectID: effectID,
		Steer: &SteerPayload{
			RunID:              runID,
			ThreadID:           req.ThreadID,
			ProviderInstanceID: req.ProviderInstanceID,
			Prompt:             req.Prompt,
			Context:            req.Context,
			Attachments:        req.Attachments,
		},
	}, req.OnSteerSubmitted)
}

func (m *Manager) control(ctx context.Context, runID string, cmd runnerCommand, submitted func()) error {
	sockPath, err := m.sockForRun(runID)
	if err != nil {
		return err
	}
	conn, err := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "unix", sockPath)
	if err != nil {
		if cmd.Type == "steer" {
			return fmt.Errorf("%w: %w", provider.ErrSteerNotDelivered, err)
		}
		return err
	}
	defer conn.Close()
	stopWatch := make(chan struct{})
	defer close(stopWatch)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-stopWatch:
		}
	}()
	_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if err := json.NewEncoder(conn).Encode(cmd); err != nil {
		return err
	}
	if d, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(d)
	} else {
		_ = conn.SetDeadline(time.Time{})
	}
	dec := json.NewDecoder(bufio.NewReader(conn))
	for {
		var frame runnerFrame
		if err := dec.Decode(&frame); err != nil {
			return err
		}
		if frame.Type == "control_registered" {
			if m.OnControlRegistered != nil {
				m.OnControlRegistered(cmd.EffectID)
			}
			continue
		}
		if frame.Type == "steer_submitted" {
			if submitted != nil {
				submitted()
			}
			continue
		}
		if frame.Type == "steer_result" || frame.Type == "result" {
			if !frame.OK {
				if frame.Error == "" {
					frame.Error = "control failed"
				}
				if frame.NotDelivered {
					return fmt.Errorf("%w: %s", provider.ErrSteerNotDelivered, frame.Error)
				}
				return errors.New(frame.Error)
			}
			return nil
		}
	}
}

func (m *Manager) StopSubagent(ctx context.Context, runID, targetID string) error {
	sockPath, err := m.sockForRun(runID)
	if err != nil {
		return err
	}
	timeout := 15 * time.Second
	if d, ok := ctx.Deadline(); ok {
		if remaining := time.Until(d); remaining > 0 && remaining < timeout {
			timeout = remaining
		}
	}
	_, err = callRunner(sockPath, runnerCommand{
		Type:     "stop_subagent",
		RunID:    runID,
		TargetID: targetID,
	}, timeout)
	return err
}
