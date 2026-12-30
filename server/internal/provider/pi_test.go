package provider

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func writeFakePi(t *testing.T, script string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "fake-pi")
	content := "#!/usr/bin/env python3\n" + script
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func newTestPiManager(t *testing.T) *Manager {
	t.Helper()
	m, err := New(Config{BaseDir: t.TempDir(), ProbeTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	return m
}

func TestPiSnapshotDiscoveryAndRetryNoApprove(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "attempts.txt")
	bin := writeFakePi(t, `
import json, os, sys
args = sys.argv[1:]
if "--version" in args:
    print("1.10.0")
    sys.exit(0)
marker = `+mustJSON(marker)+`
with open(marker, "a") as f:
    f.write(" ".join(args) + "\n")
if "--no-approve" not in args:
    sys.stderr.write("startup dialog blocked\n")
    sys.exit(1)
for line in sys.stdin:
    req = json.loads(line)
    rid = req.get("id")
    t = req.get("type")
    if t == "get_state":
        print(json.dumps({"id": rid, "type": "response", "command": t, "success": True, "data": {
            "sessionFile": "/tmp/fake-session.jsonl",
            "sessionId": "sess-1",
            "thinkingLevel": "high",
            "model": {"provider": "tower-basalt", "id": "Qwen4-35B-A3B-Unbound v2.0", "contextWindow": 131072}
        }}), flush=True)
    elif t == "get_available_models":
        print(json.dumps({"id": rid, "type": "response", "command": t, "success": True, "data": {"models": [
            {
                "provider": "tower-basalt",
                "id": "Qwen4-35B-A3B-Unbound v2.0",
                "name": "Qwen4 Unbound",
                "reasoning": True,
                "thinkingLevelMap": {"minimal": None, "low": "low", "medium": "medium", "high": "high", "max": "max"},
                "serviceTiers": [{"id": "priority", "name": "Priority", "description": "Fast lane"}],
            },
            {
                "provider": "openrouter",
                "id": "anthropic/claude-4",
                "name": "Claude 4 (OR)",
                "reasoning": False,
            }
        ]}}), flush=True)
    elif t == "get_commands":
        print(json.dumps({"id": rid, "type": "response", "command": t, "success": True, "data": {"commands": [
            {"name": "skill:browser-skill", "description": "Automate browser", "source": "skill", "sourceInfo": {"path": "/tmp/bsk/SKILL.md", "scope": "global"}},
            {"name": "llama", "description": "Manage llama.cpp", "source": "extension"},
            {"name": "compact", "description": "Duplicate compact", "source": "builtin"},
        ]}}), flush=True)
`)
	m := newTestPiManager(t)
	snaps, err := m.Snapshot(context.Background(), map[string]any{
		"pi": map[string]any{
			"driver":  "pi",
			"enabled": true,
			"config":  map[string]any{"binaryPath": bin, "customModels": []any{"custom/local"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(snaps) != 1 {
		t.Fatalf("expected 1 snapshot, got %d", len(snaps))
	}
	snap := snaps[0]
	if snap["installed"] != true || snap["version"] != "1.10.0" || snap["status"] != "ready" {
		t.Fatalf("unexpected snapshot status: %#v", snap)
	}
	if obj(snap["auth"])["status"] != "authenticated" {
		t.Fatalf("unexpected auth: %#v", snap["auth"])
	}
	models := snap["models"].([]map[string]any)
	if len(models) != 4 {
		t.Fatalf("expected 4 models (default + 2 discovered + 1 custom), got %d: %#v", len(models), models)
	}
	if models[0]["slug"] != "default" || models[1]["slug"] != "tower-basalt/Qwen4-35B-A3B-Unbound v2.0" || models[1]["isDefault"] != true || models[1]["subProvider"] != "tower-basalt" {
		t.Fatalf("unexpected models[0..1]: %#v %#v", models[0], models[1])
	}
	descriptors := obj(models[1]["capabilities"])["optionDescriptors"].([]any)
	if len(descriptors) != 2 {
		t.Fatalf("expected thinking + serviceTier descriptors, got %#v", descriptors)
	}
	thinkingDesc := obj(descriptors[0])
	thinkingOpts := thinkingDesc["options"].([]any)
	// minimal is null, xhigh is absent, max is present -> off, low, medium, high, max (5 options)
	if thinkingDesc["id"] != "thinking" || len(thinkingOpts) != 5 {
		t.Fatalf("unexpected thinking descriptor: %#v", thinkingDesc)
	}
	if obj(thinkingOpts[3])["id"] != "high" || obj(thinkingOpts[3])["isDefault"] != true {
		t.Fatalf("expected high as default thinking level: %#v", thinkingOpts)
	}
	if models[2]["slug"] != "openrouter/anthropic/claude-4" || models[3]["slug"] != "custom/local" {
		t.Fatalf("unexpected models[2..3]: %#v %#v", models[2], models[3])
	}
	commands := snap["slashCommands"].([]any)
	if len(commands) != 2 || obj(commands[0])["name"] != "compact" || obj(commands[1])["name"] != "llama" {
		t.Fatalf("unexpected slashCommands: %#v", commands)
	}
	skills := snap["skills"].([]any)
	if len(skills) != 1 || obj(skills[0])["name"] != "browser-skill" || obj(skills[0])["scope"] != "user" || obj(skills[0])["path"] != "/tmp/bsk/SKILL.md" {
		t.Fatalf("unexpected skills: %#v", skills)
	}
	attempts, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(attempts)), "\n")
	if len(lines) != 2 || !strings.Contains(lines[1], "--no-approve") {
		t.Fatalf("expected retry with --no-approve, got %q", string(attempts))
	}
}

func TestPiRunFullTurnStreamingToolsAndModelSelection(t *testing.T) {
	cwd := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "rpc-log.jsonl")
	bin := writeFakePi(t, `
import json, os, sys
log_path = `+mustJSON(logPath)+`
def log(entry):
    with open(log_path, "a") as f:
        f.write(json.dumps(entry) + "\n")
log({"argv": sys.argv[1:], "env_mode": os.environ.get("T3_PI_RUNTIME_MODE"), "thread_id": os.environ.get("T3CODE_THREAD_ID")})
for line in sys.stdin:
    req = json.loads(line)
    log({"in": req})
    rid = req.get("id")
    t = req.get("type")
    if t == "get_state":
        print(json.dumps({"id": rid, "type": "response", "command": t, "success": True, "data": {
            "sessionFile": os.path.join(`+mustJSON(cwd)+`, "sess.jsonl"),
            "sessionId": "sess-1",
            "thinkingLevel": "off",
            "model": {"provider": "other", "id": "base", "contextWindow": 8192}
        }}), flush=True)
    elif t == "get_available_models":
        print(json.dumps({"id": rid, "type": "response", "command": t, "success": True, "data": {"models": [
            {"provider": "openrouter", "id": "anthropic/claude-4", "name": "Claude 4"}
        ]}}), flush=True)
    elif t == "set_model":
        print(json.dumps({"id": rid, "type": "response", "command": t, "success": True, "data": {
            "contextWindow": 200000
        }}), flush=True)
    elif t == "set_thinking_level":
        print(json.dumps({"id": rid, "type": "response", "command": t, "success": True, "data": {}}), flush=True)
    elif t == "prompt":
        print(json.dumps({"id": rid, "type": "response", "command": t, "success": True, "data": {}}), flush=True)
        print(json.dumps({"type": "agent_start"}), flush=True)
        print(json.dumps({"type": "message_start", "message": {"role": "assistant"}}), flush=True)
        print(json.dumps({"type": "message_update", "assistantMessageEvent": {"type": "thinking_delta", "delta": "Hmm..."}}), flush=True)
        print(json.dumps({"type": "message_update", "assistantMessageEvent": {"type": "text_start", "contentIndex": 0}}), flush=True)
        print(json.dumps({"type": "message_update", "assistantMessageEvent": {"type": "text_delta", "contentIndex": 0, "delta": "Hello "}}), flush=True)
        print(json.dumps({"type": "message_update", "assistantMessageEvent": {"type": "text_delta", "contentIndex": 0, "delta": "world"}}), flush=True)
        print(json.dumps({"type": "message_update", "assistantMessageEvent": {"type": "text_end", "contentIndex": 0, "content": "Hello world"}}), flush=True)
        print(json.dumps({"type": "tool_execution_start", "toolCallId": "tc-bash", "toolName": "bash", "args": {"command": "echo hi"}}), flush=True)
        print(json.dumps({"type": "tool_execution_update", "toolCallId": "tc-bash", "partialResult": {"content": [{"type": "text", "text": "h"}]}}), flush=True)
        print(json.dumps({"type": "tool_execution_update", "toolCallId": "tc-bash", "partialResult": {"content": [{"type": "text", "text": "hi\n"}]}}), flush=True)
        print(json.dumps({"type": "tool_execution_end", "toolCallId": "tc-bash", "toolName": "bash", "isError": False, "result": {"content": [{"type": "text", "text": "hi\n"}], "details": {"exitCode": 0}}}), flush=True)
        print(json.dumps({"type": "tool_execution_start", "toolCallId": "tc-read", "toolName": "read", "args": {"path": "a.txt"}}), flush=True)
        print(json.dumps({"type": "tool_execution_end", "toolCallId": "tc-read", "toolName": "read", "isError": False, "result": {"content": [{"type": "text", "text": "contents"}]}}), flush=True)
        print(json.dumps({"type": "message_end", "message": {"role": "assistant", "stopReason": "stop", "usage": {"input": 100, "output": 25, "cacheRead": 10, "cacheWrite": 5}}}), flush=True)
        print(json.dumps({"type": "agent_settled", "aborted": False}), flush=True)
`)
	m := newTestPiManager(t)
	var mu sync.Mutex
	var events []Event
	err := m.Run(context.Background(), Request{
		RunID:              "run-1",
		ThreadID:           "thread-1",
		Cwd:                cwd,
		Prompt:             "Say hi",
		ProviderInstanceID: "pi",
		Model:              "openrouter/anthropic/claude-4",
		RuntimeMode:        "auto-accept-edits",
		Options:            map[string]any{"thinking": "medium"},
		HostInstructions:   "Be concise.",
		Instance:           map[string]any{"driver": "pi", "enabled": true, "config": map[string]any{"binaryPath": bin}},
	}, func(ev Event) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	})
	if err != nil {
		t.Fatal(err)
	}
	hasEvent := func(kind string, match func(map[string]any) bool) bool {
		for _, ev := range events {
			if ev.Type == kind && (match == nil || match(ev.Data)) {
				return true
			}
		}
		return false
	}
	if !hasEvent("session.started", func(d map[string]any) bool {
		return d["driver"] == "pi" && obj(obj(d["capabilities"])["turns"])["supportsActiveSteering"] == true && obj(obj(d["capabilities"])["approvals"])["supportsFileReadApproval"] == false
	}) {
		t.Fatalf("missing expected session.started in %#v", events)
	}
	if !hasEvent("reasoning.delta", func(d map[string]any) bool { return d["delta"] == "Hmm..." }) {
		t.Fatalf("missing reasoning.delta in %#v", events)
	}
	if !hasEvent("text.completed", func(d map[string]any) bool { return d["text"] == "Hello world" }) {
		t.Fatalf("missing text.completed in %#v", events)
	}
	if !hasEvent("tool.delta", func(d map[string]any) bool { return d["itemId"] == "tc-bash" && d["delta"] == "i\n" }) {
		t.Fatalf("missing incremental tool.delta in %#v", events)
	}
	if !hasEvent("tool.completed", func(d map[string]any) bool {
		return d["itemId"] == "tc-bash" && d["type"] == "commandExecution" && d["exitCode"] == 0 && d["status"] == "completed"
	}) {
		t.Fatalf("missing bash tool.completed in %#v", events)
	}
	if !hasEvent("tool.completed", func(d map[string]any) bool {
		return d["itemId"] == "tc-read" && d["toolName"] == "read" && d["output"] == "contents"
	}) {
		t.Fatalf("missing read tool.completed in %#v", events)
	}
	if !hasEvent("usage", func(d map[string]any) bool {
		return d["inputTokens"] == 115 && d["outputTokens"] == 25 && d["maxTokens"] == 200000
	}) {
		t.Fatalf("missing usage in %#v", events)
	}
	if !hasEvent("turn.completed", nil) {
		t.Fatalf("missing turn.completed in %#v", events)
	}
	rawLog, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	logText := string(rawLog)
	if !strings.Contains(logText, `"provider": "openrouter", "modelId": "anthropic/claude-4"`) && !strings.Contains(logText, `"modelId": "anthropic/claude-4", "provider": "openrouter"`) {
		t.Fatalf("expected resolved provider/modelId in set_model, got:\n%s", logText)
	}
	if !strings.Contains(logText, `"type": "set_thinking_level"`) || !strings.Contains(logText, `"level": "medium"`) {
		t.Fatalf("expected set_thinking_level medium, got:\n%s", logText)
	}
	if !strings.Contains(logText, `"--append-system-prompt"`) || !strings.Contains(logText, `"--extension"`) || !strings.Contains(logText, `"env_mode": "auto-accept-edits"`) {
		t.Fatalf("missing expected launch args/env, got:\n%s", logText)
	}
}

func TestPiResumeSteerApprovalsQuestionsInterruptCompactAndError(t *testing.T) {
	t.Run("resume matches cwd", func(t *testing.T) {
		cwd := t.TempDir()
		realCwd, _ := filepath.EvalSymlinks(cwd)
		sessionFile := filepath.Join(t.TempDir(), "prev.jsonl")
		if err := os.WriteFile(sessionFile, []byte(`{"type":"session","cwd":`+mustJSON(realCwd)+`}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		argvPath := filepath.Join(t.TempDir(), "argv.json")
		bin := writeFakePi(t, `
import json, sys
with open(`+mustJSON(argvPath)+`, "w") as f:
    json.dump(sys.argv[1:], f)
for line in sys.stdin:
    req = json.loads(line)
    rid, t = req.get("id"), req.get("type")
    if t == "get_state":
        print(json.dumps({"id": rid, "type": "response", "command": t, "success": True, "data": {"sessionFile": `+mustJSON(sessionFile)+`}}), flush=True)
    elif t == "prompt":
        print(json.dumps({"id": rid, "type": "response", "command": t, "success": True, "data": {}}), flush=True)
        print(json.dumps({"type": "agent_end", "willRetry": False}), flush=True)
    elif t == "get_state" or rid.startswith("t3-settle-"):
        print(json.dumps({"id": rid, "type": "response", "command": "get_state", "success": True, "data": {"isStreaming": False, "isCompacting": False}}), flush=True)
`)
		m := newTestPiManager(t)
		err := m.Run(context.Background(), Request{
			RunID: "r-resume", ThreadID: "t-resume", Cwd: cwd, Prompt: "continue", ResumeID: sessionFile,
			ProviderInstanceID: "pi",
			Instance:           map[string]any{"driver": "pi", "enabled": true, "config": map[string]any{"binaryPath": bin}},
		}, func(Event) {})
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := os.ReadFile(argvPath)
		if !strings.Contains(string(raw), mustJSON(sessionFile)) || !strings.Contains(string(raw), `"--session"`) {
			t.Fatalf("expected --session %s in argv, got %s", sessionFile, string(raw))
		}
	})

	t.Run("steer approval caching and question", func(t *testing.T) {
		m := newTestPiManager(t)
		uiLog := filepath.Join(t.TempDir(), "ui.jsonl")
		bin := writeFakePi(t, `
import json, sys
def log(entry):
    with open(`+mustJSON(uiLog)+`, "a") as f:
        f.write(json.dumps(entry) + "\n")
for line in sys.stdin:
    req = json.loads(line)
    rid, t = req.get("id"), req.get("type")
    if t == "get_state":
        print(json.dumps({"id": rid, "type": "response", "command": t, "success": True, "data": {"sessionId": "s-ui"}}), flush=True)
    elif t == "prompt":
        print(json.dumps({"id": rid, "type": "response", "command": t, "success": True, "data": {}}), flush=True)
        print(json.dumps({"type": "agent_start"}), flush=True)
        print(json.dumps({"type": "extension_ui_request", "id": "c1", "method": "confirm", "title": "Allow edit?", "message": "edit foo.go"}), flush=True)
    elif t == "extension_ui_response":
        log(req)
        if req.get("id") == "c1":
            print(json.dumps({"type": "extension_ui_request", "id": "c2", "method": "confirm", "title": "Allow edit?", "message": "edit foo.go"}), flush=True)
        elif req.get("id") == "c2":
            print(json.dumps({"type": "extension_ui_request", "id": "q1", "method": "select", "title": "Pick mode", "options": ["fast", "safe"]}), flush=True)
        elif req.get("id") == "q1":
            pass
    elif t == "steer":
        log(req)
        print(json.dumps({"id": rid, "type": "response", "command": t, "success": True, "data": {}}), flush=True)
        print(json.dumps({"type": "agent_settled", "aborted": False}), flush=True)
`)
		turnStarted := make(chan struct{}, 1)
		gotConfirm := make(chan string, 2)
		gotQuestion := make(chan string, 1)
		done := make(chan error, 1)
		go func() {
			done <- m.Run(context.Background(), Request{
				RunID: "r-ui", ThreadID: "t-ui", Cwd: t.TempDir(), Prompt: "start",
				ProviderInstanceID: "pi",
				Instance:           map[string]any{"driver": "pi", "enabled": true, "config": map[string]any{"binaryPath": bin}},
			}, func(ev Event) {
				switch ev.Type {
				case "turn.started":
					select {
					case turnStarted <- struct{}{}:
					default:
					}
				case "approval.requested":
					gotConfirm <- str(ev.Data["requestId"])
				case "question.requested":
					gotQuestion <- str(ev.Data["requestId"])
				}
			})
		}()
		<-turnStarted
		c1 := <-gotConfirm
		if err := m.Respond("r-ui", c1, map[string]any{"decision": "acceptForSession"}); err != nil {
			t.Fatal(err)
		}
		q1 := <-gotQuestion
		// c2 should have been auto-confirmed from session cache without emitting approval.requested
		select {
		case dup := <-gotConfirm:
			t.Fatalf("expected cached session approval for c2, got approval.requested %s", dup)
		default:
		}
		if err := m.Respond("r-ui", q1, map[string]any{"answers": map[string]any{q1: map[string]any{"answers": []any{"safe"}}}}); err != nil {
			t.Fatal(err)
		}
		if err := m.Steer(context.Background(), "r-ui", Request{RunID: "r-ui", ThreadID: "t-ui", ProviderInstanceID: "pi", Prompt: "add tests"}); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		raw, _ := os.ReadFile(uiLog)
		text := string(raw)
		if !strings.Contains(text, `"id": "c2"`) || !strings.Contains(text, `"confirmed": true`) || !strings.Contains(text, `"value": "safe"`) || !strings.Contains(text, `"type": "steer"`) {
			t.Fatalf("unexpected ui/steer log:\n%s", text)
		}
	})

	t.Run("interrupt", func(t *testing.T) {
		m := newTestPiManager(t)
		abortSeen := filepath.Join(t.TempDir(), "abort.txt")
		bin := writeFakePi(t, `
import json, sys
for line in sys.stdin:
    req = json.loads(line)
    rid, t = req.get("id"), req.get("type")
    if t == "get_state":
        print(json.dumps({"id": rid, "type": "response", "command": t, "success": True, "data": {"sessionId": "s-int"}}), flush=True)
    elif t == "prompt":
        print(json.dumps({"id": rid, "type": "response", "command": t, "success": True, "data": {}}), flush=True)
        print(json.dumps({"type": "agent_start"}), flush=True)
    elif t == "abort":
        with open(`+mustJSON(abortSeen)+`, "w") as f:
            f.write("aborted")
        print(json.dumps({"type": "agent_settled", "aborted": True}), flush=True)
`)
		started := make(chan struct{}, 1)
		done := make(chan error, 1)
		go func() {
			done <- m.Run(context.Background(), Request{
				RunID: "r-int", ThreadID: "t-int", Cwd: t.TempDir(), Prompt: "wait",
				ProviderInstanceID: "pi",
				Instance:           map[string]any{"driver": "pi", "enabled": true, "config": map[string]any{"binaryPath": bin}},
			}, func(ev Event) {
				if ev.Type == "turn.started" {
					started <- struct{}{}
				}
			})
		}()
		<-started
		if err := m.Interrupt("r-int"); err != nil {
			t.Fatal(err)
		}
		err := <-done
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		if b, _ := os.ReadFile(abortSeen); string(b) != "aborted" {
			t.Fatalf("expected abort RPC to be sent")
		}
	})

	t.Run("compact", func(t *testing.T) {
		m := newTestPiManager(t)
		cmdLog := filepath.Join(t.TempDir(), "compact.json")
		bin := writeFakePi(t, `
import json, sys
for line in sys.stdin:
    req = json.loads(line)
    rid, t = req.get("id"), req.get("type")
    if t == "get_state" and rid == "init-state":
        print(json.dumps({"id": rid, "type": "response", "command": t, "success": True, "data": {"sessionId": "s-cmp"}}), flush=True)
    elif t == "compact":
        with open(`+mustJSON(cmdLog)+`, "w") as f:
            json.dump(req, f)
        print(json.dumps({"type": "compaction_start"}), flush=True)
        print(json.dumps({"id": rid, "type": "response", "command": t, "success": True, "data": {}}), flush=True)
        print(json.dumps({"type": "compaction_end", "result": {"summary": "done"}}), flush=True)
    elif t == "get_state":
        print(json.dumps({"id": rid, "type": "response", "command": t, "success": True, "data": {"isStreaming": False, "isCompacting": False}}), flush=True)
`)
		var completed bool
		err := m.Run(context.Background(), Request{
			RunID: "r-cmp", ThreadID: "t-cmp", Cwd: t.TempDir(), Prompt: "/compact keep API notes",
			ProviderInstanceID: "pi",
			Instance:           map[string]any{"driver": "pi", "enabled": true, "config": map[string]any{"binaryPath": bin}},
		}, func(ev Event) {
			if ev.Type == "turn.completed" {
				completed = true
			}
		})
		if err != nil || !completed {
			t.Fatalf("expected clean compact completion, err=%v completed=%v", err, completed)
		}
		raw, _ := os.ReadFile(cmdLog)
		if !strings.Contains(string(raw), `"customInstructions": "keep API notes"`) {
			t.Fatalf("expected customInstructions in compact RPC, got %s", string(raw))
		}
	})

	t.Run("model error", func(t *testing.T) {
		m := newTestPiManager(t)
		bin := writeFakePi(t, `
import json, sys
for line in sys.stdin:
    req = json.loads(line)
    rid, t = req.get("id"), req.get("type")
    if t == "get_state":
        print(json.dumps({"id": rid, "type": "response", "command": t, "success": True, "data": {"sessionId": "s-err"}}), flush=True)
    elif t == "prompt":
        print(json.dumps({"id": rid, "type": "response", "command": t, "success": True, "data": {}}), flush=True)
        print(json.dumps({"type": "message_end", "message": {"role": "assistant", "stopReason": "error", "errorMessage": "quota exceeded 429"}}), flush=True)
        print(json.dumps({"type": "agent_settled", "aborted": False}), flush=True)
`)
		var errEvent Event
		err := m.Run(context.Background(), Request{
			RunID: "r-err", ThreadID: "t-err", Cwd: t.TempDir(), Prompt: "boom",
			ProviderInstanceID: "pi",
			Instance:           map[string]any{"driver": "pi", "enabled": true, "config": map[string]any{"binaryPath": bin}},
		}, func(ev Event) {
			if ev.Type == "error" {
				errEvent = ev
			}
		})
		if err == nil || !strings.Contains(err.Error(), "quota exceeded 429") {
			t.Fatalf("expected model error, got %v", err)
		}
		if errEvent.Data["failureClass"] != "usage_limit" {
			t.Fatalf("expected usage_limit failureClass, got %#v", errEvent)
		}
	})
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func TestPiUsageDeduplicatesAndThrottlesMidStreamUpdates(t *testing.T) {
	m := newTestPiManager(t)
	bin := writeFakePi(t, `
import json, sys
for line in sys.stdin:
    req = json.loads(line)
    rid, t = req.get("id"), req.get("type")
    if t == "get_state":
        print(json.dumps({"id": rid, "type": "response", "command": t, "success": True, "data": {"sessionId": "s-usage"}}), flush=True)
    elif t == "prompt":
        print(json.dumps({"id": rid, "type": "response", "command": t, "success": True, "data": {}}), flush=True)
        print(json.dumps({"type": "agent_start"}), flush=True)
        print(json.dumps({"type": "message_start", "message": {"role": "assistant"}}), flush=True)
        for i in range(20):
            print(json.dumps({"type": "message_update", "usage": {"input": 100, "output": i + 1}, "assistantMessageEvent": {"type": "thinking_delta", "delta": "x"}}), flush=True)
        print(json.dumps({"type": "message_end", "message": {"role": "assistant", "stopReason": "stop", "usage": {"input": 100, "output": 25}}}), flush=True)
        print(json.dumps({"type": "agent_settled", "aborted": False}), flush=True)
`)
	var usages []map[string]any
	err := m.Run(context.Background(), Request{
		RunID: "r-usage", ThreadID: "t-usage", Cwd: t.TempDir(), Prompt: "think",
		ProviderInstanceID: "pi",
		Instance:           map[string]any{"driver": "pi", "enabled": true, "config": map[string]any{"binaryPath": bin}},
	}, func(ev Event) {
		if ev.Type == "usage" {
			usages = append(usages, ev.Data)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(usages) != 2 {
		t.Fatalf("expected 1 mid-stream + 1 final usage, got %d: %#v", len(usages), usages)
	}
	if usages[0]["outputTokens"] != 1 || usages[1]["outputTokens"] != 25 {
		t.Fatalf("unexpected usage payloads: %#v", usages)
	}
}
