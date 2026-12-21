package orchestration

import (
	"context"
	"testing"
	"time"
)

func TestMetadataAndContinuationCommitTogether(t *testing.T) {
	e, ctx := coreEngineFixture(t)
	cmd := coreCommand("thread.metadata.update", "edit")
	cmd["title"] = "updated"
	cmd["expectedBranch"] = "old"
	if _, err := e.Dispatch(ctx, cmd); err == nil {
		t.Fatal("accepted stale branch")
	}
	delete(cmd, "expectedBranch")
	cmd["continuation"] = Object{"messageId": "b", "text": ""}
	if _, err := e.Dispatch(ctx, cmd); err == nil || Obj(coreProjection(t, e)["thread"])["title"] != "Core" {
		t.Fatal("failed continuation partially committed")
	}
	cmd["continuation"] = Object{"messageId": "b", "text": "do follow-up"}
	for range 2 {
		if _, err := e.Dispatch(ctx, cmd); err != nil {
			t.Fatal(err)
		}
	}
	p := coreProjection(t, e)
	if len(Arr(p["runs"])) != 1 || Obj(p["thread"])["titleRenamed"] != true || find(p, "messages", "b")["text"] != "do follow-up" {
		t.Fatal("missing metadata or duplicate continuation")
	}
}

func TestResumeSourceAndReadWatermark(t *testing.T) {
	e, ctx := coreEngineFixture(t)
	coreSend(t, e, ctx, "a", "work", false)
	e.Runner = func(context.Context, RunRequest, func(RunEvent) error) error { return context.Canceled }
	e.drainEffects(ctx)
	e.Wait()
	if _, err := e.Dispatch(ctx, coreCommand("thread.mark-unread", "rewind")); err != nil {
		t.Fatal(err)
	}
	p := coreProjection(t, e)
	if parseTime(find(p, "runs", coreRunID(1))["completedAt"]).Sub(parseTime(Obj(p["thread"])["lastVisitedAt"])) != time.Millisecond {
		t.Fatal("unread marker was not one millisecond before completion")
	}
	cmd := sendCommand("resume", "b")
	cmd["manualContinuationOfRunId"] = "stale"
	cmd["dispatchMode"] = Object{"type": "start_immediately"}
	if _, err := e.Dispatch(ctx, cmd); err == nil {
		t.Fatal("stale continuation accepted")
	}
	cmd["manualContinuationOfRunId"] = coreRunID(1)
	if _, err := e.Dispatch(ctx, cmd); err != nil {
		t.Fatal(err)
	}
	if find(coreProjection(t, e), "runs", coreRunID(2))["manualContinuationOfRunId"] != coreRunID(1) {
		t.Fatal("resume lost original run")
	}
}

func TestRecoveryRevalidatesRequestBeforeDispatch(t *testing.T) {
	for _, stop := range []bool{false, true} {
		e, ctx := coreEngineFixture(t)
		coreSend(t, e, ctx, "a", "limited", false)
		e.Runner = func(_ context.Context, r RunRequest, emit func(RunEvent) error) error {
			if r.Prompt == "limited" {
				return emit(RunEvent{Type: "error", Data: Object{"message": "quota", "failureClass": "usage_limit"}})
			}
			return nil
		}
		e.drainEffects(ctx)
		e.Wait()
		reset := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano)
		coreUpdate(t, e, func(p Object) error {
			find(p, "runs", coreRunID(1))["completedAt"] = time.Now().UTC().Add(-2 * time.Hour).Format(time.RFC3339Nano)
			for _, v := range Arr(p["turnItems"]) {
				item := Obj(v)
				if item["type"] == "error" {
					Obj(item["failure"])["resetAt"] = reset
				}
			}
			return nil
		})
		cmd := coreCommand("thread.metadata.update", "schedule")
		cmd["limitRecovery"] = Object{"runId": coreRunID(1), "autoResume": true, "resetAt": reset}
		if _, err := e.Dispatch(ctx, cmd); err != nil {
			t.Fatal(err)
		}
		effects, err := e.Store.Effects(ctx)
		if err != nil || len(effects) != 1 || effects[0].Kind != "limit-resume" {
			t.Fatalf("expected a scheduled continuation: %v %v", effects, err)
		}
		if _, err := e.TryDrain(ctx); err == nil {
			t.Fatal("drained with a scheduled continuation")
		}
		if stop {
			before, err := e.GetThread(ctx, "thread")
			if err != nil {
				t.Fatal(err)
			}
			// No active run or queued messages can produce a run event here.
			cursor := before["snapshotSequence"].(int64)
			for _, id := range []string{"stop", "stop", "stop-again"} {
				ack, err := e.Dispatch(ctx, coreCommand("thread.stop", id))
				if err != nil || int64(integer(Obj(ack)["sequence"])) != cursor+1 {
					t.Fatalf("%s after %d: ack=%v err=%v", id, cursor, ack, err)
				}
			}
			events, err := e.Store.Events(ctx, cursor, "thread", 10)
			if err != nil || len(events) != 1 || events[0].Sequence != cursor+1 || events[0].Body["type"] != "thread.metadata-updated" {
				t.Fatalf("stop replay: %v err=%v", events, err)
			}
			for _, thread := range []Object{Obj(events[0].Body["payload"]), Obj(coreProjection(t, e)["thread"])} {
				recovery := Obj(thread["limitRecovery"])
				if thread["id"] != "thread" || recovery["autoResume"] != false || recovery["runId"] != coreRunID(1) || recovery["resetAt"] != reset {
					t.Fatalf("wrong recovery after stop: %v", recovery)
				}
			}
		}
		for range 3 {
			e.drainEffects(ctx)
			e.Wait()
		}
		p := coreProjection(t, e)
		if stop {
			if len(Arr(p["runs"])) != 1 {
				t.Fatal("stopped recovery ran")
			}
		} else if len(Arr(p["runs"])) != 2 || find(p, "runs", coreRunID(2))["usageLimitContinuationOfRunId"] != coreRunID(1) || find(p, "runs", coreRunID(2))["status"] != "completed" {
			t.Fatal("did not issue exactly one recovery")
		}
		resume, err := e.TryDrain(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := e.resumeLimited(ctx, effects[0]); err == nil {
			t.Fatal("a worker with a stale timer snapshot wrote after drain")
		}
		resume()
	}
}
