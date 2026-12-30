package orchestration

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"t3lite.local/server/internal/provider"
)

func TestSteeringDistinguishesCommandsFromPaths(t *testing.T) {
	p := Object{"messages": []any{Object{"id": "first", "text": "work"}}}
	run := Object{"userMessageId": "first"}
	for text, want := range map[string]bool{"/context all": false, " /compact ": false, "/src/main.go": true, "继续": true} {
		if got := checkSteerMessage(p, run, Object{"text": text}) == nil; got != want {
			t.Errorf("steerable(%q) = %t, want %t", text, got, want)
		}
	}
}

func TestPendingSteerBoundIsPerRun(t *testing.T) {
	p := Object{}
	run := Object{"id": "active"}
	msg := Object{"text": "more"}
	for i := 0; i < maxPendingSteers; i++ {
		if err := checkSteerMessage(p, run, msg); err != nil {
			t.Fatal(err)
		}
		p["turnItems"] = append(Arr(p["turnItems"]), Object{"runId": "active", "status": "pending", "inputIntent": []string{"steer", "promoted_queued_to_steer"}[i%2]})
	}
	if checkSteerMessage(p, run, msg) == nil {
		t.Fatal("unbounded pending steers")
	}
	if err := checkSteerMessage(p, Object{"id": "other"}, msg); err != nil {
		t.Fatal(err)
	}
}

func TestSteerPromotionUsesEffectiveSelection(t *testing.T) {
	base := Object{"instanceId": "codex", "model": "fixture"}
	off := Object{"instanceId": "codex", "model": "fixture", "options": []any{Object{"id": "fastMode", "value": false}}}
	run := Object{"id": "active", "modelSelection": off}
	queued := Object{"id": "queued", "status": "queued", "userMessageId": "b", "modelSelection": base}
	msg := Object{"id": "b", "runId": "queued", "text": "keep this"}
	thread := Object{"modelSelection": base}
	p := Object{"thread": thread, "runs": []any{queued}, "messages": []any{msg}}
	if err := checkPromotion(p, run, queued, msg); err != nil {
		t.Fatal(err)
	}
	for _, changed := range []Object{
		{"instanceId": "other", "model": "fixture"},
		{"instanceId": "codex", "model": "next"},
		{"instanceId": "codex", "model": "fixture", "options": []any{Object{"id": "fastMode", "value": true}}},
		{"instanceId": "codex", "model": "fixture", "options": []any{Object{"id": "thinking", "value": false}}},
	} {
		queued["modelSelection"] = changed
		if checkPromotion(p, run, queued, msg) == nil {
			t.Fatalf("accepted incompatible queued selection %v", changed)
		}
		msg["followsThreadSelection"] = true
		if err := checkPromotion(p, run, queued, msg); err != nil {
			t.Fatal(err)
		}
		queued["modelSelection"], thread["modelSelection"] = base, changed
		if checkPromotion(p, run, queued, msg) == nil {
			t.Fatalf("ignored incompatible thread selection %v", changed)
		}
		delete(msg, "followsThreadSelection")
		thread["modelSelection"] = base
	}
	if len(Arr(off["options"])) != 1 {
		t.Fatal("comparison mutated the active model options")
	}
}

