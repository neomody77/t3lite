package turnrunner

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync"
	"t3lite.local/server/internal/runtimeipc"
	"testing"
	"time"

	"t3lite.local/server/internal/provider"
)

func TestControlHandoffReceiptsSurviveTerminalReplay(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	first := NewManager(base, exe)
	first.DeferDoneAck = true
	const rid = "handoff-receipts"
	ready := make(chan struct{})
	ended := make(chan error, 1)
	go func() {
		ended <- first.StartAndRun(ctx, StartRequest{RunID: rid, ThreadID: "thread", Prompt: "interactive", Cwd: base}, func(_ int64, ev provider.Event) error {
			if ev.Type == "approval.requested" {
				close(ready)
			}
			return nil
		})
	}()
	select {
	case <-ready:
	case err := <-ended:
		t.Fatalf("early exit: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := first.RespondEffect(ctx, rid, "approval", "req-1", map[string]any{"decision": "accept"}); err != nil {
		t.Fatal(err)
	}
	steerCtx, stop := context.WithCancel(ctx)
	defer stop()
	err = first.SteerEffect(steerCtx, rid, "input", provider.Request{Prompt: "delayed-ack", OnSteerSubmitted: stop})
	if err == nil {
		t.Fatal("expected original control socket to close before confirmation")
	}
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
	// Simulate a host exiting after reading done but before committing settlement.
	next := NewManager(base, exe)
	next.DeferDoneAck = true
	if !next.Probe(rid) {
		t.Fatal("uncommitted terminal result was discarded")
	}
	if err := next.ReattachAndRun(ctx, rid, 0, nil); err != nil {
		t.Fatal(err)
	}
	if err := next.SteerEffect(ctx, rid, "fresh", provider.Request{}); !errors.Is(err, provider.ErrSteerNotDelivered) {
		t.Fatalf("fresh steer to finished runner: %v", err)
	}
	next.AckDone(rid)
	if err := next.ObserveControl(ctx, rid, "missing", nil); err == nil || errors.Is(err, provider.ErrSteerNotDelivered) {
		t.Fatalf("missing receipt must be ambiguous: %v", err)
	}
	for _, id := range []string{"approval", "input"} {
		if err := next.ObserveControl(ctx, rid, id, nil); err != nil {
			t.Fatal(err)
		}
		next.AckControl(rid, id)
	}
}

func TestControlHandoffSocketOwnership(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run.sock")
	first, info, err := listenRunner(path)
	if err != nil {
		t.Fatal(err)
	}
	old := &turnRunner{ln: first, sockPath: path, sockInfo: info, shutdownCh: make(chan struct{})}
	old.cond = sync.NewCond(&old.mu)
	next, _, err := listenRunner(path)
	if err != nil {
		t.Fatal(err)
	}
	defer next.Close()
	old.shutdown()
	old.cleanup()
	conn, err := net.DialTimeout("unix", path, time.Second)
	if err != nil {
		t.Fatalf("old listener unlinked replacement: %v", err)
	}
	conn.Close()
}

func TestControlHandoffSealsMissingReceiptAndRegistersBeforeProviderAck(t *testing.T) {
	base := t.TempDir()
	path, err := runtimeipc.RunSocket(base, "r")
	if err != nil {
		t.Fatal(err)
	}
	ln, _, err := listenRunner(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	// Unbuffered so provider delivery cannot finish until explicitly released.
	backend := &fakeBackend{respCh: make(chan map[string]any)}
	r := &turnRunner{backend: backend, runID: "r", shutdownCh: make(chan struct{})}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go r.handleConn(conn)
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	m := NewManager(base, "")
	if err := m.ObserveControl(ctx, "r", "late", nil); err == nil {
		t.Fatal("missing receipt accepted")
	}
	m.AckControl("r", "late")
	registered := make(chan string, 2)
	m.OnControlRegistered = func(id string) { registered <- id }
	if err := m.RespondEffect(ctx, "r", "late", "req", nil); err == nil {
		t.Fatal("late response accepted")
	}
	done := make(chan error, 1)
	go func() { done <- m.RespondEffect(ctx, "r", "valid", "req", nil) }()
	select {
	case id := <-registered:
		if id != "valid" {
			t.Fatalf("sealed control registered: %s", id)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case <-backend.respCh:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestControlHandoffApprovalDeadlineIsBounded(t *testing.T) {
	base := t.TempDir()
	path, err := runtimeipc.RunSocket(base, "r")
	if err != nil {
		t.Fatal(err)
	}
	ln, _, err := listenRunner(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	m := NewManager(base, "")
	// A listener that never replies must not stall receipt settlement forever.
	if err := m.RespondEffect(ctx, "r", "timeout", "req", nil); err == nil || ctx.Err() != nil {
		t.Fatalf("approval had no independent deadline: %v", err)
	}
}
