package orchestration

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"t3lite.local/server/internal/store"
)

func TestShutdownJoinsConcurrentEmittersAndKeepsQueuedRunDurable(t *testing.T) {
	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e := New(s)
	started := make(chan struct{})
	var calls atomic.Int32
	e.Runner = func(ctx context.Context, req RunRequest, emit func(RunEvent) error) error {
		calls.Add(1)
		var emitters sync.WaitGroup
		errs := make(chan error, 8)
		for range 8 {
			emitters.Add(1)
			go func() {
				defer emitters.Done()
				errs <- emit(RunEvent{Type: "text.delta", Data: Object{"delta": "x"}})
			}()
		}
		emitters.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				return err
			}
		}
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}
	if _, err := e.MutateProject(ctx, Object{"type": "project.create", "commandId": "project", "projectId": "project", "workspaceRoot": t.TempDir(), "title": "Project"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Dispatch(ctx, Object{"type": "thread.create", "commandId": "thread", "threadId": "thread", "projectId": "project", "title": "Thread", "modelSelection": Object{"instanceId": "codex", "model": "fixture"}}); err != nil {
		t.Fatal(err)
	}
	if err := e.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); e.Wait() }()
	if _, err := e.Dispatch(ctx, sendCommand("first", "one")); err != nil {
		t.Fatal(err)
	}
	<-started
	if _, err := e.TryDrain(ctx); err == nil {
		t.Fatal("drained with a live provider")
	}
	if _, err := e.Dispatch(ctx, sendCommand("second", "two")); err != nil {
		t.Fatal(err)
	}
	cancel()
	e.Wait()
	e.mu.Lock()
	owned := len(e.running)
	e.mu.Unlock()
	if owned != 0 || calls.Load() != 1 {
		t.Fatalf("shutdown retained workers=%d or started queued work: calls=%d", owned, calls.Load())
	}
	background := context.Background()
	detail, err := e.GetThread(background, "thread")
	if err != nil {
		t.Fatal(err)
	}
	p := Obj(detail["projection"])
	runs := Arr(p["runs"])
	if len(runs) != 2 || Obj(runs[0])["status"] != "interrupted" || Obj(runs[1])["status"] != "queued" {
		t.Fatalf("shutdown lost durable queue: %v", runs)
	}
	messages := Arr(p["messages"])
	if len(messages) != 3 || Obj(messages[1])["text"] != "xxxxxxxx" || Obj(messages[1])["streaming"] != false {
		t.Fatalf("concurrent delta writes were lost or left streaming: %v", messages)
	}
	effects, err := s.Effects(background)
	if err != nil || len(effects) != 1 || effects[0].ID != Text(Obj(runs[1])["id"]) || effects[0].Status != "pending" {
		t.Fatalf("shutdown outbox: %v / %v", effects, err)
	}

	restartCtx, restartCancel := context.WithCancel(background)
	defer restartCancel()
	restarted := New(s)
	restarted.Runner = func(ctx context.Context, req RunRequest, emit func(RunEvent) error) error {
		calls.Add(1)
		if req.RunID != Text(Obj(runs[1])["id"]) {
			return errors.New("shutdown interrupted run was executed again")
		}
		return emit(RunEvent{Type: "text.delta", Data: Object{"delta": "after restart"}})
	}
	wake, unsub := s.Subscribe()
	defer unsub()
	if err := restarted.Start(restartCtx); err != nil {
		t.Fatal(err)
	}
	defer func() { restartCancel(); restarted.Wait() }()
	p = waitProjection(t, restartCtx, restarted, wake, func(p Object) bool {
		return Obj(Arr(p["runs"])[1])["status"] == "completed"
	})
	if calls.Load() != 2 {
		t.Fatalf("queued run was duplicated after shutdown: %d calls", calls.Load())
	}
	if ShellThread(p)["activeRunId"] != nil {
		t.Fatal("resumed run remains active")
	}
}
