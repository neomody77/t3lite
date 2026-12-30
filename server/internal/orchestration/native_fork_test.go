package orchestration

import (
	"context"
	"strings"
	"testing"
	"time"

	"t3lite.local/server/internal/provider"
)

func TestNativeForkFromCompletedCodexHead(t *testing.T) {
	requests := make(chan RunRequest, 1)
	e, ctx := fixtureEngine(t, func(_ context.Context, r RunRequest, emit func(RunEvent) error) error {
		if r.ThreadID != "thread" {
			requests <- r
			return nil
		}
		if err := emit(RunEvent{Type: "session.started", Data: Object{"driver": "codex", "nativeThreadId": "native-source", "cwd": r.Cwd, "capabilities": provider.Capabilities("codex")}}); err != nil {
			return err
		}
		return emit(RunEvent{Type: "turn.started", Data: Object{"nativeTurnId": "native-boundary"}})
	})
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	wake, unsub := e.Store.Subscribe()
	defer unsub()
	initial := sendCommand("first", "original")
	initial["text"] = "inherited text"
	if _, err := e.Dispatch(ctx, initial); err != nil {
		t.Fatal(err)
	}
	parent := waitProjection(t, ctx, e, wake, func(p Object) bool {
		return len(Arr(p["runs"])) == 1 && Obj(Arr(p["runs"])[0])["status"] == "completed"
	})
	id := Text(Obj(Arr(parent["runs"])[0])["id"])
	if _, err := e.Dispatch(ctx, forkCommand("branch", Object{"type": "run", "runId": id})); err != nil {
		t.Fatal(err)
	}
	detail, err := e.GetThread(ctx, "branch")
	if err != nil {
		t.Fatal(err)
	}
	child := Obj(detail["projection"])
	if child["nativeFork"] == nil {
		t.Fatal("no native fork at completed head")
	}
	child["mergeHandoffs"] = Object{"m": "private"}
	wire := ProjectThreadProjectionForWire(child)
	for _, key := range []string{"nativeFork", "forkHandoff", "mergeHandoffs"} {
		if _, ok := wire[key]; ok || child[key] == nil {
			t.Fatalf("private field %s leaked or mutated", key)
		}
	}
	side := forkCommand("side", Object{"type": "latest_stable"})
	side["sideChat"] = true
	if _, err := e.Dispatch(ctx, side); err != nil {
		t.Fatal(err)
	}
	var fixtures []Object
	for _, threadID := range []string{"branch", "side"} {
		events, err := e.Store.Events(ctx, 0, threadID, 4096)
		if err != nil {
			t.Fatal(err)
		}
		snapshot, _, err := e.GetThreadStreamSnapshot(ctx, threadID, false, BoundedThreadOptions{})
		if err != nil {
			t.Fatal(err)
		}
		fixtures = append(fixtures, failureStreamFixtures(threadID, events)...)
		fixtures = append(fixtures, Object{"name": threadID, "stream": snapshot})
	}
	failureOracle(t, fixtures)
	other := RunRequest{ProviderInstanceID: "unrelated"}
	applyNativeFork(child, &other, "hello")
	if other.Fork != nil {
		t.Fatal("fork crossed provider instance")
	}
	cmd := sendCommand("second", "followup")
	cmd["threadId"] = "branch"
	cmd["text"] = "local text"
	if _, err := e.Dispatch(ctx, cmd); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case req := <-requests:
		if req.Fork == nil || req.Fork.SessionID != "native-source" || req.Fork.TurnID != "native-boundary" || req.ResumeID != "" || !strings.Contains(req.Prompt, "inherited text") || req.Fork.NativePrompt != "local text" {
			t.Fatalf("incorrect fork: %+v prompt=%q resume=%q", req.Fork, req.Prompt, req.ResumeID)
		}
	}
}
