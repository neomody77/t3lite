package orchestration

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"t3lite.local/server/internal/store"
)

func TestConcurrentDispatchRetriesAndWorkerShutdown(t *testing.T) {
	started := make(chan struct{}, 32)
	var calls atomic.Int32
	var engine *Engine
	t.Cleanup(func() {
		if calls.Load() != 1 {
			t.Errorf("shutdown started queued work: %d executions", calls.Load())
		}
		if engine != nil {
			engine.mu.Lock()
			defer engine.mu.Unlock()
			if len(engine.running) != 0 {
				t.Errorf("Engine.Wait returned with %d owned workers", len(engine.running))
			}
		}
	})
	e, ctx := fixtureEngine(t, func(ctx context.Context, req RunRequest, emit func(RunEvent) error) error {
		calls.Add(1)
		started <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	})
	engine = e
	wake, unsub := e.Store.Subscribe()
	defer unsub()
	cmd := sendCommand("parallel-send", "one")
	start := make(chan struct{})
	type outcome struct {
		ack any
		err error
	}
	results := make(chan outcome, 32)
	var wg sync.WaitGroup
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			ack, err := e.Dispatch(ctx, cmd)
			results <- outcome{ack, err}
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	sequence := 0
	for result := range results {
		if result.err != nil {
			t.Fatal(result.err)
		}
		got := integer(Obj(result.ack)["sequence"])
		if sequence != 0 && got != sequence {
			t.Fatalf("receipt acknowledgement changed: %d / %d", sequence, got)
		}
		sequence = got
	}
	<-started
	conflict := sendCommand("parallel-send", "different-message")
	if _, err := e.Dispatch(ctx, conflict); !errors.Is(err, store.ErrReceiptConflict) {
		t.Fatalf("changed message bypassed receipt: %v", err)
	}
	if _, err := e.Dispatch(ctx, sendCommand("queued-send", "two")); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Dispatch(ctx, Object{"type": "thread.stop", "commandId": "stop", "threadId": "thread"}); err != nil {
		t.Fatal(err)
	}
	p := waitProjection(t, ctx, e, wake, func(p Object) bool {
		runs := Arr(p["runs"])
		return len(runs) == 2 && Obj(runs[0])["status"] == "interrupted" && Obj(runs[1])["status"] == "queued" && Obj(runs[1])["queueHeld"] == true
	})
	if calls.Load() != 1 || len(Arr(p["messages"])) != 2 {
		t.Fatalf("calls=%d messages=%d", calls.Load(), len(Arr(p["messages"])))
	}
	if ShellThread(p)["activeRunId"] != nil {
		t.Fatal("stopped queue remains active")
	}
}

func TestConcurrentDrainsSerializeQueuedRuns(t *testing.T) {
	started := make(chan RunRequest, 16)
	release := make(chan struct{})
	var active, overlap atomic.Int32
	e, ctx := fixtureEngine(t, func(ctx context.Context, req RunRequest, emit func(RunEvent) error) error {
		if active.Add(1) != 1 {
			overlap.Add(1)
		}
		defer active.Add(-1)
		started <- req
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-release:
			return emit(RunEvent{Type: "text.delta", Data: Object{"delta": req.Prompt}})
		}
	})
	wake, unsub := e.Store.Subscribe()
	defer unsub()
	for i := range 3 {
		cmd := sendCommand(fmt.Sprintf("send-%d", i), fmt.Sprintf("message-%d", i))
		cmd["text"] = fmt.Sprintf("prompt-%d", i)
		if _, err := e.Dispatch(ctx, cmd); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 3 {
		req := <-started
		if req.Prompt != fmt.Sprintf("prompt-%d", i) {
			t.Fatalf("queue reordered: run %d got %q", i, req.Prompt)
		}
		var drains sync.WaitGroup
		for range 16 {
			drains.Add(1)
			go func() {
				defer drains.Done()
				e.drainEffects(ctx)
			}()
		}
		drains.Wait()
		release <- struct{}{}
	}
	p := waitProjection(t, ctx, e, wake, func(p Object) bool {
		runs := Arr(p["runs"])
		return len(runs) == 3 && Obj(runs[2])["status"] == "completed"
	})
	if overlap.Load() != 0 || active.Load() != 0 {
		t.Fatalf("provider overlap=%d active=%d", overlap.Load(), active.Load())
	}
	if len(Arr(p["messages"])) != 6 {
		t.Fatalf("duplicate or missing queued execution: %d messages", len(Arr(p["messages"])))
	}
	for _, v := range Arr(p["runs"]) {
		if Obj(v)["status"] != "completed" {
			t.Fatalf("unfinished queued run: %v", v)
		}
	}
	effects, err := e.Store.Effects(ctx)
	if err != nil || len(effects) != 0 {
		t.Fatalf("queue left effects: %v / %v", effects, err)
	}
}

