package orchestration

import (
	"strings"
	"testing"
)

func TestCoreModelSelectionDuringRun(t *testing.T) {
	for _, kind := range []string{"thread.model-selection.set", "provider.switch"} {
		t.Run(kind, func(t *testing.T) {
			e, ctx := coreEngineFixture(t)
			coreUpdate(t, e, func(p Object) error {
				p["runs"] = []any{Object{"id": "active", "status": "running", "modelSelection": Obj(p["thread"])["modelSelection"]}}
				p["nativeResumeId"] = "original"
				p["providerSessions"] = []any{Object{"id": "provider-session:active", "providerInstanceId": "codex", "status": "running"}}
				return nil
			})
			change := coreCommand(kind, "change-options")
			selection := Object{"instanceId": "codex", "model": "next", "options": []any{Object{"id": "effort", "value": "high"}}}
			change["modelSelection"] = selection
			if _, err := e.Dispatch(ctx, change); err != nil {
				t.Fatal(err)
			}
			busy := coreCommand(kind, "switch-busy")
			busy["modelSelection"] = Object{"instanceId": "claude-local", "model": "other"}
			if _, err := e.Dispatch(ctx, busy); err == nil || !strings.Contains(err.Error(), "active run") {
				t.Fatalf("expected active run rejection, got %v", err)
			}
			p := coreProjection(t, e)
			run := find(p, "runs", "active")
			if got := Obj(Obj(p["thread"])["modelSelection"]); !sameCoreSelection(got, selection) {
				t.Fatalf("next-turn selection = %v, want %v", got, selection)
			}
			if Obj(run["modelSelection"])["model"] != "fixture" || run["status"] != "running" {
				t.Fatalf("selection changed the active run: %v", run)
			}
			if p["nativeResumeId"] != "original" || find(p, "providerSessions", "provider-session:active")["status"] != "running" {
				t.Fatal("selection disturbed the active session")
			}
			want := "thread.model-selection-updated"
			if kind == "provider.switch" {
				want = "thread.provider-switched"
			}
			events, err := e.Store.Events(ctx, 0, "thread", 100)
			if err != nil || len(events) == 0 || events[len(events)-1].Body["type"] != want {
				t.Fatalf("expected %s, got %v, %v", want, events, err)
			}
		})
	}
}

func TestCoreModelSelectionSwitchChecksAndHandoff(t *testing.T) {
	e, ctx := coreEngineFixture(t)
	coreUpdate(t, e, func(p Object) error {
		p["nativeResumeId"] = "old-native"
		p["messages"] = []any{Object{"role": "user", "text": "history"}}
		p["providerSessions"] = []any{Object{"id": "old", "providerInstanceId": "codex", "status": "idle"}}
		p["providerThreads"] = []any{
			Object{"id": "source", "providerSessionId": "old", "providerInstanceId": "codex", "pendingBackgroundTasks": []any{"task"}},
			Object{"id": "target", "providerInstanceId": "claude-local", "nativeThreadRef": Object{"nativeId": "target-native"}},
		}
		return nil
	})
	for _, id := range []string{"disabled", "unknown", "claude-local"} {
		cmd := coreCommand("thread.model-selection.set", "reject-"+id)
		cmd["modelSelection"] = Object{"instanceId": id, "model": "next"}
		_, err := e.Dispatch(ctx, cmd)
		if err == nil || (id == "claude-local" && !strings.Contains(err.Error(), "background")) {
			t.Fatalf("expected rejection for %s, got %v", id, err)
		}
	}
	before := coreProjection(t, e)
	if find(before, "providerSessions", "old")["status"] != "idle" || before["nativeResumeId"] != "old-native" {
		t.Fatal("rejected change disturbed the old session")
	}
	coreUpdate(t, e, func(p Object) error {
		find(p, "providerThreads", "source")["pendingBackgroundTasks"] = []any{}
		return nil
	})
	cmd := coreCommand("thread.model-selection.set", "switch")
	cmd["modelSelection"] = Object{"instanceId": "claude-local", "model": "next"}
	if _, err := e.Dispatch(ctx, cmd); err != nil {
		t.Fatal(err)
	}
	p := coreProjection(t, e)
	if find(p, "providerSessions", "old")["status"] != "stopped" || p["nativeResumeId"] != "target-native" || Obj(p["thread"])["activeProviderThreadId"] != "target" {
		t.Fatal("switch did not detach the source and restore the target binding")
	}
	messages := Arr(Obj(p["providerHandoff"])["messages"])
	if len(messages) != 1 || Obj(messages[0])["text"] != "history" {
		t.Fatalf("missing conversation handoff: %v", messages)
	}
	events, err := e.Store.Events(ctx, 0, "thread", 100)
	if err != nil || len(events) == 0 || events[len(events)-1].Body["type"] != "thread.provider-switched" {
		t.Fatalf("expected provider switch event, got %v, %v", events, err)
	}
}
