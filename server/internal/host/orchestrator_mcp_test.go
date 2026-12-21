package host

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"t3lite.local/server/internal/compat"
	"t3lite.local/server/internal/mcpbridge"
	"t3lite.local/server/internal/orchestration"
)

func TestInternalOrchestratorMCPStdioEndToEnd(t *testing.T) {
	base := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	app, err := New(ctx, Config{
		BaseDir:       base,
		Cwd:           base,
		EnvironmentID: "mcp-fixture",
		BaseURL:       "http://fixture.invalid",
		RPCScopes:     compat.RPCScopes(),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()

	// Replace runner with a fast deterministic stub for delegated child threads.
	app.Engine.Runner = func(ctx context.Context, r orchestration.RunRequest, emit func(orchestration.RunEvent) error) error {
		if strings.Contains(r.Prompt, "hold open") {
			<-ctx.Done()
			return ctx.Err()
		}
		_ = emit(orchestration.RunEvent{Type: "text.delta", Data: Object{"delta": "delegated result: " + r.Prompt}})
		return nil
	}

	if _, err := app.Engine.MutateProject(ctx, Object{
		"type":          "project.create",
		"commandId":     "p1",
		"projectId":     "proj-1",
		"workspaceRoot": base,
		"title":         "MCP Test",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := app.Engine.Dispatch(ctx, Object{
		"type":            "thread.create",
		"commandId":       "t1",
		"threadId":        "parent-thread",
		"projectId":       "proj-1",
		"title":           "Parent",
		"modelSelection":  Object{"instanceId": "codex", "model": "gpt-5"},
		"runtimeMode":     "full-access",
		"interactionMode": "default",
	}); err != nil {
		t.Fatal(err)
	}

	// Verify unauthorized call is rejected.
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, app.mcpURL, bytes.NewBufferString(`{"tool":"orchestrator_capabilities","arguments":{}}`))
	req.Header.Set("Authorization", "Bearer bogus-token")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for bogus token, got %d", resp.StatusCode)
	}

	token := app.mintMCPToken(mcpRunScope{
		ThreadID:           "parent-thread",
		RunID:              "run-1",
		Cwd:                base,
		RuntimeMode:        "full-access",
		InteractionMode:    "default",
		ProviderInstanceID: "codex",
		Model:              "gpt-5",
	})
	defer app.revokeMCPToken(token)

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- mcpbridge.ServeStdioWithEndpoint(ctx, inR, outW, app.mcpURL, token)
		_ = outW.Close()
	}()
	reader := bufio.NewReader(outR)

	call := func(id int, method string, params any) map[string]any {
		t.Helper()
		payload := map[string]any{"jsonrpc": "2.0", "id": id, "method": method}
		if params != nil {
			payload["params"] = params
		}
		raw, _ := json.Marshal(payload)
		if _, err := inW.Write(append(raw, '\n')); err != nil {
			t.Fatal(err)
		}
		line, err := reader.ReadBytes('\n')
		if err != nil {
			t.Fatal(err)
		}
		var out map[string]any
		if err := json.Unmarshal(line, &out); err != nil {
			t.Fatal(err)
		}
		if out["error"] != nil {
			t.Fatalf("RPC %s error: %#v", method, out["error"])
		}
		return orchestration.Obj(out["result"])
	}

	initRes := call(1, "initialize", map[string]any{"protocolVersion": "2024-11-05"})
	if orchestration.Obj(initRes["serverInfo"])["name"] != "t3-code" {
		t.Fatalf("unexpected serverInfo: %#v", initRes)
	}
	listRes := call(2, "tools/list", nil)
	if len(orchestration.Arr(listRes["tools"])) != 4 {
		t.Fatalf("expected 4 tools, got %#v", listRes)
	}

	decodeText := func(res map[string]any) Object {
		t.Helper()
		if res["isError"] == true {
			t.Fatalf("tool returned error: %#v", res)
		}
		content := orchestration.Arr(res["content"])
		text := orchestration.Text(orchestration.Obj(content[0])["text"])
		var parsed Object
		if err := json.Unmarshal([]byte(text), &parsed); err != nil {
			t.Fatalf("invalid tool JSON %q: %v", text, err)
		}
		return parsed
	}

	caps := decodeText(call(3, "tools/call", map[string]any{
		"name":      "orchestrator_capabilities",
		"arguments": map[string]any{},
	}))
	if orchestration.Text(orchestration.Obj(caps["caller"])["threadId"]) != "parent-thread" {
		t.Fatalf("unexpected caller caps: %#v", caps)
	}

	// Delegate in wait mode and verify result returns immediately when child completes.
	waited := decodeText(call(4, "tools/call", map[string]any{
		"name": "delegate_task",
		"arguments": map[string]any{
			"task":      "say hi",
			"title":     "Quick check",
			"mode":      "wait",
			"timeoutMs": 5000,
		},
	}))
	if waited["status"] != "completed" || waited["summary"] != "delegated result: say hi" {
		t.Fatalf("unexpected wait result: %#v", waited)
	}

	// Delegate in async mode and cancel it via task_cancel.
	asyncRes := decodeText(call(5, "tools/call", map[string]any{
		"name": "delegate_task",
		"arguments": map[string]any{
			"task":  "hold open forever",
			"title": "Background worker",
			"mode":  "async",
		},
	}))
	taskID := orchestration.Text(asyncRes["taskId"])
	if taskID == "" || asyncRes["next"] == nil {
		t.Fatalf("unexpected async result: %#v", asyncRes)
	}

	statusRes := decodeText(call(6, "tools/call", map[string]any{
		"name":      "task_status",
		"arguments": map[string]any{"taskId": taskID},
	}))
	if statusRes["taskId"] != taskID {
		t.Fatalf("unexpected task_status: %#v", statusRes)
	}

	cancelRes := decodeText(call(7, "tools/call", map[string]any{
		"name":      "task_cancel",
		"arguments": map[string]any{"taskId": taskID, "reason": "done"},
	}))
	if cancelRes["status"] != "cancel_requested" && cancelRes["status"] != "cancelled" {
		t.Fatalf("unexpected cancel result: %#v", cancelRes)
	}

	_ = inW.Close()
	if err := <-done; err != nil {
		t.Fatalf("stdio bridge exited with error: %v", err)
	}
}
