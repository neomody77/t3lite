package orchestration

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"t3lite.local/server/internal/store"
)

func TestStopHeldQueueDrainsAndSurvivesRestart(t *testing.T) {
	base := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	open := func() *Engine {
		t.Helper()
		db, err := store.Open(base)
		if err != nil {
			t.Fatal(err)
		}
		return New(db)
	}
	e := open()
	if _, err := e.MutateProject(ctx, Object{"type": "project.create", "commandId": "project", "projectId": "project", "workspaceRoot": t.TempDir(), "title": "Core"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Dispatch(ctx, Object{"type": "thread.create", "commandId": "thread", "threadId": "thread", "projectId": "project", "title": "Core", "modelSelection": Object{"instanceId": "codex", "model": "fixture"}}); err != nil {
		t.Fatal(err)
	}
	coreSend(t, e, ctx, "one", "first", false)
	coreSend(t, e, ctx, "two", "second", false)
	if _, err := e.TryDrain(ctx); err == nil {
		t.Fatal("drained runnable queue")
	}
	if _, err := e.Dispatch(ctx, coreCommand("thread.stop", "stop")); err != nil {
		t.Fatal(err)
	}
	resume, err := e.TryDrain(ctx)
	if err != nil {
		t.Fatal(err)
	}
	resume()
	var calls atomic.Int32
	runner := func(context.Context, RunRequest, func(RunEvent) error) error { calls.Add(1); return nil }
	e.Runner = runner
	checkHeld := func() {
		t.Helper()
		e.drainEffects(ctx)
		detail, err := e.GetThread(ctx, "thread")
		if err != nil {
			t.Fatal(err)
		}
		queue := coreQueueOrder(Obj(detail["projection"]))
		effects, err := e.Store.Effects(ctx)
		if err != nil || len(queue) != 2 || len(effects) != 2 || calls.Load() != 0 {
			t.Fatalf("queue=%d effects=%d calls=%d err=%v", len(queue), len(effects), calls.Load(), err)
		}
		for i, run := range queue {
			if run["queueHeld"] != true || run["id"] != effects[i].ID || effects[i].Status != "pending" {
				t.Fatalf("queue entry %d changed", i)
			}
		}
	}
	checkHeld()
	if err := e.Store.Close(); err != nil {
		t.Fatal(err)
	}
	e = open()
	defer e.Store.Close()
	e.Runner = runner
	if err := e.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); e.Wait() }()
	checkHeld()
	wake, unsubscribe := e.Store.Subscribe()
	defer unsubscribe()
	if _, err := e.Dispatch(ctx, coreCommand("queue.resume", "resume")); err != nil {
		t.Fatal(err)
	}
	waitProjection(t, ctx, e, wake, func(p Object) bool {
		runs := Arr(p["runs"])
		return len(runs) == 2 && Obj(runs[0])["status"] == "completed" && Obj(runs[1])["status"] == "completed"
	})
	if calls.Load() != 2 {
		t.Fatalf("explicit resume started %d runs", calls.Load())
	}
}
