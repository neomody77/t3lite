package orchestration

import (
	"context"
	"errors"
	"testing"
	"time"

	"t3lite.local/server/internal/store"
)

func TestControlHandoffDoesNotReplayAmbiguousSteerOrApproval(t *testing.T) {
	e, root := coreEngineFixture(t)
	ctx, cancel := context.WithTimeout(root, 5*time.Second)
	defer cancel()
	e.DetachedRuns = true
	_, err := e.Store.Update(ctx, "", nil, func(tx *store.Tx) (any, error) {
		p, err := tx.Get("thread", "thread")
		if err != nil {
			return nil, err
		}
		p["runs"] = []any{Object{"id": "run", "threadId": "thread", "status": "completed", "rootNodeId": "root"}}
		p["turnItems"] = []any{Object{"id": "item:m", "runId": "run", "threadId": "thread", "nodeId": "root", "type": "user_message", "status": "pending"}}
		if err := persist(tx, p); err != nil {
			return nil, err
		}
		for _, kind := range []string{"steer", "respond"} {
			if err := tx.Enqueue(kind, kind, Object{"runId": "run", "threadId": "thread", "messageId": "m", "fallbackToQueue": true}); err != nil {
				return nil, err
			}
		}
		return nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"steer", "respond"} {
		if ok, err := e.Store.ClaimEffect(ctx, kind); err != nil || !ok {
			t.Fatalf("claim %s: %v", kind, err)
		}
		if _, err := e.TryDrain(ctx); err == nil {
			t.Fatalf("drained before %s registration", kind)
		}
		e.Store.ControlRegistered(kind)
	}
	e.steering.Store("run", true)
	resume, err := e.TryDrain(ctx)
	if err != nil {
		t.Fatal(err)
	}
	resume()
	next := New(e.Store)
	next.DetachedRuns = true
	next.Runner = func(context.Context, RunRequest, func(RunEvent) error) error {
		t.Error("unexpected fallback run")
		return nil
	}
	next.Steer = func(context.Context, RunRequest) error { t.Error("replayed steer"); return nil }
	next.Responder = func(string, string, map[string]any) error { t.Error("replayed approval"); return nil }
	next.ObserveControl = func(context.Context, string, string, func()) error { return errors.New("unknown receipt") }
	ack := make(chan string, 2)
	next.AckControl = func(_, id string) { ack <- id }
	if err := next.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); next.Wait() }()
	for range 2 {
		select {
		case <-ack:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	p := coreProjection(t, next)
	if find(p, "turnItems", "item:m")["status"] != "failed" || find(p, "turnItems", "item:response-error:respond") == nil || len(Arr(p["runs"])) != 1 {
		t.Fatalf("missing unconfirmed outcomes: %v", p["turnItems"])
	}
	if effects, err := e.Store.Effects(ctx); err != nil || len(effects) != 0 {
		t.Fatalf("unsettled effects: %+v %v", effects, err)
	}
}

func TestControlHandoffFencesUserStop(t *testing.T) {
	e, ctx := coreEngineFixture(t)
	e.DetachedRuns = true
	run, stop := context.WithCancel(ctx)
	e.runningCtx["thread"] = run
	stop()
	if _, err := e.TryDrain(ctx); err == nil {
		t.Fatal("turned pending provider stop into detach")
	}
}
