package orchestration

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestFreshContextSnapshot(t *testing.T) {
	p := handoffSource()
	find(p, "runs", "boundary")["freshContext"] = true
	p["forkHandoff"] = "invalid pre-reset snapshot"
	for _, inherit := range []bool{true, false} {
		history, err := snapshotHandoff(p, "later", inherit)
		if err != nil || strings.Contains(history, "old-") || !strings.Contains(history, "boundary-user") || !strings.Contains(history, "later-assistant") {
			t.Fatalf("snapshot with inherit=%v: %q, %v", inherit, history, err)
		}
	}
}

func TestFreshContextScheduledPreservesPendingHandoff(t *testing.T) {
	p := handoffSource()
	r := find(p, "runs", "boundary")
	r["freshContext"], r["userMessageId"] = true, "boundary-user"
	msg := find(p, "messages", "boundary-user")
	msg["scheduledTaskId"] = "schedule"
	p["providerHandoff"] = Object{"targetInstanceId": "codex"}
	req := RunRequest{ProviderInstanceID: "codex", ResumeID: "parent-session"}
	if err := prepareConversation(nil, p, r, msg, &req); err != nil {
		t.Fatal(err)
	}
	if !req.FreshContext || req.ResumeID != "" || req.Context != nil || p["providerHandoff"] == nil || contextBoundaryOrdinal(p) != 0 {
		t.Fatal("scheduled fresh run must bypass history without retiring the thread's handoff")
	}
}

func TestFreshContextWorkerBoundary(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{true: "failure_before_session", false: "success"}[fail], func(t *testing.T) {
			e, ctx := coreEngineFixture(t)
			requests := make(chan RunRequest, 4)
			e.Runner = func(_ context.Context, req RunRequest, emit func(RunEvent) error) error {
				requests <- req
				if req.Prompt == "reset" {
					if fail {
						return errors.New("fixture failure")
					}
					return emit(RunEvent{Type: "session.started", Data: Object{"nativeThreadId": "new-session", "capabilities": Object{"sessions": Object{}}}})
				}
				return nil
			}
			coreUpdate(t, e, func(p Object) error {
				p["nativeResumeId"] = "old-native"
				p["providerThreads"] = []any{Object{"id": "target", "providerInstanceId": "claude-local", "nativeThreadRef": Object{"nativeId": "old-target"}}}
				p["runs"] = []any{Object{"id": "previous", "ordinal": 1, "status": "completed", "startedAt": Now(), "completedAt": Now()}}
				p["messages"] = []any{
					Object{"id": "imported", "role": "user", "text": "old-import"},
					Object{"id": "reply", "runId": "previous", "role": "assistant", "text": "old-reply"},
				}
				p["providerHandoff"] = Object{"targetInstanceId": "codex", "messages": []any{Object{"role": "user", "text": "old-switch"}}}
				p["contextTransfers"] = []any{Object{"id": "fork", "type": "fork", "targetThreadId": "thread", "status": "pending"}, Object{"id": "merge", "type": "merge_back", "targetThreadId": "thread", "status": "pending"}}
				if err := captureForkHandoff(handoffSource(), p, "boundary", false); err != nil {
					return err
				}
				p["mergeHandoffs"] = Object{"merge": p["forkHandoff"]}
				return nil
			})
			if err := e.Start(ctx); err != nil {
				t.Fatal(err)
			}
			wake, unsub := e.Store.Subscribe()
			defer unsub()
			for i, id := range []string{"reset", "retry", "switch"} {
				cmd := sendCommand("send-"+id, id)
				cmd["text"] = id
				if i == 0 {
					cmd["freshContext"] = true
					cmd["context"] = Object{"note": "current"}
				}
				if i == 2 {
					cmd["modelSelection"] = Object{"instanceId": "claude-local", "model": "next"}
				}
				if _, err := e.Dispatch(ctx, cmd); err != nil {
					t.Fatal(err)
				}
				p := waitProjection(t, ctx, e, wake, func(p Object) bool {
					return len(Arr(p["runs"])) > i+1 && Obj(Arr(p["runs"])[i+1])["completedAt"] != nil
				})
				req := <-requests
				data, _ := json.Marshal(req.Context)
				wantResume := ""
				if i == 1 && !fail {
					wantResume = "new-session"
				}
				if req.Prompt != id || req.ResumeID != wantResume || req.Fork != nil || strings.Contains(string(data), "old-") {
					t.Errorf("%s leaked history: prompt=%q resume=%q context=%s", id, req.Prompt, req.ResumeID, data)
				}
				if i == 0 {
					if !req.FreshContext || Obj(req.Context)["note"] != "current" || find(p, "messages", "imported") == nil {
						t.Error("reset lost current context or timeline")
					}
					if p["forkHandoff"] != nil || p["mergeHandoffs"] != nil || p["providerHandoff"] != nil || (fail && p["nativeResumeId"] != nil) {
						t.Error("stale conversation state after reset")
					}
					for _, transfer := range Arr(p["contextTransfers"]) {
						if Obj(transfer)["status"] != "superseded" {
							t.Error("pending transfer was not retired")
						}
					}
				}
				if i == 2 && (req.ProviderInstanceID != "claude-local" || !req.FreshContext || !strings.Contains(string(data), "retry")) {
					t.Errorf("switch missing new history or cache reset: %s", data)
				}
			}
		})
	}
}
