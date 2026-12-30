package orchestration

import (
	"context"
	"sync/atomic"
	"testing"

	"t3lite.local/server/internal/store"
)

func fixtureEngine(t *testing.T, runner Runner) (*Engine, context.Context) {
	t.Helper()
	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	e := New(s)
	e.Runner = runner
	if err = e.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		e.Wait()
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	_, err = e.MutateProject(ctx, Object{"type": "project.create", "commandId": "project-create", "projectId": "project", "workspaceRoot": t.TempDir(), "title": "Project"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.Dispatch(ctx, Object{"type": "thread.create", "commandId": "thread-create", "threadId": "thread", "projectId": "project", "title": "Thread", "modelSelection": Object{"instanceId": "codex", "model": "fixture"}, "runtimeMode": "full-access", "interactionMode": "default"})
	if err != nil {
		t.Fatal(err)
	}
	return e, ctx
}
func waitProjection(t *testing.T, ctx context.Context, e *Engine, wake <-chan struct{}, condition func(Object) bool) Object {
	t.Helper()
	for {
		detail, err := e.GetThread(ctx, "thread")
		if err != nil {
			t.Fatal(err)
		}
		p := Obj(detail["projection"])
		if condition(p) {
			return p
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case _, ok := <-wake:
			if !ok {
				t.Fatal("store closed before transition")
			}
		}
	}
}
func sendCommand(id, message string) Object {
	return Object{"type": "message.dispatch", "commandId": id, "threadId": "thread", "messageId": message, "text": "你好", "attachments": []any{}, "dispatchMode": Object{"type": "queue_after_active"}}
}
func TestDurableMessageReceiptAndIncrementalCompletion(t *testing.T) {
	var calls atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	e, ctx := fixtureEngine(t, func(ctx context.Context, r RunRequest, emit func(RunEvent) error) error {
		calls.Add(1)
		close(started)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-release:
		}
		return emit(RunEvent{Type: "text.delta", Data: Object{"delta": "你好，world 🌍"}})
	})
	wake, unsub := e.Store.Subscribe()
	defer unsub()
	cmd := sendCommand("send-once", "message-one")
	ack, err := e.Dispatch(ctx, cmd)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.Dispatch(ctx, cmd); err != nil {
		t.Fatal(err)
	}
	<-started
	p := waitProjection(t, ctx, e, wake, func(p Object) bool { return len(Arr(p["runs"])) == 1 && Obj(Arr(p["runs"])[0])["status"] == "running" })
	if len(Arr(p["messages"])) != 1 {
		t.Fatal("duplicate user message")
	}
	if integer(Obj(ack)["sequence"]) < 1 {
		t.Fatal("missing durable acknowledgement")
	}
	close(release)
	p = waitProjection(t, ctx, e, wake, func(p Object) bool { return Obj(Arr(p["runs"])[0])["status"] == "completed" })
	if calls.Load() != 1 {
		t.Fatalf("provider executed %d times", calls.Load())
	}
	messages := Arr(p["messages"])
	if len(messages) != 2 || Obj(messages[1])["text"] != "你好，world 🌍" || Obj(messages[1])["streaming"] != false {
		t.Fatalf("wrong durable assistant message: %v", messages)
	}
	if ShellThread(p)["activeRunId"] != nil {
		t.Fatal("completed run remains active")
	}
}
func TestStopCancelsOwnedRunWithoutStartingQueuedWork(t *testing.T) {
	started := make(chan struct{})
	var calls atomic.Int32
	e, ctx := fixtureEngine(t, func(ctx context.Context, r RunRequest, emit func(RunEvent) error) error {
		calls.Add(1)
		close(started)
		<-ctx.Done()
		return ctx.Err()
	})
	wake, unsub := e.Store.Subscribe()
	defer unsub()
	if _, err := e.Dispatch(ctx, sendCommand("first", "one")); err != nil {
		t.Fatal(err)
	}
	<-started
	if _, err := e.Dispatch(ctx, sendCommand("second", "two")); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Dispatch(ctx, Object{"type": "thread.stop", "commandId": "stop", "threadId": "thread"}); err != nil {
		t.Fatal(err)
	}
	p := waitProjection(t, ctx, e, wake, func(p Object) bool {
		runs := Arr(p["runs"])
		return len(runs) == 2 && Obj(runs[0])["status"] == "interrupted" && Obj(runs[1])["status"] == "queued" && Obj(runs[1])["queueHeld"] == true
	})
	if calls.Load() != 1 {
		t.Fatal("stop started queued provider work")
	}
	if ShellThread(p)["activeRunId"] != nil {
		t.Fatal("stopped thread remains active")
	}
}

func TestThreadShellIndexSyncFallbackAndNewestFirstOrder(t *testing.T) {
	e, ctx := coreEngineFixture(t)
	// Create a second thread with newer timestamp and a third legacy thread lacking thread_shell.
	if _, err := e.Dispatch(ctx, Object{"type": "thread.create", "commandId": "t2", "threadId": "thread-newer", "projectId": "project", "title": "Newer", "modelSelection": Object{"instanceId": "codex", "model": "fixture"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Dispatch(ctx, Object{"type": "thread.create", "commandId": "t3", "threadId": "thread-legacy", "projectId": "project", "title": "Legacy", "modelSelection": Object{"instanceId": "codex", "model": "fixture"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Store.Update(ctx, "", nil, func(tx *store.Tx) (any, error) {
		p1, err := tx.Get("thread", "thread")
		if err != nil {
			return nil, err
		}
		Obj(p1["thread"])["updatedAt"] = "2026-01-01T00:00:00Z"
		p1["updatedAt"] = "2026-01-01T00:00:00Z"
		if err := tx.Put("thread", "thread", p1); err != nil {
			return nil, err
		}
		p2, err := tx.Get("thread", "thread-newer")
		if err != nil {
			return nil, err
		}
		Obj(p2["thread"])["updatedAt"] = "2026-03-01T00:00:00Z"
		p2["updatedAt"] = "2026-03-01T00:00:00Z"
		if err := tx.Put("thread", "thread-newer", p2); err != nil {
			return nil, err
		}
		p3, err := tx.Get("thread", "thread-legacy")
		if err != nil {
			return nil, err
		}
		Obj(p3["thread"])["updatedAt"] = "2026-02-01T00:00:00Z"
		p3["updatedAt"] = "2026-02-01T00:00:00Z"
		if err := tx.Put("thread", "thread-legacy", p3); err != nil {
			return nil, err
		}
		return nil, tx.Delete("thread_shell", "thread-legacy")
	}); err != nil {
		t.Fatal(err)
	}

	shell, err := e.Shell(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rows := shell["threads"].([]Object)
	if len(rows) != 3 {
		t.Fatalf("expected 3 active threads, got %d", len(rows))
	}
	if Text(rows[0]["id"]) != "thread-newer" || Text(rows[1]["id"]) != "thread-legacy" || Text(rows[2]["id"]) != "thread" {
		t.Fatalf("expected newest-first order [thread-newer, thread-legacy, thread], got [%s, %s, %s]", rows[0]["id"], rows[1]["id"], rows[2]["id"])
	}

	e.backfillThreadShells(ctx)
	if err := e.Store.View(ctx, func(tx *store.Tx) error {
		rec, err := tx.Get("thread_shell", "thread-legacy")
		if err != nil {
			return err
		}
		if Text(Obj(rec["shell"])["id"]) != "thread-legacy" {
			t.Fatalf("unexpected backfilled shell: %#v", rec)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Archiving and deleting keep thread_shell in sync.
	if _, err := e.Dispatch(ctx, Object{"type": "thread.archive", "commandId": "arch-legacy", "threadId": "thread-legacy"}); err != nil {
		t.Fatal(err)
	}
	shell, err = e.Shell(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(shell["threads"].([]Object)) != 2 || len(shell["archivedThreads"].([]Object)) != 1 || Text(shell["archivedThreads"].([]Object)[0]["id"]) != "thread-legacy" {
		t.Fatalf("archive not reflected in thread_shell: active=%d archived=%d", len(shell["threads"].([]Object)), len(shell["archivedThreads"].([]Object)))
	}
	if _, err := e.Dispatch(ctx, Object{"type": "thread.delete", "commandId": "del-legacy", "threadId": "thread-legacy"}); err != nil {
		t.Fatal(err)
	}
	shell, err = e.Shell(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(shell["archivedThreads"].([]Object)) != 0 {
		t.Fatalf("deleted thread still in archivedThreads")
	}
}
