package orchestration

import (
	"context"
	"testing"

	"t3lite.local/server/internal/provider"
)

func TestProviderItemProjection(t *testing.T) {
	e, ctx := fixtureEngine(t, func(ctx context.Context, r RunRequest, emit func(RunEvent) error) error {
		for _, ev := range []RunEvent{
			{"session.started", Object{"driver": "codex", "nativeThreadId": "native", "cwd": r.Cwd, "capabilities": provider.Capabilities("codex")}},
			{"turn.started", Object{"nativeTurnId": "turn"}},
			{"text.started", Object{"itemId": "a", "phase": "commentary"}},
			{"text.delta", Object{"itemId": "a", "delta": "A"}},
			{"text.completed", Object{"itemId": "a", "text": "A!"}},
			{"text.delta", Object{"itemId": "a", "delta": "late"}},
			{"tool.started", Object{"type": "commandExecution", "itemId": "cmd", "command": "printf test"}},
			{"tool.delta", Object{"itemId": "cmd", "delta": "test"}},
			{"tool.completed", Object{"itemId": "cmd", "exitCode": 1, "aggregatedOutput": "test!", "status": "failed"}},
			{"tool.completed", Object{"itemId": "other", "status": "interrupted"}},
			{"text.delta", Object{"itemId": "b", "phase": "final_answer", "delta": "B"}},
			{"usage", Object{"tokenUsage": Object{"last": Object{"totalTokens": 32, "inputTokens": 28}, "total": Object{"totalTokens": 130}, "modelContextWindow": 4096}}},
			{"plan.delta", Object{"itemId": "p", "delta": "#"}},
			{"plan.completed", Object{"itemId": "p", "text": "# Plan"}},
			{"plan.updated", Object{"plan": []any{Object{"step": "check", "status": "pending"}}}},
			{"plan.updated", Object{"plan": []any{Object{"step": "check", "status": "inProgress"}}}},
		} {
			if err := emit(ev); err != nil {
				return err
			}
		}
		return nil
	})
	wake, unsub := e.Store.Subscribe()
	defer unsub()
	if _, err := e.Dispatch(ctx, sendCommand("send", "msg")); err != nil {
		t.Fatal(err)
	}
	p := waitProjection(t, ctx, e, wake, func(p Object) bool {
		runs := Arr(p["runs"])
		return len(runs) > 0 && Obj(runs[0])["completedAt"] != nil
	})
	items := Arr(p["turnItems"])
	if len(items) != 7 || Obj(items[1])["phase"] != "commentary" || Obj(items[1])["text"] != "A!" || Obj(items[4])["text"] != "B" || len(Arr(p["messages"])) != 3 {
		t.Fatalf("unexpected timeline, %d items, run status %v", len(items), Obj(Arr(p["runs"])[0])["status"])
	}
	cmd := Obj(items[2])
	if cmd["type"] != "command_execution" || cmd["input"] != "printf test" || cmd["output"] != "test!" || integer(cmd["exitCode"]) != 1 || cmd["status"] != "failed" || Obj(items[3])["status"] != "interrupted" || Obj(cmd["nativeItemRef"])["nativeId"] != "cmd" {
		t.Fatalf("tool results %v %v", cmd, items[3])
	}
	if err := e.StreamCommandOutput(ctx, "thread", Text(cmd["id"]), func(v any) error {
		if Obj(v)["text"] != "test!" || Obj(v)["running"] != false {
			t.Errorf("tail %v", v)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(Arr(p["plans"])) != 2 || find(p, "plans", Text(Obj(items[5])["planId"]))["markdown"] != "# Plan" || Obj(Arr(Obj(items[6])["steps"])[0])["status"] != "running" {
		t.Fatalf("plans %v", p["plans"])
	}
	usage := Obj(Obj(Arr(p["providerThreads"])[0])["contextUsage"])
	if integer(usage["usedTokens"]) != 32 || integer(usage["maxTokens"]) != 4096 || integer(usage["totalProcessedTokens"]) != 130 || integer(Obj(Obj(Arr(p["providerTurns"])[0])["tokenUsage"])["inputTokens"]) != 28 {
		t.Fatalf("usage %v", usage)
	}
	replay, err := e.Store.Events(ctx, 0, "thread", 4096)
	if err != nil {
		t.Fatal(err)
	}
	var streamed bool
	for _, event := range replay {
		payload := Obj(event.Body["payload"])
		if payload["id"] == cmd["id"] && payload["status"] == "running" && payload["output"] == "test" {
			streamed = true
		}
	}
	if !streamed {
		t.Fatal("missing incremental command output before final snapshot")
	}
	snapshot, _, err := e.GetThreadStreamSnapshot(ctx, "thread", false, BoundedThreadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	wire := Arr(Obj(snapshot["projection"])["turnItems"])
	if len(wire) != len(items) || Obj(wire[1])["phase"] != "commentary" || Obj(wire[2])["outputOmitted"] != true || Obj(wire[4])["phase"] != "final_answer" {
		t.Fatal("reconnect snapshot lost assistant phases, command availability or ordering")
	}
	failureOracle(t, append(failureStreamFixtures("items", replay), Object{"name": "items", "projection": p, "stream": snapshot}))
}

func TestConsumeProposedPlanAndResumeUsage(t *testing.T) {
	e, ctx := fixtureEngine(t, func(_ context.Context, r RunRequest, emit func(RunEvent) error) error {
		if err := emit(RunEvent{"session.started", Object{"driver": "codex", "nativeThreadId": "native", "cwd": r.Cwd, "capabilities": provider.Capabilities("codex")}}); err != nil {
			return err
		}
		if err := emit(RunEvent{"turn.started", Object{"nativeTurnId": r.RunID}}); err != nil {
			return err
		}
		if r.Prompt == "implement" {
			if err := emit(RunEvent{"usage", Object{"used": 17, "size": 100}}); err != nil {
				return err
			}
			return emit(RunEvent{"usage", Object{"totalTokens": 9999}})
		}
		if err := emit(RunEvent{"usage", Object{"used": 9, "size": 100}}); err != nil {
			return err
		}
		if err := emit(RunEvent{"tool.started", Object{"itemId": "missing"}}); err != nil {
			return err
		}
		return emit(RunEvent{"plan.completed", Object{"itemId": "proposal", "text": "# Plan"}})
	})
	wake, unsub := e.Store.Subscribe()
	defer unsub()
	if _, err := e.Dispatch(ctx, sendCommand("plan", "m1")); err != nil {
		t.Fatal(err)
	}
	completed := func(count int) Object {
		return waitProjection(t, ctx, e, wake, func(p Object) bool {
			runs := Arr(p["runs"])
			return len(runs) == count && Obj(runs[count-1])["completedAt"] != nil
		})
	}
	p := completed(1)
	if ShellThread(p)["hasActionableProposedPlan"] != true || Obj(Arr(p["turnItems"])[1])["status"] != "interrupted" {
		t.Fatalf("expected active proposal and interrupted tool: %v", p["turnItems"])
	}
	planID := Obj(Arr(p["plans"])[0])["id"]
	cmd := sendCommand("implement", "m2")
	cmd["text"] = "implement"
	cmd["sourcePlanRef"] = Object{"threadId": "thread", "planId": planID}
	if _, err := e.Dispatch(ctx, cmd); err != nil {
		t.Fatal(err)
	}
	p = completed(2)
	if ShellThread(p)["hasActionableProposedPlan"] != false || Obj(Obj(Arr(p["runs"])[1])["sourcePlanRef"])["planId"] != planID {
		t.Fatal("proposal not consumed or missing source")
	}
	threads, turns := Arr(p["providerThreads"]), Arr(p["providerTurns"])
	if len(threads) != 1 || integer(Obj(Obj(threads[0])["contextUsage"])["usedTokens"]) != 17 || integer(Obj(Obj(turns[0])["tokenUsage"])["usedTokens"]) != 9 {
		t.Fatalf("usage not retained across turns: %v", threads)
	}
	cmd["commandId"], cmd["messageId"] = "again", "m3"
	if _, err := e.Dispatch(ctx, cmd); err == nil {
		t.Fatal("reused a completed proposal")
	}
	replay, err := e.Store.Events(ctx, 0, "thread", 4096)
	if err != nil {
		t.Fatal(err)
	}
	failureOracle(t, append(failureStreamFixtures("resume", replay), Object{"name": "resume", "projection": p}))
}