func TestRecoveryInterruptsClaimedRunAndContinuesPendingQueue(t *testing.T) {
	base := t.TempDir()
	s, err := store.Open(base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e := New(s)
	if _, err := e.MutateProject(ctx, Object{"type": "project.create", "commandId": "project", "projectId": "project", "workspaceRoot": t.TempDir(), "title": "Project"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Dispatch(ctx, Object{"type": "thread.create", "commandId": "thread", "threadId": "thread", "projectId": "project", "title": "Thread", "modelSelection": Object{"instanceId": "codex", "model": "fixture"}}); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		if _, err := e.Dispatch(ctx, sendCommand(fmt.Sprintf("send-%d", i), fmt.Sprintf("message-%d", i))); err != nil {
			t.Fatal(err)
		}
	}
	claimed, err := s.ClaimEffect(ctx, "run:thread:thread:ordinal:1")
	if err != nil || !claimed {
		t.Fatalf("claim before crash: %v / %v", claimed, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = store.Open(base)
	if err != nil {
		t.Fatal(err)
	}
	e = New(s)
	var calls atomic.Int32
	e.Runner = func(ctx context.Context, req RunRequest, emit func(RunEvent) error) error {
		calls.Add(1)
		if req.RunID != "run:thread:thread:ordinal:2" {
			return fmt.Errorf("replayed claimed run: %s", req.RunID)
		}
		return emit(RunEvent{Type: "text.delta", Data: Object{"delta": "recovered"}})
	}
	wake, unsub := s.Subscribe()
	defer unsub()
	if err := e.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); e.Wait() })
	p := waitProjection(t, ctx, e, wake, func(p Object) bool {
		runs := Arr(p["runs"])
		return len(runs) == 2 && Obj(runs[1])["status"] == "completed"
	})
	if Obj(Arr(p["runs"])[0])["status"] != "interrupted" || calls.Load() != 1 {
		t.Fatalf("recovery replayed lost provider: calls=%d runs=%v", calls.Load(), p["runs"])
	}
	if len(Arr(p["messages"])) != 3 || ShellThread(p)["activeRunId"] != nil {
		t.Fatalf("invalid recovered projection: %v", p)
	}
	effects, err := s.Effects(ctx)
	if err != nil || len(effects) != 0 {
		t.Fatalf("recovery left effects: %v / %v", effects, err)
	}
}

func TestApprovalResponseReceiptAndProviderRecords(t *testing.T) {
	replies := make(chan Object, 16)
	var responses atomic.Int32
	e, ctx := fixtureEngine(t, func(ctx context.Context, req RunRequest, emit func(RunEvent) error) error {
		for _, event := range []RunEvent{
			{Type: "session.started", Data: Object{"nativeThreadId": "native-thread", "driver": "codex", "cwd": req.Cwd, "capabilities": Object{"streaming": true}}},
			{Type: "turn.started", Data: Object{"nativeTurnId": "native-turn"}},
			{Type: "approval.requested", Data: Object{"requestId": "native-approval", "method": "item/commandExecution/requestApproval", "command": "fixture-command"}},
		} {
			if err := emit(event); err != nil {
				return err
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case reply := <-replies:
			if reply["decision"] != "accept" {
				return fmt.Errorf("wrong provider response: %v", reply)
			}
			return emit(RunEvent{Type: "text.delta", Data: Object{"delta": "approved"}})
		}
	})
	e.Responder = func(runID, requestID string, result map[string]any) error {
		responses.Add(1)
		if runID != "run:thread:thread:ordinal:1" || requestID != "native-approval" {
			return fmt.Errorf("wrong native correlation: %s / %s", runID, requestID)
		}
		replies <- result
		return nil
	}
	wake, unsub := e.Store.Subscribe()
	defer unsub()
	if _, err := e.Dispatch(ctx, sendCommand("send", "message")); err != nil {
		t.Fatal(err)
	}
	p := waitProjection(t, ctx, e, wake, func(p Object) bool { return len(Arr(p["runtimeRequests"])) == 1 })
	request := Obj(Arr(p["runtimeRequests"])[0])
	turn := Obj(Arr(p["providerTurns"])[0])
	if request["providerTurnId"] != turn["id"] {
		t.Errorf("runtime request lost provider turn correlation: got %v want %v", request["providerTurnId"], turn["id"])
	}
	respond := Object{"type": "runtime-request.respond", "commandId": "response", "threadId": "thread", "requestId": request["id"], "decision": "invalid"}
	if _, err := e.Dispatch(ctx, respond); err == nil {
		t.Fatal("invalid approval response committed")
	}
	respond["decision"] = "accept"
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := e.Dispatch(ctx, respond); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	p = waitProjection(t, ctx, e, wake, func(p Object) bool { return Obj(Arr(p["runs"])[0])["status"] == "completed" })
	if responses.Load() != 1 {
		t.Errorf("provider received %d approval replies", responses.Load())
	}
	if Obj(Arr(p["runtimeRequests"])[0])["status"] != "resolved" || ShellThread(p)["pendingRuntimeRequest"] != nil {
		t.Errorf("resolved request remains pending: %v", p["runtimeRequests"])
	}
	for key, status := range map[string]string{"attempts": "completed", "providerSessions": "stopped", "providerThreads": "idle", "providerTurns": "completed"} {
		rows := Arr(p[key])
		if len(rows) != 1 || Obj(rows[0])["status"] != status {
			t.Errorf("provider record %s not finalized: %v", key, rows)
		}
	}
}

func TestShellThreadAndRunCompletionAdvanceUpdatedAtForVisits(t *testing.T) {
	legacy := Object{
		"thread": Object{
			"id":        "legacy",
			"updatedAt": "2026-01-01T00:00:10.000Z",
		},
		"runs": []any{
			Object{
				"id":          "run-1",
				"ordinal":     1,
				"status":      "completed",
				"requestedAt": "2026-01-01T00:00:10.000Z",
				"startedAt":   "2026-01-01T00:00:11.000Z",
				"completedAt": "2026-01-01T00:00:25.000Z",
			},
		},
	}
	if got := Text(ShellThread(legacy)["updatedAt"]); got != "2026-01-01T00:00:25.000Z" {
		t.Fatalf("ShellThread updatedAt=%q, want 2026-01-01T00:00:25.000Z", got)
	}

	e, ctx := fixtureEngine(t, func(ctx context.Context, req RunRequest, emit func(RunEvent) error) error {
		return emit(RunEvent{Type: "text.delta", Data: Object{"delta": "done"}})
	})
	wake, unsub := e.Store.Subscribe()
	defer unsub()
	if _, err := e.Dispatch(ctx, sendCommand("send-complete", "msg-complete")); err != nil {
		t.Fatal(err)
	}
	p := waitProjection(t, ctx, e, wake, func(p Object) bool {
		runs := Arr(p["runs"])
		return len(runs) == 1 && Obj(runs[0])["status"] == "completed"
	})
	completedAt := Text(Obj(Arr(p["runs"])[0])["completedAt"])
	threadUpdatedAt := Text(Obj(p["thread"])["updatedAt"])
	if parseTime(threadUpdatedAt).Before(parseTime(completedAt)) {
		t.Fatalf("thread.updatedAt=%q lags behind completedAt=%q", threadUpdatedAt, completedAt)
	}
	shellUpdatedAt := Text(ShellThread(p)["updatedAt"])
	if _, err := e.Dispatch(ctx, Object{
		"type":      "thread.visit",
		"commandId": "visit-after-complete",
		"threadId":  "thread",
		"visitedAt": shellUpdatedAt,
	}); err != nil {
		t.Fatal(err)
	}
	after, err := e.GetThread(ctx, "thread")
	if err != nil {
		t.Fatal(err)
	}
	lastVisitedAt := Text(Obj(Obj(after["projection"])["thread"])["lastVisitedAt"])
	if parseTime(lastVisitedAt).Before(parseTime(completedAt)) {
		t.Fatalf("lastVisitedAt=%q lags behind completedAt=%q", lastVisitedAt, completedAt)
	}
}
