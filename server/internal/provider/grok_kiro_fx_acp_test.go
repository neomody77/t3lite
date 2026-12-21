package provider

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeFakeExecutable(t *testing.T, dir, name, script string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestGrokSnapshotRunSteerAndQuestion(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "grok.log")
	bin := writeFakeExecutable(t, dir, "fake-grok", `#!/usr/bin/env python3
import json, os, sys
log = open(`+jsonQuote(logPath)+`, "a")
log.write(json.dumps({"argv": sys.argv[1:], "referrer": os.environ.get("GROK_OAUTH2_REFERRER", "")}) + "\n")
log.flush()
if len(sys.argv) > 1 and sys.argv[1] == "--version":
    print("grok 0.4.2")
    sys.exit(0)
if len(sys.argv) > 1 and sys.argv[1] == "models":
    print("You are logged in")
    print("grok-build")
    print("grok-4-fast")
    sys.exit(0)
def send(obj):
    sys.stdout.write(json.dumps(obj) + "\n")
    sys.stdout.flush()
prompt_rid = None
for line in sys.stdin:
    line = line.strip()
    if not line:
        continue
    msg = json.loads(line)
    log.write(json.dumps({"in": msg}) + "\n")
    log.flush()
    m = msg.get("method")
    rid = msg.get("id")
    if m == "initialize":
        send({"jsonrpc": "2.0", "id": rid, "result": {"protocolVersion": 1, "agentInfo": {"version": "0.4.2"}, "authMethods": [{"id": "cached_token"}]}})
    elif m == "session/new":
        send({"jsonrpc": "2.0", "id": rid, "result": {"sessionId": "grok-s1", "models": {"currentModelId": "grok-build", "availableModels": [{"modelId": "grok-build"}, {"modelId": "grok-4-fast"}]}, "modes": {"currentModeId": "build", "availableModes": [{"id": "build"}, {"id": "plan"}]}}})
    elif m == "session/set_model":
        send({"jsonrpc": "2.0", "id": rid, "result": {}})
    elif m == "session/set_mode":
        send({"jsonrpc": "2.0", "id": rid, "result": {}})
    elif m == "session/prompt":
        prompt_rid = rid
        send({"jsonrpc": "2.0", "id": "q1", "method": "x.ai/ask_user_question", "params": {"title": "Pick one", "questions": [{"id": "choice", "question": "Pick one"}]}})
    elif rid == "q1":
        send({"jsonrpc": "2.0", "method": "session/update", "params": {"update": {"sessionUpdate": "agent_message_chunk", "content": {"type": "text", "text": "waiting-for-steer"}}}})
    elif m == "_x.ai/interject":
        send({"jsonrpc": "2.0", "id": rid, "result": {"status": "queued"}})
        send({"jsonrpc": "2.0", "id": prompt_rid, "result": {"stopReason": "end_turn"}})
`)
	m, err := New(Config{BaseDir: dir, ProbeTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	snaps, err := m.Snapshot(context.Background(), map[string]any{
		"grok": map[string]any{"driver": "grok", "enabled": true, "config": map[string]any{"binaryPath": bin}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(snaps) != 1 || snaps[0]["installed"] != true || snaps[0]["version"] != "0.4.2" || obj(snaps[0]["auth"])["status"] != "authenticated" {
		t.Fatalf("unexpected grok snapshot: %#v", snaps)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	events := make(chan Event, 32)
	errCh := make(chan error, 1)
	go func() {
		errCh <- m.Run(ctx, Request{
			RunID:              "r-grok",
			ThreadID:           "t-grok",
			ProviderInstanceID: "grok",
			Cwd:                dir,
			Prompt:             "hello",
			Model:              "grok-4-fast",
			RuntimeMode:        "full-access",
			InteractionMode:    "plan",
			Options:            map[string]any{"reasoningEffort": "high"},
			Instance:           map[string]any{"driver": "grok", "enabled": true, "config": map[string]any{"binaryPath": bin}},
		}, func(ev Event) {
			events <- ev
		})
	}()

	var gotText, gotQuestion bool
	for !(gotText && gotQuestion) {
		select {
		case ev := <-events:
			if ev.Type == "question.requested" {
				gotQuestion = true
				if err := m.Respond("r-grok", str(ev.Data["requestId"]), map[string]any{"answers": map[string]any{"choice": "yes"}}); err != nil {
					t.Fatal(err)
				}
			}
			if ev.Type == "text.delta" && strings.Contains(str(ev.Data["delta"]), "waiting-for-steer") {
				gotText = true
			}
		case err := <-errCh:
			t.Fatalf("grok run exited early: %v", err)
		case <-ctx.Done():
			t.Fatal("timed out waiting for grok events")
		}
	}

	if err := m.Steer(ctx, "r-grok", Request{Prompt: "adjust course"}); err != nil {
		t.Fatalf("grok steer failed: %v", err)
	}
	if err := <-errCh; err != nil {
		t.Fatalf("grok run failed: %v", err)
	}
	rawLog, _ := os.ReadFile(logPath)
	logText := string(rawLog)
	for _, want := range []string{`"clientType": "extension"`, `"--always-approve"`, `"reasoningEffort": "high"`, `"_x.ai/interject"`, `"adjust course"`, `"GROK_OAUTH2_REFERRER"`} {
		if want == `"GROK_OAUTH2_REFERRER"` {
			if !strings.Contains(logText, `"referrer": "t3code"`) {
				t.Fatalf("missing referrer in log:\n%s", logText)
			}
			continue
		}
		if !strings.Contains(logText, want) {
			t.Fatalf("missing %s in grok log:\n%s", want, logText)
		}
	}
}

func TestKiroSnapshotSteerCompactAndAllowOnce(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "kiro.log")
	bin := writeFakeExecutable(t, dir, "fake-kiro", `#!/usr/bin/env python3
import json, sys
log = open(`+jsonQuote(logPath)+`, "a")
log.write(json.dumps({"argv": sys.argv[1:]}) + "\n")
log.flush()
if sys.argv[1:] == ["--version"]:
    print("kiro-cli 1.2.0")
    sys.exit(0)
if sys.argv[1:] == ["whoami", "--format", "json"]:
    print(json.dumps({"accountType": "builder_id", "email": "dev@example.com"}))
    sys.exit(0)
if sys.argv[1:] == ["chat", "--list-models", "--format", "json"]:
    print(json.dumps({"default_model": "claude-sonnet", "models": [{"model_id": "claude-sonnet", "model_name": "Claude Sonnet"}]}))
    sys.exit(0)
def send(obj):
    sys.stdout.write(json.dumps(obj) + "\n")
    sys.stdout.flush()
prompt_rid = None
for line in sys.stdin:
    line = line.strip()
    if not line:
        continue
    msg = json.loads(line)
    log.write(json.dumps({"in": msg}) + "\n")
    log.flush()
    m = msg.get("method")
    rid = msg.get("id")
    if m == "initialize":
        send({"jsonrpc": "2.0", "id": rid, "result": {"protocolVersion": 1, "agentCapabilities": {"_meta": {"kiro": {"extensionMethods": ["_kiro/session/compact"]}}}}})
    elif m == "session/new":
        send({"jsonrpc": "2.0", "id": rid, "result": {"sessionId": "kiro-s1", "configOptions": [{"id": "autopilot", "currentValue": "off", "options": [{"value": "off"}, {"value": "on"}]}, {"id": "effortLevel", "currentValue": "medium", "options": [{"value": "low"}, {"value": "high"}]}]}})
    elif m == "session/set_config_option":
        send({"jsonrpc": "2.0", "id": rid, "result": {"configOptions": []}})
    elif m == "session/prompt":
        prompt_rid = rid
        send({"jsonrpc": "2.0", "id": "perm1", "method": "session/request_permission", "params": {"toolCall": {"toolCallId": "tc1", "title": "run"}, "options": [{"optionId": "always", "kind": "allow_always"}, {"optionId": "once", "kind": "allow_once"}]}})
    elif rid == "perm1":
        send({"jsonrpc": "2.0", "method": "session/update", "params": {"update": {"sessionUpdate": "agent_message_chunk", "content": {"type": "text", "text": "perm-ok"}}}})
    elif m == "_session/steer":
        send({"jsonrpc": "2.0", "id": rid, "result": {"ok": True}})
        send({"jsonrpc": "2.0", "id": prompt_rid, "result": {"stopReason": "end_turn"}})
    elif m == "_kiro/session/compact":
        send({"jsonrpc": "2.0", "id": rid, "result": {"compacted": True}})
`)
	m, err := New(Config{BaseDir: dir, ProbeTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	inst := map[string]any{"driver": "kiro", "enabled": true, "config": map[string]any{"binaryPath": bin}}
	snaps, err := m.Snapshot(context.Background(), map[string]any{"kiro": inst})
	if err != nil {
		t.Fatal(err)
	}
	if snaps[0]["version"] != "1.2.0" || obj(snaps[0]["auth"])["status"] != "authenticated" {
		t.Fatalf("unexpected kiro snapshot: %#v", snaps)
	}
	models, _ := snaps[0]["models"].([]map[string]any)
	if len(models) < 2 {
		t.Fatalf("expected listed kiro models, got %#v", snaps[0]["models"])
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	events := make(chan Event, 32)
	errCh := make(chan error, 1)
	go func() {
		errCh <- m.Run(ctx, Request{
			RunID:              "r-kiro",
			ThreadID:           "t-kiro",
			ProviderInstanceID: "kiro",
			Cwd:                dir,
			Prompt:             "go",
			RuntimeMode:        "full-access",
			Options:            map[string]any{"reasoningEffort": "high"},
			Instance:           inst,
		}, func(ev Event) { events <- ev })
	}()
	for {
		select {
		case ev := <-events:
			if ev.Type == "text.delta" && strings.Contains(str(ev.Data["delta"]), "perm-ok") {
				if err := m.Steer(ctx, "r-kiro", Request{Prompt: "redirect"}); err != nil {
					t.Fatalf("kiro steer failed: %v", err)
				}
				goto waitDone
			}
		case err := <-errCh:
			t.Fatalf("kiro run exited early: %v", err)
		case <-ctx.Done():
			t.Fatal("timed out waiting for kiro")
		}
	}
waitDone:
	if err := <-errCh; err != nil {
		t.Fatalf("kiro run failed: %v", err)
	}

	if err := m.Run(ctx, Request{
		RunID:              "r-kiro-compact",
		ThreadID:           "t-kiro-c",
		ProviderInstanceID: "kiro",
		Cwd:                dir,
		Prompt:             "/compact",
		Instance:           inst,
	}, nil); err != nil {
		t.Fatalf("kiro /compact failed: %v", err)
	}

	rawLog, _ := os.ReadFile(logPath)
	logText := string(rawLog)
	for _, want := range []string{`"--agent-engine=v3"`, `"configId": "autopilot", "sessionId": "kiro-s1", "value": "on"`, `"optionId": "once"`, `"_session/steer"`, `"_kiro/session/compact"`} {
		if !strings.Contains(logText, want) {
			t.Fatalf("missing %s in kiro log:\n%s", want, logText)
		}
	}
	if strings.Contains(logText, `"optionId": "always"`) {
		t.Fatalf("kiro must never auto-approve allow_always:\n%s", logText)
	}
}

func TestFxAndACPRegistry(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "fx.log")
	bin := writeFakeExecutable(t, dir, "fake-fx", `#!/usr/bin/env python3
import json, sys
log = open(`+jsonQuote(logPath)+`, "a")
log.write(json.dumps({"argv": sys.argv[1:]}) + "\n")
log.flush()
if sys.argv[1:] == ["--version"]:
    print("fx 0.0.14")
    sys.exit(0)
if sys.argv[1:] == ["status", "--json"]:
    print(json.dumps({"auth": {"authenticated": True, "label": "local"}}))
    sys.exit(0)
if sys.argv[1:] == ["models", "--json"]:
    print(json.dumps({"ids": ["anthropic:sonnet-4", "openai:gpt-5"]}))
    sys.exit(0)
def send(obj):
    sys.stdout.write(json.dumps(obj) + "\n")
    sys.stdout.flush()
for line in sys.stdin:
    line = line.strip()
    if not line:
        continue
    msg = json.loads(line)
    log.write(json.dumps({"in": msg}) + "\n")
    log.flush()
    m = msg.get("method")
    rid = msg.get("id")
    if m == "initialize":
        send({"jsonrpc": "2.0", "id": rid, "result": {"protocolVersion": 1}})
    elif m == "session/new":
        send({"jsonrpc": "2.0", "id": rid, "result": {"sessionId": "fx-s1", "configOptions": [{"id": "mode", "currentValue": "code", "options": [{"value": "ask"}, {"value": "full-access"}]}, {"id": "provider", "currentValue": "openai", "options": [{"value": "anthropic"}, {"value": "openai"}]}, {"id": "model", "currentValue": "gpt-5", "options": [{"value": "sonnet-4"}, {"value": "gpt-5"}]}, {"id": "effort", "currentValue": "medium", "options": [{"value": "high"}]}]}})
    elif m == "session/set_config_option":
        send({"jsonrpc": "2.0", "id": rid, "result": {}})
    elif m == "session/prompt":
        send({"jsonrpc": "2.0", "method": "session/update", "params": {"update": {"sessionUpdate": "agent_message_chunk", "content": {"type": "text", "text": "fx-ok"}}}})
        send({"jsonrpc": "2.0", "id": rid, "result": {"stopReason": "end_turn"}})
`)

	receiptDir := filepath.Join(dir, "userdata", "cache", "acp-registry", "go-binary-installs")
	if err := os.MkdirAll(receiptDir, 0o700); err != nil {
		t.Fatal(err)
	}
	receiptBytes, _ := json.Marshal(map[string]any{
		"agentId":        "my-agent",
		"version":        "2.3.4",
		"executablePath": bin,
	})
	if err := os.WriteFile(filepath.Join(receiptDir, "my-agent.json"), receiptBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	regBytes, _ := json.Marshal(map[string]any{
		"agents": []any{map[string]any{
			"id":      "my-agent",
			"version": "2.3.4",
			"distribution": map[string]any{
				"binary": map[string]any{
					acpRegistryPlatformKey(): map[string]any{"args": []string{"acp"}},
				},
			},
		}},
	})
	if err := os.WriteFile(filepath.Join(dir, "userdata", "cache", "acp-registry", "registry.json"), regBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	m, err := New(Config{BaseDir: dir, ProbeTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	fxInst := map[string]any{"driver": "fx", "enabled": true, "config": map[string]any{"binaryPath": bin}}
	regInst := map[string]any{"driver": "acpRegistry", "enabled": true, "config": map[string]any{"source": "registry", "agentId": "my-agent"}}
	snaps, err := m.Snapshot(context.Background(), map[string]any{"fx": fxInst, "reg": regInst})
	if err != nil {
		t.Fatal(err)
	}
	if snaps[0]["version"] != "0.0.14" || snaps[1]["version"] != "2.3.4" || snaps[1]["installed"] != true {
		t.Fatalf("unexpected fx/acpRegistry snapshots: %#v", snaps)
	}

	if err := m.Run(context.Background(), Request{
		RunID:              "r-fx",
		ThreadID:           "t-fx",
		ProviderInstanceID: "fx",
		Cwd:                dir,
		Prompt:             "hello",
		Model:              "anthropic:sonnet-4",
		RuntimeMode:        "full-access",
		Options:            map[string]any{"effort": "high"},
		Instance:           fxInst,
	}, nil); err != nil {
		t.Fatalf("fx run failed: %v", err)
	}
	if err := m.Run(context.Background(), Request{
		RunID:              "r-reg",
		ThreadID:           "t-reg",
		ProviderInstanceID: "reg",
		Cwd:                dir,
		Prompt:             "hello",
		Instance:           regInst,
	}, nil); err != nil {
		t.Fatalf("acpRegistry run failed: %v", err)
	}
	rawLog, _ := os.ReadFile(logPath)
	logText := string(rawLog)
	for _, want := range []string{`"profileMcpServers": true`, `"configId": "mode", "sessionId": "fx-s1", "value": "full-access"`, `"configId": "provider", "sessionId": "fx-s1", "value": "anthropic"`, `"configId": "model", "sessionId": "fx-s1", "value": "sonnet-4"`, `"configId": "effort", "sessionId": "fx-s1", "value": "high"`} {
		if !strings.Contains(logText, want) {
			t.Fatalf("missing %s in fx log:\n%s", want, logText)
		}
	}
}

func jsonQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
