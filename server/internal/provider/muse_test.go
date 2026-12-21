package provider

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMuseSnapshotRunSteerApprovalsAndCompact(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "muse.log")
	bin := writeFakeExecutable(t, dir, "fake-muse", `#!/usr/bin/env python3
import json, os, sys
log = open(`+jsonQuote(logPath)+`, "a")
log.write(json.dumps({"argv": sys.argv[1:], "metaKey": os.environ.get("META_API_KEY", ""), "noAutoUpdate": os.environ.get("MUSE_NO_AUTO_UPDATE", "")}) + "\n")
log.flush()
if sys.argv[1:] == ["--version"]:
    print("muse 0.9.1")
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
        send({"jsonrpc": "2.0", "id": rid, "result": {"serverInfo": {"name": "muse"}}})
    elif m == "model/list":
        send({"jsonrpc": "2.0", "id": rid, "result": {"models": [{"id": "meta-llama-5", "displayName": "Llama 5", "reasoningEfforts": ["low", "high"]}]}})
    elif m == "session/start":
        send({"jsonrpc": "2.0", "id": rid, "result": {"sessionId": "muse-s1"}})
    elif m == "session/compact":
        send({"jsonrpc": "2.0", "id": rid, "result": {"ok": True}})
    elif m == "turn/start":
        send({"jsonrpc": "2.0", "id": rid, "result": {"turnId": "turn-42"}})
        send({"jsonrpc": "2.0", "method": "item/started", "params": {"item": {"id": "it1", "type": "reasoning"}}})
        send({"jsonrpc": "2.0", "method": "item/delta", "params": {"itemId": "it1", "delta": {"text": "plan"}}})
        send({"jsonrpc": "2.0", "method": "item/started", "params": {"item": {"id": "tc1", "type": "toolCall", "toolName": "shell"}}})
        send({"jsonrpc": "2.0", "method": "item/delta", "params": {"itemId": "tc1", "delta": {"visibleOutput": "out"}}})
        send({"jsonrpc": "2.0", "method": "approval/requested", "params": {"approvalId": "ap1", "title": "run shell", "availableChoices": ["allowOnce", "deny"]}})
    elif m == "approval/decide":
        send({"jsonrpc": "2.0", "method": "item/completed", "params": {"item": {"id": "tc1", "type": "toolCall", "status": "completed", "output": "done"}}})
        send({"jsonrpc": "2.0", "method": "item/started", "params": {"item": {"id": "am1", "type": "agentMessage"}}})
        send({"jsonrpc": "2.0", "method": "item/delta", "params": {"itemId": "am1", "delta": {"text": "muse-ready"}}})
    elif m == "turn/steer":
        send({"jsonrpc": "2.0", "id": rid, "result": {"ok": True}})
        send({"jsonrpc": "2.0", "method": "item/completed", "params": {"item": {"id": "am1", "type": "agentMessage"}}})
        send({"jsonrpc": "2.0", "method": "turn/completed", "params": {"turnId": "turn-42", "status": "completed"}})
`)

	t.Setenv("META_API_KEY", "should-be-stripped")
	m, err := New(Config{BaseDir: dir, ProbeTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	inst := map[string]any{"driver": "muse", "enabled": true, "config": map[string]any{"binaryPath": bin}}
	snaps, err := m.Snapshot(context.Background(), map[string]any{"muse": inst})
	if err != nil {
		t.Fatal(err)
	}
	if snaps[0]["version"] != "0.9.1" || obj(snaps[0]["auth"])["status"] != "authenticated" {
		t.Fatalf("unexpected muse snapshot: %#v", snaps)
	}
	models := snaps[0]["models"].([]map[string]any)
	if len(models) != 1 || models[0]["slug"] != "meta-llama-5" {
		t.Fatalf("expected discovered muse model, got %#v", models)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	events := make(chan Event, 32)
	errCh := make(chan error, 1)
	go func() {
		errCh <- m.Run(ctx, Request{
			RunID:              "r-muse",
			ThreadID:           "t-muse",
			ProviderInstanceID: "muse",
			Cwd:                dir,
			Prompt:             "hello",
			Model:              "meta-llama-5",
			RuntimeMode:        "approval-required",
			Instance:           inst,
		}, func(ev Event) { events <- ev })
	}()

	var sawApproval, sawText bool
	for !(sawApproval && sawText) {
		select {
		case ev := <-events:
			if ev.Type == "approval.requested" {
				sawApproval = true
				if err := m.Respond("r-muse", str(ev.Data["requestId"]), map[string]any{"decision": "accept"}); err != nil {
					t.Fatal(err)
				}
			}
			if ev.Type == "text.delta" && strings.Contains(str(ev.Data["delta"]), "muse-ready") {
				sawText = true
			}
		case err := <-errCh:
			t.Fatalf("muse run exited early: %v", err)
		case <-ctx.Done():
			t.Fatal("timed out waiting for muse events")
		}
	}

	if err := m.Steer(ctx, "r-muse", Request{Prompt: "steer-now"}); err != nil {
		t.Fatalf("muse steer failed: %v", err)
	}
	if err := <-errCh; err != nil {
		t.Fatalf("muse run failed: %v", err)
	}

	if err := m.Run(ctx, Request{
		RunID:              "r-muse-compact",
		ThreadID:           "t-muse-c",
		ProviderInstanceID: "muse",
		Cwd:                dir,
		Prompt:             "/compact",
		Instance:           inst,
	}, nil); err != nil {
		t.Fatalf("muse /compact failed: %v", err)
	}

	rawLog, _ := os.ReadFile(logPath)
	logText := string(rawLog)
	for _, want := range []string{`"metaKey": ""`, `"noAutoUpdate": "1"`, `"--disable-shell"`, `"approval/decide"`, `"allowOnce"`, `"turn/steer"`, `"expectedTurnId": "turn-42"`, `"session/compact"`} {
		if !strings.Contains(logText, want) {
			t.Fatalf("missing %s in muse log:\n%s", want, logText)
		}
	}
}
