package orchestration

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"t3lite.local/server/internal/provider"
)

func TestCoreProviderSwitchKeepsResumeIDsScopedAndHandsOffRealConversation(t *testing.T) {
	e, ctx := coreEngineFixture(t)
	seen := make(chan RunRequest, 3)
	var calls atomic.Int32
	e.Runner = func(_ context.Context, r RunRequest, emit func(RunEvent) error) error {
		calls.Add(1)
		seen <- r
		driver := Text(r.Instance["driver"])
		if driver == "" {
			driver = r.ProviderInstanceID
		}
		if err := emit(RunEvent{Type: "session.started", Data: Object{"driver": driver, "nativeThreadId": "native-" + r.ProviderInstanceID, "cwd": r.Cwd, "capabilities": provider.Capabilities(driver)}}); err != nil {
			return err
		}
		return emit(RunEvent{Type: "text.delta", Data: Object{"delta": "answer from " + r.ProviderInstanceID}})
	}
	wake, unsub := e.Store.Subscribe()
	defer unsub()
	if err := e.Start(ctx); err != nil {
		t.Fatal(err)
	}
	coreSend(t, e, ctx, "codex-first", "original actual question", false)
	first := <-seen
	waitProjection(t, ctx, e, wake, func(p Object) bool { return Obj(Arr(p["runs"])[0])["status"] == "completed" })
	if first.ResumeID != "" {
		t.Fatal("first run resumed another account")
	}
	change := coreCommand("provider.switch", "switch-to-wrapper")
	change["modelSelection"] = Object{"instanceId": "claude-local", "model": "wrapper-qwen"}
	ack, err := e.Dispatch(ctx, change)
	if err != nil {
		t.Fatal(err)
	}
	p := coreProjection(t, e)
	if p["nativeResumeId"] != nil || p["nativeResumeInstance"] != "claude-local" {
		t.Fatal("cross-instance native ID was retained")
	}
	coreSend(t, e, ctx, "claude-second", "continue actual discussion", false)
	second := <-seen
	waitProjection(t, ctx, e, wake, func(p Object) bool { return Obj(Arr(p["runs"])[1])["status"] == "completed" })
	if second.ProviderInstanceID != "claude-local" || second.Model != "wrapper-qwen" || second.ResumeID != "" {
		t.Fatal("wrapper model/instance/resume routing changed")
	}
	handoff := Obj(Obj(second.Context)["conversationHandoff"])
	messages := Arr(handoff["messages"])
	if handoff["sourceInstanceId"] != "codex" || len(messages) != 2 || Obj(messages[0])["text"] != "original actual question" || Obj(messages[1])["text"] != "answer from codex" {
		t.Fatalf("actual portable conversation was lost: %v", handoff)
	}
	back := coreCommand("provider.switch", "switch-back")
	back["modelSelection"] = Object{"instanceId": "codex", "model": "fixture"}
	backAck, err := e.Dispatch(ctx, back)
	if err != nil {
		t.Fatal(err)
	}
	coreSend(t, e, ctx, "codex-third", "return", false)
	third := <-seen
	waitProjection(t, ctx, e, wake, func(p Object) bool { return Obj(Arr(p["runs"])[2])["status"] == "completed" })
	delta := Obj(Obj(third.Context)["conversationHandoff"])
	missed := Arr(delta["messages"])
	if len(missed) != 2 || Obj(missed[0])["text"] != "continue actual discussion" || Obj(missed[1])["text"] != "answer from claude-local" {
		t.Fatalf("return did not transfer just the missed exchange: %v", delta)
	}
	if third.ResumeID != "native-codex" || third.ResumeID == "native-claude-local" {
		t.Fatalf("wrong instance resumed: %q", third.ResumeID)
	}
	if _, err = e.Dispatch(ctx, change); err != nil || calls.Load() != 3 || Obj(coreProjection(t, e)["thread"])["providerInstanceId"] != "codex" {
		t.Fatal("replayed switch reverted a later selection or invoked a model")
	}
	fixtures := []coreFixture{{Command: change, Ack: ack}, {Command: back, Ack: backAck, Projection: coreProjection(t, e)}}
	for _, id := range []string{"unknown-instance", "disabled"} {
		invalid := coreCommand("provider.switch", "bad-switch-"+id)
		invalid["modelSelection"] = Object{"instanceId": id, "model": "synthetic"}
		_, err := e.Dispatch(ctx, invalid)
		fixtures = append(fixtures, coreFixture{Command: invalid, Error: retainedWire(t, err)})
	}
	coreOracle(t, fixtures)
}
func TestCoreDetachCancelsOnlyItsOwnedSessionAndOldReplayCannotStopNewRun(t *testing.T) {
	e, ctx := coreEngineFixture(t)
	started := make(chan RunRequest, 2)
	stopped := make(chan string, 2)
	var responses atomic.Int32
	e.Responder = func(string, string, map[string]any) error { responses.Add(1); return nil }
	e.Runner = func(ctx context.Context, r RunRequest, emit func(RunEvent) error) error {
		if err := emit(RunEvent{Type: "session.started", Data: Object{"driver": "codex", "nativeThreadId": "own-conversation", "cwd": r.Cwd, "capabilities": provider.Capabilities("codex")}}); err != nil {
			return err
		}
		if r.Prompt == "first" {
			if err := emit(RunEvent{Type: "question.requested", Data: Object{"requestId": "own-question", "questions": []any{Object{"id": "q", "header": "Q", "question": "A real pending native fixture?", "options": []any{}}}}}); err != nil {
				return err
			}
		}
		started <- r
		<-ctx.Done()
		stopped <- r.RunID
		return ctx.Err()
	}
	if err := e.Start(ctx); err != nil {
		t.Fatal(err)
	}
	coreSend(t, e, ctx, "first", "first", false)
	first := <-started
	coreSend(t, e, ctx, "second", "second", true)
	busy := coreCommand("provider.switch", "cannot-switch-running")
	busy["modelSelection"] = Object{"instanceId": "claude-local", "model": "fixture"}
	_, busyErr := e.Dispatch(ctx, busy)
	foreign := coreCommand("provider-session.detach", "foreign-session")
	foreign["providerSessionId"] = "session-not-owned"
	_, foreignErr := e.Dispatch(ctx, foreign)
	detach := coreCommand("provider-session.detach", "detach-owned")
	detach["providerSessionId"] = "provider-session:" + first.RunID
	ack, err := e.Dispatch(ctx, detach)
	if err != nil {
		t.Fatal(err)
	}
	if run := <-stopped; run != first.RunID {
		t.Fatal("foreign run was stopped")
	}
	e.mu.Lock()
	done := e.runningDone["thread"]
	e.mu.Unlock()
	if done != nil {
		<-done
	}
	p := coreProjection(t, e)
	if find(p, "runs", first.RunID)["status"] != "interrupted" || find(p, "runs", coreRunID(2))["status"] != "queued" || find(p, "runtimeRequests", "request:"+first.RunID+":own-question")["status"] != "cancelled" || responses.Load() != 0 {
		t.Fatal("detach sent an invented answer or cancelled a queued follow-up")
	}
	start := coreCommand("queued-run.start", "start-second")
	start["runId"] = coreRunID(2)
	if _, err = e.Dispatch(ctx, start); err != nil {
		t.Fatal(err)
	}
	second := <-started
	old := coreCommand("provider-session.detach", "detach-old-again")
	old["providerSessionId"] = detach["providerSessionId"]
	oldAck, err := e.Dispatch(ctx, old)
	if err != nil {
		t.Fatal(err)
	}
	e.drainEffects(ctx)
	select {
	case id := <-stopped:
		t.Fatalf("old detach killed new run %s", id)
	default:
	}
	if second.RunID != coreRunID(2) || second.ResumeID != "own-conversation" {
		t.Fatal("detached conversation did not resume in its own instance")
	}
	coreOracle(t, []coreFixture{{Command: busy, Error: retainedWire(t, busyErr)}, {Command: foreign, Error: retainedWire(t, foreignErr)}, {Command: detach, Ack: ack}, {Command: old, Ack: oldAck, Projection: coreProjection(t, e)}})
}
func TestCoreAutomaticSettlementSnapshotAndRealBlockers(t *testing.T) {
	e, ctx := coreEngineFixture(t)
	seedCoreMessageQuestion(t, e, "settle-message-question")
	snapshot := Text(Obj(coreProjection(t, e)["thread"])["updatedAt"])
	settle := coreCommand("thread.auto-settle", "automatic-settlement")
	settle["snapshotAt"] = parseTime(snapshot).Truncate(time.Millisecond).Format(time.RFC3339Nano)
	ack, err := e.Dispatch(ctx, settle)
	if err != nil {
		t.Fatal(err)
	}
	p := coreProjection(t, e)
	thread := Obj(p["thread"])
	if thread["settledOverride"] != "settled" || find(p, "runtimeRequests", "settle-message-question")["decision"] != "cancel" {
		t.Fatal("settlement failed to dismiss its actual asynchronous question")
	}
	if _, err = e.Dispatch(ctx, settle); err != nil {
		t.Fatal("settlement receipt was not idempotent")
	}
	cases := []coreFixture{{Command: settle, Ack: ack, Projection: p}}
	for _, kind := range []string{"stale", "override", "disabled", "queued", "live", "background", "recent-automatic-queue"} {
		t.Run(kind, func(t *testing.T) {
			engine, ctx := coreEngineFixture(t)
			coreUpdate(t, engine, func(p Object) error {
				thread := Obj(p["thread"])
				switch kind {
				case "override":
					thread["settledOverride"] = "active"
				case "disabled":
					thread["autoSettleDisabledAt"] = Now()
				case "live":
					upsert(p, "runtimeRequests", Object{"id": "pending-live", "kind": "user_input", "status": "pending", "responseCapability": Object{"type": "live"}})
				case "background":
					upsert(p, "turnItems", Object{"id": "real-command", "type": "command_execution", "status": "running"})
				case "recent-automatic-queue":
					upsert(p, "runs", Object{"id": "previous", "ordinal": 1, "status": "completed", "completedAt": Now()})
				}
				return nil
			})
			if kind == "queued" || kind == "recent-automatic-queue" {
				coreSend(t, engine, ctx, "queued", "queued", true)
			}
			if kind == "recent-automatic-queue" {
				coreUpdate(t, engine, func(p Object) error {
					find(p, "messages", "queued")["notification"] = Object{"fixture": true}
					return nil
				})
			}
			cmd := coreCommand("thread.auto-settle", "reject-"+kind)
			cmd["snapshotAt"] = Obj(coreProjection(t, engine)["thread"])["updatedAt"]
			if kind == "stale" {
				cmd["snapshotAt"] = "2000-01-01T00:00:00Z"
			}
			_, err := engine.Dispatch(ctx, cmd)
			if err == nil {
				t.Fatalf("settled blocked state %s", kind)
			}
			cases = append(cases, coreFixture{Command: cmd, Error: retainedWire(t, err)})
		})
	}
	coreOracle(t, cases)
}
func TestCoreUsageHoldDoesNotSurviveARealLaterCompletion(t *testing.T) {
	p := Object{"runs": []any{Object{"id": "limited", "ordinal": 9, "providerInstanceId": "codex", "status": "failed", "rootNodeId": "root-limited", "startedAt": "2026-01-01T00:00:00Z", "completedAt": "2026-01-01T00:01:00Z"}, Object{"id": "later-actual-completion", "ordinal": 1, "providerInstanceId": "codex", "status": "completed", "startedAt": "2026-01-01T00:02:00Z", "completedAt": "2026-01-01T00:03:00Z"}}, "turnItems": []any{Object{"id": "limit-error", "type": "error", "runId": "limited", "nodeId": "root-limited", "ordinal": 0, "updatedAt": "2026-01-01T00:01:00Z", "failure": Object{"class": "usage_limit", "message": "fixture quota"}}}, "providerSessions": []any{}}
	if coreUsageHolds(p, "codex") {
		t.Fatal("historical usage error permanently held a queue after later success")
	}
	if latest := coreLatestExecuted(p, ""); latest["id"] != "later-actual-completion" {
		t.Fatal("queue reorder completion order was replaced by ordinal")
	}
	p["runs"] = Arr(p["runs"])[:1]
	if !coreUsageHolds(p, "codex") {
		t.Fatal("the actual current usage limit was ignored")
	}
}

func TestCorePreparationBoundaryRemainsDisabled(t *testing.T) {
	e, ctx := coreEngineFixture(t)
	fixtures := []coreFixture{}
	for _, kind := range []string{"prepared-run.progress", "prepared-run.fail", "prepared-run.retry"} {
		cmd := coreCommand(kind, "disabled-"+kind)
		cmd["runId"] = "fixture-run"
		if kind == "prepared-run.progress" {
			cmd["phase"] = "setup"
		}
		if kind == "prepared-run.fail" {
			cmd["failure"] = Object{"class": "provider_error", "message": "fixture failure", "code": nil, "retryable": false, "resetAt": nil}
		}
		_, err := e.Dispatch(ctx, cmd)
		if err == nil || !strings.Contains(err.Error(), "Worktree/setup") {
			t.Fatal("restored a removed worktree/setup producer")
		}
		fixtures = append(fixtures, coreFixture{Command: cmd, Error: retainedWire(t, err)})
	}
	coreOracle(t, fixtures)
}
