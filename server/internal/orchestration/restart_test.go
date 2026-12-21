package orchestration

import (
	"context"
	"testing"
	"time"

	"t3lite.local/server/internal/provider"
)

func TestRestartReplacesAttemptButNotRun(t *testing.T) {
	e, root := coreEngineFixture(t)
	ctx, cancel := context.WithTimeout(root, 5*time.Second)
	defer cancel()
	first := make(chan struct{})
	e.Steer = func(context.Context, RunRequest) error { t.Error("restart became a native steer"); return nil }
	e.Runner = func(ctx context.Context, r RunRequest, emit func(RunEvent) error) error {
		if r.RunID != coreRunID(1) {
			t.Errorf("extra run %s", r.RunID)
			return nil
		}
		if err := emit(RunEvent{Type: "session.started", Data: Object{"nativeThreadId": "native", "cwd": r.Cwd, "capabilities": provider.Capabilities("codex")}}); err != nil {
			return err
		}
		if err := emit(RunEvent{Type: "turn.started", Data: Object{"nativeTurnId": "turn-" + r.Prompt}}); err != nil {
			return err
		}
		if err := emit(RunEvent{Type: "text.delta", Data: Object{"itemId": "same-item", "delta": r.Prompt}}); err != nil {
			return err
		}
		if r.Prompt == "first" {
			close(first)
			<-ctx.Done()
			return ctx.Err()
		}
		if r.Prompt != "replacement" || r.ResumeID != "native" || r.FreshContext {
			t.Errorf("unexpected restart input: %+v", r)
		}
		return nil
	}
	if err := e.Start(ctx); err != nil {
		t.Fatal(err)
	}
	wake, unsubscribe := e.Store.Subscribe()
	defer unsubscribe()
	coreSend(t, e, ctx, "a", "first", false)
	select {
	case <-first:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	cmd := sendCommand("restart", "b")
	cmd["text"] = "replacement"
	cmd["dispatchMode"] = Object{"type": "start_immediately"}
	cmd["deliveryIntent"] = "restart"
	for range 2 {
		if _, err := e.Dispatch(ctx, cmd); err != nil {
			t.Fatal(err)
		}
	}
	p := waitProjection(t, ctx, e, wake, func(p Object) bool { return find(p, "runs", coreRunID(1))["status"] == "completed" })
	assertSteerCodec(t, ctx, e, p)
	attempts := Arr(p["attempts"])
	turns := Arr(p["providerTurns"])
	if len(Arr(p["runs"])) != 1 || len(attempts) != 2 || len(turns) != 2 || len(Arr(p["messages"])) != 4 {
		t.Fatalf("unexpected counts: %d attempts %d turns %d messages", len(attempts), len(turns), len(Arr(p["messages"])))
	}
	if Obj(attempts[0])["status"] != "interrupted" || Obj(attempts[1])["reason"] != "steering_restart" || Obj(turns[0])["status"] != "interrupted" || Obj(turns[1])["status"] != "completed" {
		t.Fatalf("lost attempts: %v / %v", attempts, turns)
	}
}