func TestDispatchSteerUsesLiveRunAndNeverReplays(t *testing.T) {
	for _, scenario := range []string{"burst", "burst-stop", "steer", "auto", "promote", "promote-fast-off", "promote-unconfirmed", "promote-starting", "starting", "unconfirmed", "unsupported"} {
		t.Run(scenario, func(t *testing.T) {
			e, root := coreEngineFixture(t)
			ctx, cancel := context.WithTimeout(root, 5*time.Second)
			defer cancel()
			sent := make(chan RunRequest, 3)
			confirmFirst := make(chan struct{})
			e.Steer = func(ctx context.Context, r RunRequest) error {
				sent <- r
				if scenario == "burst-stop" {
					select {
					case <-confirmFirst:
						return errors.New("stopped")
					case <-ctx.Done():
						return ctx.Err()
					}
				}
				if scenario == "burst" {
					r.OnSteerSubmitted()
					switch r.Prompt {
					case "correct the current task":
						select {
						case <-confirmFirst:
						case <-ctx.Done():
							return ctx.Err()
						}
					case "second":
						return errors.New("rejected")
					}
				}
				if strings.HasSuffix(scenario, "unconfirmed") {
					return errors.New("unconfirmed")
				}
				return nil
			}
			start := make(chan struct{})
			ready := make(chan struct{})
			release := make(chan struct{})
			e.Runner = func(ctx context.Context, req RunRequest, emit func(RunEvent) error) error {
				if req.RunID != coreRunID(1) {
					t.Errorf("unexpected second run %s", req.RunID)
					return nil
				}
				caps := provider.Capabilities("codex")
				Obj(caps["turns"])["supportsActiveSteering"] = scenario != "unsupported"
				if err := emit(RunEvent{Type: "session.started", Data: Object{"nativeThreadId": "native", "cwd": req.Cwd, "capabilities": caps}}); err != nil {
					return err
				}
				close(start)
				select {
				case <-release:
				case <-ctx.Done():
					return ctx.Err()
				}
				if err := emit(RunEvent{Type: "turn.started", Data: Object{"nativeTurnId": "turn1"}}); err != nil {
					return err
				}
				close(ready)
				<-ctx.Done()
				return ctx.Err()
			}
			if err := e.Start(ctx); err != nil {
				t.Fatal(err)
			}
			wake, unsub := e.Store.Subscribe()
			defer unsub()
			coreSend(t, e, ctx, "a", "original", false)
			wait := func(ch <-chan struct{}) {
				t.Helper()
				select {
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				case <-ch:
				}
			}
			wait(start)
			if !strings.HasSuffix(scenario, "starting") {
				close(release)
				wait(ready)
			}
			cmd := sendCommand("send-b", "b")
			cmd["dispatchMode"] = Object{"type": "start_immediately"}
			cmd["deliveryIntent"] = "steer"
			cmd["text"] = "correct the current task"
			if scenario == "steer" {
				e.ClaimAttachment = func(thread, id string) (string, func() error, error) {
					return thread + "-claimed", nil, nil
				}
				cmd["attachments"] = []any{Object{"type": "image", "id": "pending-a", "name": "a.jpg", "mimeType": "image/jpeg", "sizeBytes": 1}}
			}
			if scenario == "steer" || scenario == "starting" || scenario == "unconfirmed" {
				cmd["dispatchMode"] = Object{"type": "steer_active", "targetRunId": coreRunID(1)}
				delete(cmd, "deliveryIntent")
			}
			if scenario == "auto" {
				cmd["deliveryIntent"] = "auto"
			}
			promote := strings.HasPrefix(scenario, "promote")
			if promote {
				queued := sendCommand("b", "b")
				queued["text"] = cmd["text"]
				if scenario == "promote-starting" {
					queued["dispatchMode"] = Object{"type": "defer_start"}
				}
				if scenario == "promote-fast-off" {
					queued["modelSelection"] = Object{"instanceId": "codex", "model": "fixture", "options": []any{Object{"id": "fastMode", "value": false}}}
				}
				if _, err := e.Dispatch(ctx, queued); err != nil {
					t.Fatal(err)
				}
				cmd = coreCommand("queued-message.promote-to-steer", "promote")
				cmd["targetRunId"] = coreRunID(1)
				cmd["queuedRunId"] = coreRunID(2)
			}
			if scenario == "unsupported" {
				if _, err := e.Dispatch(ctx, cmd); err == nil || !strings.Contains(err.Error(), "cannot steer") {
					t.Fatalf("unsupported steer: %v", err)
				}
				if find(coreProjection(t, e), "messages", "b") != nil {
					t.Fatal("unsupported steer was queued")
				}
				return
			}
			for range 2 {
				if _, err := e.Dispatch(ctx, cmd); err != nil {
					t.Fatal(err)
				}
			}
			if strings.HasPrefix(scenario, "burst") {
				for _, text := range []string{"second", "third"} {
					next := sendCommand("send-"+text, text)
					next["dispatchMode"] = Object{"type": "steer_active", "targetRunId": coreRunID(1)}
					next["text"] = text
					for range 2 {
						if _, err := e.Dispatch(ctx, next); err != nil {
							t.Fatal(err)
						}
					}
				}
				if scenario == "burst-stop" {
					select {
					case <-sent:
					case <-ctx.Done():
						t.Fatal("first submission did not start")
					}
					stop := coreCommand("run.interrupt", "stop-burst")
					stop["runId"], stop["holdQueue"] = coreRunID(1), true
					if _, err := e.Dispatch(ctx, stop); err != nil {
						t.Fatal(err)
					}
					waitProjection(t, ctx, e, wake, func(p Object) bool { return activeCoreRun(p) == nil })
					close(confirmFirst)
					p := waitProjection(t, ctx, e, wake, func(p Object) bool { return pendingSteers(p, Object{"id": coreRunID(1)}) == 0 })
					for _, id := range []string{"b", "second", "third"} {
						if find(p, "turnItems", "item:"+id)["status"] != "failed" || find(p, "messages", id)["runId"] != coreRunID(1) {
							t.Fatalf("lost or rerouted %s", id)
						}
					}
					if len(sent) != 0 || len(coreQueueOrder(p)) != 0 || len(Arr(p["runs"])) != 1 {
						t.Fatal("stop dispatched another steer or task")
					}
					return
				}
				for _, want := range []string{"correct the current task", "second", "third"} {
					select {
					case got := <-sent:
						if got.Prompt != want || got.RunID != coreRunID(1) {
							t.Fatalf("unexpected steer %s", got.Prompt)
						}
					case <-ctx.Done():
						t.Fatal("later steer blocked on first confirmation")
					}
				}
				waitProjection(t, ctx, e, wake, func(p Object) bool {
					return find(p, "turnItems", "item:b")["status"] == "pending" && find(p, "turnItems", "item:second")["status"] == "failed" && find(p, "turnItems", "item:third")["status"] == "completed"
				})
				close(confirmFirst)
				p := waitProjection(t, ctx, e, wake, func(p Object) bool { return find(p, "turnItems", "item:b")["status"] == "completed" })
				if len(sent) != 0 || len(coreQueueOrder(p)) != 0 || len(Arr(p["runs"])) != 1 || len(Arr(p["messages"])) != 4 {
					t.Fatal("unexpected duplicate or extra turn")
				}
				return
			}
			if strings.HasSuffix(scenario, "starting") {
				close(release)
				wait(ready)
			}
			want := "completed"
			if strings.HasSuffix(scenario, "unconfirmed") {
				want = "failed"
			}
			p := waitProjection(t, ctx, e, wake, func(p Object) bool {
				return find(p, "turnItems", "item:b")["status"] == want && find(p, "messages", "b")["runId"] == coreRunID(1)
			})
			if want == "failed" && find(p, "turnItems", "item:steer-error:b") == nil {
				t.Fatal("missing delivery warning")
			}
			if len(sent) != 1 {
				t.Fatalf("got %d provider calls", len(sent))
			}
			r := <-sent
			if scenario == "steer" && (len(r.Attachments) != 1 || Obj(r.Attachments[0])["id"] != "thread-claimed") {
				t.Fatalf("unclaimed steer attachment: %v", r.Attachments)
			}
			if r.Prompt != "correct the current task" || r.RunID != coreRunID(1) || r.ProviderInstanceID != "codex" || r.ThreadID != "thread" {
				t.Fatalf("wrong steer: %+v", r)
			}
			if len(coreQueueOrder(p)) != 0 || len(Arr(p["messages"])) != 2 || activeCoreRun(p)["id"] != coreRunID(1) {
				t.Fatal("steer duplicated, interrupted or queued")
			}
			if !promote && scenario != "starting" && len(Arr(p["runs"])) != 1 {
				t.Fatal("steer created an extra run")
			}
			if promote || scenario == "unconfirmed" {
				assertSteerCodec(t, ctx, e, p)
			}
			stale := sendCommand("stale", "stale")
			stale["dispatchMode"] = Object{"type": "steer_active", "targetRunId": "old"}
			if _, err := e.Dispatch(ctx, stale); err == nil {
				t.Fatal("stale target accepted")
			}
		})
	}
}

