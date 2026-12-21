package orchestration

import (
	"context"
	"testing"
	"time"
)

func TestInterruptHoldsQueueAndTargetsOneRun(t *testing.T) {
	started := make(chan string, 3)
	e, ctx := fixtureEngine(t, func(ctx context.Context, req RunRequest, _ func(RunEvent) error) error {
		started <- req.RunID
		<-ctx.Done()
		return ctx.Err()
	})
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	waitStart := func(want string) {
		t.Helper()
		select {
		case got := <-started:
			if got != want {
				t.Fatalf("started %s instead of %s", got, want)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	wake, unsub := e.Store.Subscribe()
	defer unsub()
	coreSend(t, e, ctx, "a", "A", false)
	waitStart(coreRunID(1))
	coreSend(t, e, ctx, "b", "B", false)
	coreSend(t, e, ctx, "c", "C", false)
	stop := coreCommand("run.interrupt", "stop-a")
	stop["runId"], stop["holdQueue"] = coreRunID(1), true
	if _, err := e.Dispatch(ctx, stop); err != nil {
		t.Fatal(err)
	}
	p := waitProjection(t, ctx, e, wake, func(p Object) bool { return find(p, "runs", coreRunID(1))["status"] == "interrupted" })
	for _, id := range []string{coreRunID(2), coreRunID(3)} {
		r := find(p, "runs", id)
		if r["status"] != "queued" || r["queueHeld"] != true {
			t.Fatalf("%s did not remain held: %v", id, r)
		}
	}
	fresh := sendCommand("fresh", "fresh")
	fresh["dispatchMode"] = Object{"type": "start_immediately"}
	if _, err := e.Dispatch(ctx, fresh); err != nil {
		t.Fatal(err)
	}
	waitStart(coreRunID(4))
	if _, err := e.Dispatch(ctx, stop); err != nil {
		t.Fatal(err)
	}
	p = coreProjection(t, e)
	if find(p, "runs", coreRunID(4))["status"] != "running" || find(p, "runs", coreRunID(2))["queueHeld"] != true || find(p, "runs", coreRunID(3))["queueHeld"] != true {
		t.Fatal("fresh message or duplicate Stop disturbed the held queue")
	}
	end := coreCommand("run.interrupt", "stop-fresh")
	end["runId"] = coreRunID(4)
	if _, err := e.Dispatch(ctx, end); err != nil {
		t.Fatal(err)
	}
	waitProjection(t, ctx, e, wake, func(p Object) bool { return find(p, "runs", coreRunID(4))["status"] == "interrupted" })
	if _, err := e.Dispatch(ctx, coreCommand("queue.resume", "resume")); err != nil {
		t.Fatal(err)
	}
	waitStart(coreRunID(2))
	stop["commandId"] = "stale-stop"
	if _, err := e.Dispatch(ctx, stop); err == nil {
		t.Fatal("accepted stale interrupt")
	}
	p = coreProjection(t, e)
	if find(p, "runs", coreRunID(2))["status"] != "running" || find(p, "runs", coreRunID(3))["queueHeld"] == true {
		t.Fatal("stale interrupt affected successor")
	}
}

func TestReleaseOnlyRequestedPreparedRun(t *testing.T) {
	e, ctx := coreEngineFixture(t)
	coreSend(t, e, ctx, "a", "a", true)
	coreSend(t, e, ctx, "b", "b", true)
	release := coreCommand("prepared-run.release", "bad-release")
	release["runId"] = "unknown"
	if _, err := e.Dispatch(ctx, release); err == nil {
		t.Fatal("missing run accepted")
	}
	release["runId"], release["commandId"] = coreRunID(2), "release-b"
	for range 2 {
		if _, err := e.Dispatch(ctx, release); err != nil {
			t.Fatal(err)
		}
	}
	p := coreProjection(t, e)
	if find(p, "runs", coreRunID(1))["queueHeld"] != true || find(p, "runs", coreRunID(2))["queueHeld"] != false {
		t.Fatal("wrong queued run released")
	}
}

func TestUsageLimitProtectsQueueUntilExplicitContinuation(t *testing.T) {
	e, ctx := coreEngineFixture(t)
	coreSend(t, e, ctx, "a", "limited", false)
	coreSend(t, e, ctx, "b", "queued", false)
	e.Runner = func(_ context.Context, r RunRequest, emit func(RunEvent) error) error {
		if r.Prompt == "limited" {
			return emit(RunEvent{Type: "error", Data: Object{"message": "quota", "failureClass": "usage_limit"}})
		}
		return nil
	}
	e.drainEffects(ctx)
	e.Wait()
	p := coreProjection(t, e)
	if find(p, "runs", coreRunID(1))["status"] != "failed" || find(p, "runs", coreRunID(2))["status"] != "queued" {
		t.Fatal("automatic dispatch consumed queued work despite usage limit")
	}
	if _, err := e.Dispatch(ctx, coreCommand("queue.resume", "resume-limit")); err == nil {
		t.Fatal("resumed without continuing limited thread")
	}
	cmd := sendCommand("continue", "continue")
	cmd["createdBy"] = "user"
	cmd["creationSource"] = "mobile"
	cmd["dispatchMode"] = Object{"type": "start_immediately"}
	if _, err := e.Dispatch(ctx, cmd); err != nil {
		t.Fatal(err)
	}
	e.drainEffects(ctx)
	e.Wait()
	p = coreProjection(t, e)
	b, c := find(p, "runs", coreRunID(2)), find(p, "runs", coreRunID(3))
	if b["status"] != "completed" || c["status"] != "completed" || parseTime(b["startedAt"]).Before(parseTime(c["completedAt"])) {
		t.Fatal("explicit continuation must run before the backlog")
	}
}

func TestProviderInterruptIsNotFailure(t *testing.T) {
	e, ctx := coreEngineFixture(t)
	e.Runner = func(_ context.Context, _ RunRequest, emit func(RunEvent) error) error {
		if err := emit(RunEvent{Type: "turn.interrupted"}); err != nil {
			return err
		}
		return context.Canceled
	}
	coreSend(t, e, ctx, "a", "a", false)
	e.drainEffects(ctx)
	e.Wait()
	if got := find(coreProjection(t, e), "runs", coreRunID(1))["status"]; got != "interrupted" {
		t.Fatalf("native interrupt became %v", got)
	}
}

func TestDelayedInterruptEffectCannotCancelAnotherOwner(t *testing.T) {
	for _, status := range []string{"preparing", "starting", "waiting"} {
		t.Run(status, func(t *testing.T) {
			e, ctx := coreEngineFixture(t)
			coreUpdate(t, e, func(p Object) error {
				p["runs"] = []any{Object{"id": "old", "threadId": "thread", "status": status, "ordinal": 1}}
				if status == "waiting" {
					p["nodes"] = []any{Object{"id": "approval", "runId": "old"}}
					p["runtimeRequests"] = []any{Object{"id": "request", "nodeId": "approval", "status": "pending"}}
				}
				if ShellThread(p)["activeRunId"] != "old" {
					t.Fatal("no targeted Stop available")
				}
				return nil
			})
			stop := coreCommand("run.interrupt", "stop-old")
			stop["runId"], stop["holdQueue"] = "old", true
			if _, err := e.Dispatch(ctx, stop); err != nil {
				t.Fatal(err)
			}
			newer, cancel := context.WithCancel(ctx)
			defer cancel()
			e.running["thread"] = cancel
			e.runningRun["thread"] = "new"
			e.drainEffects(ctx)
			if newer.Err() != nil {
				t.Fatal("delayed interrupt cancelled a different owner")
			}
			if effects, err := e.Store.Effects(ctx); err != nil || len(effects) != 0 {
				t.Fatalf("interrupt not consumed: %v %v", effects, err)
			}
		})
	}
}

func TestInterruptPendingApprovalHoldsQueue(t *testing.T) {
	e, root := fixtureEngine(t, func(ctx context.Context, req RunRequest, emit func(RunEvent) error) error {
		if req.RunID != coreRunID(1) {
			t.Error("queue resumed")
			return nil
		}
		for _, event := range []RunEvent{
			{Type: "session.started", Data: Object{"nativeThreadId": "thread", "driver": "codex", "cwd": req.Cwd}},
			{Type: "turn.started", Data: Object{"nativeTurnId": "turn"}},
			{Type: "approval.requested", Data: Object{"requestId": "pending-approval", "method": "item/commandExecution/requestApproval", "command": "fixture"}},
		} {
			if err := emit(event); err != nil {
				return err
			}
		}
		<-ctx.Done()
		return ctx.Err()
	})
	ctx, cancel := context.WithTimeout(root, 5*time.Second)
	defer cancel()
	wake, unsub := e.Store.Subscribe()
	defer unsub()
	coreSend(t, e, ctx, "a", "A", false)
	p := waitProjection(t, ctx, e, wake, func(p Object) bool { return pendingRequest(p) })
	if ShellThread(p)["activeRunId"] != coreRunID(1) {
		t.Fatal("waiting approval lost its Stop target")
	}
	coreSend(t, e, ctx, "b", "B", false)
	stop := coreCommand("run.interrupt", "stop-approval")
	stop["runId"], stop["holdQueue"] = coreRunID(1), true
	if _, err := e.Dispatch(ctx, stop); err != nil {
		t.Fatal(err)
	}
	p = waitProjection(t, ctx, e, wake, func(p Object) bool { return find(p, "runs", coreRunID(1))["status"] == "interrupted" })
	if pendingRequest(p) || find(p, "runs", coreRunID(2))["queueHeld"] != true {
		t.Fatal("approval or queue left active")
	}
}
