package orchestration

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"t3lite.local/server/internal/provider"
)

func TestProviderSwitchCapabilitiesAndPrivacy(t *testing.T) {
	for _, driver := range []string{"codex", "claudeAgent", "antigravity", "unsupported"} {
		want := driver != "unsupported"
		caps := provider.Capabilities(driver)
		if Obj(caps["sessions"])["supportsProviderSwitchingViaHandoff"] != want {
			t.Fatal(driver)
		}
		Obj(caps["sessions"])["supportsProviderSwitchingViaHandoff"] = false
		session := Object{"driver": driver, "capabilities": caps}
		p := Object{"providerSessions": []any{session}, "providerHandoff": Object{"messages": []any{"private"}}}
		wire := ProjectThreadProjectionForWire(p)
		event := ProjectDomainEventForWire(Object{"type": "provider-session.updated", "payload": session})
		for _, row := range []Object{Obj(Arr(wire["providerSessions"])[0]), Obj(event["payload"])} {
			if Obj(Obj(row["capabilities"])["sessions"])["supportsProviderSwitchingViaHandoff"] != want {
				t.Fatal("stale capability", driver)
			}
		}
		if wire["providerHandoff"] != nil || p["providerHandoff"] == nil || Obj(caps["sessions"])["supportsProviderSwitchingViaHandoff"] != false {
			t.Fatal("mutated old record or exposed private transfer")
		}
	}
}

func TestProviderSwitchHistoryWindow(t *testing.T) {
	p := Object{"thread": Object{"id": "thread"}, "runs": []any{
		Object{"id": "past", "ordinal": 1, "startedAt": Now(), "status": "completed"},
		Object{"id": "reset", "ordinal": 2, "startedAt": Now(), "status": "completed", "freshContext": true},
		Object{"id": "pending", "ordinal": 3, "status": "queued"},
	}, "providerThreads": []any{Object{"id": "old", "providerInstanceId": "codex", "firstRunOrdinal": 1, "nativeThreadRef": Object{"nativeId": "private"}}}, "messages": []any{
		Object{"role": "user", "runId": "past", "text": "private"}, Object{"role": "user", "runId": "pending", "text": "private"},
		Object{"role": "user", "runId": "reset", "text": "opening"}, Object{"role": "user", "runId": "reset", "private": true, "text": "private"},
		Object{"role": "assistant", "runId": "reset", "id": "comment", "text": "private"},
	}, "turnItems": []any{Object{"messageId": "comment", "phase": "commentary"}}}
	for range 14 {
		p["messages"] = append(Arr(p["messages"]), Object{"role": "assistant", "runId": "reset", "text": strings.Repeat("界", 5000)})
	}
	p["messages"] = append(Arr(p["messages"]), Object{"role": "assistant", "runId": "reset", "text": "latest"})
	if err := switchConversation(p, "other", "codex", "codex"); err != nil {
		t.Fatal(err)
	}
	h := Obj(p["providerHandoff"])
	raw, _ := json.Marshal(h)
	if p["nativeResumeId"] != nil || strings.Contains(string(raw), "private") || !strings.Contains(string(raw), "opening") || !strings.Contains(string(raw), "latest") || integer(h["omittedItems"]) == 0 || len(raw) > maxForkHandoffBytes+512 || !utf8.Valid(raw) {
		t.Fatal("invalid handoff coverage")
	}
}

func TestProviderSwitchHeldQueue(t *testing.T) {
	e, ctx := coreEngineFixture(t)
	coreSend(t, e, ctx, "queued", "do not redirect", true)
	change := coreCommand("provider.switch", "held-switch")
	change["modelSelection"] = Object{"instanceId": "claude-local", "model": "test"}
	if _, err := e.Dispatch(ctx, change); err == nil || !strings.Contains(err.Error(), "queued") {
		t.Fatalf("queue guard: %v", err)
	}
	if Obj(coreProjection(t, e)["thread"])["providerInstanceId"] != "codex" {
		t.Fatal("rerouted held message")
	}
}