func assertSteerCodec(t *testing.T, ctx context.Context, e *Engine, p Object) {
	t.Helper()
	events, err := e.Store.Events(ctx, 0, "thread", 4096)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, _, err := e.GetThreadStreamSnapshot(ctx, "thread", false, BoundedThreadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	failureOracle(t, append(failureStreamFixtures("steer", events), Object{"name": "steer", "projection": p, "stream": snapshot}))
}

func TestParkedSteerNeverStartsAfterTargetEnds(t *testing.T) {
	for _, promote := range []bool{false, true} {
		e, ctx := coreEngineFixture(t)
		e.Steer = func(context.Context, RunRequest) error { t.Error("unexpected steer"); return nil }
		coreSend(t, e, ctx, "a", "first", false)
		coreUpdate(t, e, func(p Object) error { find(p, "runs", coreRunID(1))["status"] = "starting"; return nil })
		cmd := sendCommand("steer-b", "b")
		cmd["dispatchMode"] = Object{"type": "steer_active", "targetRunId": coreRunID(1)}
		if promote {
			coreSend(t, e, ctx, "b", "second", true)
			cmd = coreCommand("queued-message.promote-to-steer", "promote-b")
			cmd["targetRunId"], cmd["queuedRunId"] = coreRunID(1), coreRunID(2)
		}
		if _, err := e.Dispatch(ctx, cmd); err != nil {
			t.Fatal(err)
		}
		if find(coreProjection(t, e), "runs", coreRunID(2))["steerWhenReadyRunId"] != coreRunID(1) {
			t.Fatal("not parked")
		}
		if err := e.finishRun(ctx, "thread", coreRunID(1), "failed", errors.New("no provider turn")); err != nil {
			t.Fatal(err)
		}
		p := coreProjection(t, e)
		queued := find(p, "runs", coreRunID(2))
		if queued["queueHeld"] != true || queued["steerWhenReadyRunId"] != nil || canStartQueued(p, queued) || find(p, "turnItems", "item:steer-error:b") == nil {
			t.Fatal("parked steer silently became a task")
		}
	}
}

func TestAutoSteerFallsBackToQueuedRunWhenNotDelivered(t *testing.T) {
	for _, tc := range []struct {
		name     string
		explicit bool
		steerErr error
		wantRun2 bool
	}{
		{name: "auto-not-delivered-queues-run2", explicit: false, steerErr: ErrSteerNotDelivered, wantRun2: true},
		{name: "explicit-not-delivered-fails", explicit: true, steerErr: ErrSteerNotDelivered, wantRun2: false},
		{name: "auto-unconfirmed-fails", explicit: false, steerErr: errors.New("unconfirmed"), wantRun2: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, root := coreEngineFixture(t)
			ctx, cancel := context.WithTimeout(root, 5*time.Second)
			defer cancel()
			finishFirst := make(chan struct{})
			steerCalled := make(chan struct{}, 1)
			run2Prompt := make(chan string, 1)
			e.Steer = func(_ context.Context, _ RunRequest) error {
				select {
				case steerCalled <- struct{}{}:
				default:
				}
				return tc.steerErr
			}
			ready := make(chan struct{})
			e.Runner = func(ctx context.Context, req RunRequest, emit func(RunEvent) error) error {
				if req.RunID == coreRunID(2) {
					run2Prompt <- req.Prompt
					return emit(RunEvent{Type: "turn.completed", Data: Object{}})
				}
				caps := provider.Capabilities("codex")
				if err := emit(RunEvent{Type: "session.started", Data: Object{"nativeThreadId": "native", "cwd": req.Cwd, "capabilities": caps}}); err != nil {
					return err
				}
				if err := emit(RunEvent{Type: "turn.started", Data: Object{"nativeTurnId": "turn1"}}); err != nil {
					return err
				}
				close(ready)
				select {
				case <-finishFirst:
					return emit(RunEvent{Type: "turn.completed", Data: Object{}})
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			if err := e.Start(ctx); err != nil {
				t.Fatal(err)
			}
			wake, unsub := e.Store.Subscribe()
			defer unsub()
			coreSend(t, e, ctx, "a", "first", false)
			select {
			case <-ready:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			cmd := sendCommand("send-b", "b")
			cmd["text"] = "second message"
			if tc.explicit {
				cmd["dispatchMode"] = Object{"type": "steer_active", "targetRunId": coreRunID(1)}
			} else {
				cmd["dispatchMode"] = Object{"type": "start_immediately"}
				cmd["deliveryIntent"] = "auto"
			}
			if _, err := e.Dispatch(ctx, cmd); err != nil {
				t.Fatal(err)
			}
			select {
			case <-steerCalled:
			case <-ctx.Done():
				t.Fatal("steer was not attempted")
			}
			if tc.wantRun2 {
				p := waitProjection(t, ctx, e, wake, func(p Object) bool {
					return find(p, "runs", coreRunID(2)) != nil && find(p, "messages", "b")["runId"] == coreRunID(2)
				})
				if find(p, "turnItems", "item:steer-error:b") != nil {
					t.Fatal("auto fallback emitted steer-error notice")
				}
				close(finishFirst)
				select {
				case got := <-run2Prompt:
					if got != "second message" {
						t.Fatalf("unexpected run 2 prompt %q", got)
					}
				case <-ctx.Done():
					t.Fatal("run 2 did not start after run 1 finished")
				}
				p = waitProjection(t, ctx, e, wake, func(p Object) bool {
					r2 := find(p, "runs", coreRunID(2))
					item := find(p, "turnItems", "item:b")
					return r2 != nil && r2["status"] == "completed" && item != nil && item["status"] == "completed" && item["inputIntent"] == "turn_start"
				})
				if find(p, "turnItems", "item:steer-error:b") != nil {
					t.Fatal("auto fallback emitted steer-error notice after run 2 completed")
				}
				return
			}
			close(finishFirst)
			p := waitProjection(t, ctx, e, wake, func(p Object) bool {
				item := find(p, "turnItems", "item:b")
				return item != nil && item["status"] == "failed" && find(p, "turnItems", "item:steer-error:b") != nil
			})
			noticeMsg := Text(find(p, "turnItems", "item:steer-error:b")["message"])
			if tc.name == "explicit-not-delivered-fails" && !strings.Contains(noticeMsg, "not delivered") {
				t.Fatalf("expected 'not delivered' notice, got %q", noticeMsg)
			}
			if tc.name == "auto-unconfirmed-fails" && !strings.Contains(noticeMsg, "could not be confirmed") {
				t.Fatalf("expected 'could not be confirmed' notice, got %q", noticeMsg)
			}
			if find(p, "runs", coreRunID(2)) != nil {
				t.Fatal("unexpected fallback run created")
			}
		})
	}
}

func TestAutoFollowUpQueuesAfterSameProviderModelSwitch(t *testing.T) {
	e, root := coreEngineFixture(t)
	ctx, cancel := context.WithTimeout(root, 5*time.Second)
	defer cancel()
	steered := false
	e.Steer = func(context.Context, RunRequest) error {
		steered = true
		return nil
	}
	started := make(chan struct{})
	finishFirst := make(chan struct{})
	run2Model := make(chan string, 1)
	e.Runner = func(ctx context.Context, req RunRequest, emit func(RunEvent) error) error {
		if req.RunID == coreRunID(2) {
			run2Model <- req.Model
			return nil
		}
		caps := provider.Capabilities("codex")
		Obj(caps["turns"])["supportsActiveSteering"] = true
		if err := emit(RunEvent{Type: "session.started", Data: Object{"nativeThreadId": "native", "cwd": req.Cwd, "capabilities": caps}}); err != nil {
			return err
		}
		if err := emit(RunEvent{Type: "turn.started", Data: Object{"nativeTurnId": "turn1"}}); err != nil {
			return err
		}
		close(started)
		select {
		case <-finishFirst:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if err := e.Start(ctx); err != nil {
		t.Fatal(err)
	}
	wake, unsub := e.Store.Subscribe()
	defer unsub()
	coreSend(t, e, ctx, "a", "first", false)
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	switchCmd := coreCommand("thread.model-selection.set", "switch-model")
	switchCmd["modelSelection"] = Object{"instanceId": "codex", "model": "next-model"}
	if _, err := e.Dispatch(ctx, switchCmd); err != nil {
		t.Fatal(err)
	}
	cmd := sendCommand("send-b", "b")
	cmd["dispatchMode"] = Object{"type": "start_immediately"}
	cmd["deliveryIntent"] = "auto"
	cmd["text"] = "run on next model"
	delete(cmd, "modelSelection")
	if _, err := e.Dispatch(ctx, cmd); err != nil {
		t.Fatal(err)
	}
	p := waitProjection(t, ctx, e, wake, func(p Object) bool {
		return find(p, "runs", coreRunID(2)) != nil
	})
	if steered {
		t.Fatal("auto follow-up steered into active run after model switch")
	}
	if got := Text(Obj(find(p, "runs", coreRunID(2))["modelSelection"])["model"]); got != "next-model" {
		t.Fatalf("queued run 2 model = %q, want next-model", got)
	}
	close(finishFirst)
	select {
	case got := <-run2Model:
		if got != "next-model" {
			t.Fatalf("run 2 executed with model %q, want next-model", got)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}
