package provider

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestCodexItemMapping(t *testing.T) {
	type frame = map[string]any
	var kinds []string
	var payloads []frame
	s := codexSession{nativeThread: "thread", nativeTurn: "turn", tools: map[string]frame{}, streamedMessages: map[string]bool{}, emit: func(kind string, data frame) { kinds = append(kinds, kind); payloads = append(payloads, data) }}
	send := func(method string, data frame) {
		t.Helper()
		if err := s.handle(frame{"method": method, "params": data}); err != nil {
			t.Fatal(err)
		}
	}
	send("item/started", frame{"item": frame{"type": "agentMessage", "id": "a", "phase": "commentary"}})
	send("item/agentMessage/delta", frame{"itemId": "a", "delta": "A"})
	send("item/completed", frame{"item": frame{"type": "agentMessage", "id": "a", "text": "A!"}})
	send("item/commandExecution/outputDelta", frame{"itemId": "c", "delta": "out"})
	send("item/plan/delta", frame{"itemId": "p", "delta": "#"})
	send("item/completed", frame{"item": frame{"type": "plan", "id": "p", "text": "# Plan"}})
	send("turn/plan/updated", frame{"turnId": "turn", "plan": []any{frame{"step": "check", "status": "inProgress"}}})
	send("item/completed", frame{"item": frame{"type": "agentMessage", "id": "b", "phase": "final_answer", "text": "B"}})
	want := []string{"text.started", "text.delta", "text.completed", "tool.delta", "plan.delta", "plan.completed", "plan.updated", "text.completed"}
	if !reflect.DeepEqual(kinds, want) {
		t.Fatalf("events %v", kinds)
	}
	if payloads[0]["phase"] != "commentary" || payloads[2]["itemId"] != "a" || payloads[2]["text"] != "A!" || payloads[3]["type"] != "commandExecution" || payloads[5]["text"] != "# Plan" || payloads[7]["phase"] != "final_answer" {
		t.Fatalf("payloads %v", payloads)
	}
}

func TestCodexReasoningEffortForwardedOnResumedTurn(t *testing.T) {
	dir := t.TempDir()
	capture := filepath.Join(dir, "codex-capture.jsonl")
	script := filepath.Join(dir, "mock-codex")
	body := `#!/usr/bin/env python3
import json, os, sys
cap = os.environ["CAPTURE"]
for line in sys.stdin:
    msg = json.loads(line)
    with open(cap, "a") as f:
        f.write(json.dumps(msg) + "\n")
    mid = msg.get("id")
    method = msg.get("method")
    if method == "initialize":
        sys.stdout.write(json.dumps({"id": mid, "result": {}}) + "\n")
    elif method == "thread/resume":
        sys.stdout.write(json.dumps({"id": mid, "result": {"thread": {"id": "codex-thread-1"}, "model": "gpt-5.4"}}) + "\n")
    elif method == "turn/start":
        sys.stdout.write(json.dumps({"id": mid, "result": {"turn": {"id": "turn-1"}}}) + "\n")
        sys.stdout.write(json.dumps({"method": "turn/completed", "params": {"threadId": "codex-thread-1", "turnId": "turn-1", "turn": {"id": "turn-1", "status": "completed"}}}) + "\n")
    sys.stdout.flush()
`
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	m, err := New(Config{BaseDir: dir, ProbeTimeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	req := Request{
		RunID:              "codex-run-1",
		ThreadID:           "app-thread-codex",
		Cwd:                dir,
		Prompt:             "hello",
		ProviderInstanceID: "codex",
		Model:              "gpt-5.5",
		InteractionMode:    "default",
		ResumeID:           "codex-thread-1",
		Options:            map[string]any{"reasoningEffort": "high"},
		Instance: map[string]any{
			"driver":  "codex",
			"enabled": true,
			"config":  map[string]any{"binaryPath": script},
			"environment": []any{
				map[string]any{"name": "CAPTURE", "value": capture},
			},
		},
	}
	if err := m.Run(context.Background(), req, func(Event) {}); err != nil {
		t.Fatal(err)
	}
	var sawTurnStart bool
	for _, f := range readCapture(t, capture) {
		if str(f["method"]) != "turn/start" {
			continue
		}
		sawTurnStart = true
		params := obj(f["params"])
		if str(params["model"]) != "gpt-5.5" {
			t.Fatalf("expected model gpt-5.5, got %v", params["model"])
		}
		if str(params["effort"]) != "high" {
			t.Fatalf("expected effort high on turn/start, got %v", params["effort"])
		}
		collab := obj(obj(params["collaborationMode"])["settings"])
		if str(collab["reasoning_effort"]) != "high" {
			t.Fatalf("expected collaborationMode.settings.reasoning_effort=high, got %v", collab)
		}
	}
	if !sawTurnStart {
		t.Fatal("missing turn/start frame")
	}
}

func TestCodexCapsUnboundedRetryErrors(t *testing.T) {
	type frame = map[string]any
	var warnings int
	s := codexSession{
		nativeThread:     "thread",
		nativeTurn:       "turn",
		tools:            map[string]frame{},
		streamedMessages: map[string]bool{},
		emit: func(kind string, _ frame) {
			if kind == "provider.warning" {
				warnings++
			}
		},
	}
	sendRetryErr := func() error {
		return s.handle(frame{
			"method": "error",
			"params": frame{
				"willRetry": true,
				"error":     frame{"message": "stream connection failed"},
			},
		})
	}
	for i := 0; i < 3; i++ {
		if err := sendRetryErr(); err != nil {
			t.Fatalf("retry %d unexpectedly failed: %v", i+1, err)
		}
	}
	if warnings != 3 {
		t.Fatalf("expected 3 warnings before reset, got %d", warnings)
	}
	if err := s.handle(frame{"method": "item/agentMessage/delta", "params": frame{"itemId": "a", "delta": "ok"}}); err != nil {
		t.Fatalf("delta failed: %v", err)
	}
	for i := 0; i < 5; i++ {
		if err := sendRetryErr(); err != nil {
			t.Fatalf("post-reset retry %d unexpectedly failed: %v", i+1, err)
		}
	}
	if warnings != 8 {
		t.Fatalf("expected 8 total warnings before cap, got %d", warnings)
	}
	err := sendRetryErr()
	if err == nil {
		t.Fatal("expected 6th consecutive retry error to fail")
	}
	if !reflect.DeepEqual(err.Error(), "Codex: stream connection failed (exceeded 5 consecutive retries)") {
		t.Fatalf("unexpected error: %v", err)
	}
}
