package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCursorSnapshotAndCLIMode(t *testing.T) {
	authorized := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !authorized || r.Header.Get("Authorization") != "Bearer test-cursor-key" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/me":
			_, _ = w.Write([]byte(`{"email":"cursor@example.com","name":"Cursor User"}`))
		case "/v1/models":
			_, _ = w.Write([]byte(`{"models":[{"id":"composer-2","displayName":"Composer 2","variants":["fast","thinking"]}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	bin := writeFakeExecutable(t, dir, "fake-cursor", `#!/usr/bin/env python3
import json, sys
if sys.argv[1:] == ["--version"]:
    print("agent 1.5.0")
    sys.exit(0)
def send(obj):
    sys.stdout.write(json.dumps(obj) + "\n")
    sys.stdout.flush()
send({"type": "system", "subtype": "init", "session_id": "cur-s1"})
send({"type": "thinking", "text": "hmm"})
send({"type": "assistant", "message": {"content": [{"type": "text", "text": "hello "}]}})
send({"type": "assistant", "message": {"content": [{"type": "text", "text": "hello world"}]}})
send({"type": "tool_call", "subtype": "started", "call_id": "c1", "tool_call": {"shellToolCall": {"args": {"command": "ls"}}}})
send({"type": "tool_call", "subtype": "completed", "call_id": "c1", "tool_call": {"shellToolCall": {"result": "ok"}}})
send({"type": "result", "usage": {"inputTokens": 12}})
`)
	m, err := New(Config{BaseDir: dir, ProbeTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	inst := map[string]any{
		"driver":      "cursor",
		"enabled":     true,
		"environment": map[string]any{"CURSOR_API_KEY": "test-cursor-key", "CURSOR_BACKEND_URL": srv.URL},
		"config":      map[string]any{"binaryPath": bin},
	}
	snaps, err := m.Snapshot(context.Background(), map[string]any{"cur": inst})
	if err != nil {
		t.Fatal(err)
	}
	if snaps[0]["version"] != "1.5.0" || obj(snaps[0]["auth"])["status"] != "authenticated" {
		t.Fatalf("unexpected cursor snapshot: %#v", snaps)
	}
	models := snaps[0]["models"].([]map[string]any)
	if len(models) != 1 || models[0]["slug"] != "composer-2" {
		t.Fatalf("expected catalog model composer-2, got %#v", models)
	}

	authorized = false
	snaps, err = m.Snapshot(context.Background(), map[string]any{"cur": inst})
	if err != nil {
		t.Fatal(err)
	}
	if obj(snaps[0]["auth"])["status"] != "unauthenticated" || snaps[0]["status"] != "warning" {
		t.Fatalf("expected unauthenticated warning on 401: %#v", snaps)
	}

	var gotEvents []Event
	if err := m.Run(context.Background(), Request{
		RunID:              "r-cur",
		ThreadID:           "t-cur",
		ProviderInstanceID: "cur",
		Cwd:                dir,
		Prompt:             "hi",
		Model:              "composer-2",
		RuntimeMode:        "full-access",
		Instance:           inst,
	}, func(ev Event) { gotEvents = append(gotEvents, ev) }); err != nil {
		t.Fatalf("cursor CLI run failed: %v", err)
	}
	var text strings.Builder
	var sawTool, sawDone bool
	for _, ev := range gotEvents {
		switch ev.Type {
		case "text.delta":
			text.WriteString(str(ev.Data["delta"]))
		case "tool.completed":
			sawTool = true
		case "turn.completed":
			sawDone = true
		}
	}
	if text.String() != "hello world" || !sawTool || !sawDone {
		t.Fatalf("unexpected cursor events: text=%q sawTool=%v sawDone=%v", text.String(), sawTool, sawDone)
	}
}

func TestCursorSDKBridgeSyntaxAndProtocol(t *testing.T) {
	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	dir := t.TempDir()
	bridgeFile := filepath.Join(dir, "cursor_sdk_bridge.mjs")
	if err := os.WriteFile(bridgeFile, []byte(cursorSDKBridgeSource), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(nodePath, "--check", bridgeFile).CombinedOutput(); err != nil {
		t.Fatalf("cursor_sdk_bridge.mjs syntax check failed: %v\n%s", err, string(out))
	}

	// Create a fake @cursor/sdk ESM package to exercise runCursorSDKBridge end-to-end.
	fakeSDKDir := filepath.Join(dir, "fake-cursor-sdk")
	if err := os.MkdirAll(filepath.Join(fakeSDKDir, "dist", "esm"), 0o700); err != nil {
		t.Fatal(err)
	}
	fakeSDK := `
export const Agent = {
  async create(options) {
    return {
      agentId: "sdk-agent-1",
      async send(prompt, sendOptions) {
        await sendOptions.onDelta({ update: { type: "thinking-delta", text: "ponder" } });
        await sendOptions.onDelta({ update: { type: "text-delta", text: "bridge-ok" } });
        await sendOptions.onDelta({ update: { type: "tool-call-started", callId: "t1", toolCall: { shellToolCall: { args: { command: "pwd" } } } } });
        await sendOptions.onDelta({ update: { type: "tool-call-completed", callId: "t1", toolCall: { shellToolCall: { result: "/tmp" } } } });
        let resolveWait;
        const waitPromise = new Promise((r) => { resolveWait = r; });
        return {
          id: "sdk-run-1",
          async steer(text) {
            await sendOptions.onDelta({ update: { type: "text-delta", text: ":" + text } });
            setTimeout(() => resolveWait({ status: "completed" }), 20);
            return "steered";
          },
          async cancel() { resolveWait({ status: "cancelled" }); },
          wait() { return waitPromise; },
        };
      },
    };
  },
  async resume(id, options) { return this.create(options); },
};
`
	if err := os.WriteFile(filepath.Join(fakeSDKDir, "dist", "esm", "index.js"), []byte(fakeSDK), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fakeSDKDir, "package.json"), []byte(`{"type":"module","main":"dist/esm/index.js"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	m, err := New(Config{BaseDir: dir, ProbeTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	inst := map[string]any{
		"driver":      "cursor",
		"enabled":     true,
		"environment": map[string]any{"T3_CURSOR_SDK_PATH": fakeSDKDir},
		"config":      map[string]any{},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	events := make(chan Event, 32)
	errCh := make(chan error, 1)
	go func() {
		errCh <- m.Run(ctx, Request{
			RunID:              "r-cur-sdk",
			ThreadID:           "t-cur-sdk",
			ProviderInstanceID: "cur-sdk",
			Cwd:                dir,
			Prompt:             "hello",
			Instance:           inst,
		}, func(ev Event) { events <- ev })
	}()

	var text strings.Builder
	var sawTool, sawTurnStarted bool
	for !(sawTool && sawTurnStarted) {
		select {
		case ev := <-events:
			if ev.Type == "text.delta" {
				text.WriteString(str(ev.Data["delta"]))
			}
			if ev.Type == "tool.completed" {
				sawTool = true
			}
			if ev.Type == "turn.started" {
				sawTurnStarted = true
			}
		case err := <-errCh:
			t.Fatalf("cursor SDK run exited early: %v", err)
		case <-ctx.Done():
			t.Fatal("timed out waiting for cursor SDK bridge")
		}
	}
	if err := m.Steer(ctx, "r-cur-sdk", Request{Prompt: "go"}); err != nil {
		t.Fatalf("cursor SDK steer failed: %v", err)
	}
	if err := <-errCh; err != nil {
		t.Fatalf("cursor SDK run failed: %v", err)
	}
	for {
		select {
		case ev := <-events:
			if ev.Type == "text.delta" {
				text.WriteString(str(ev.Data["delta"]))
			}
		default:
			if text.String() != "bridge-ok:go" {
				t.Fatalf("unexpected cursor SDK text: %q", text.String())
			}
			return
		}
	}
}
