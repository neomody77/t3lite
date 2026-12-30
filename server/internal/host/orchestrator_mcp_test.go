package host

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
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

func TestOrchestratorMCPCrossProviderSelectionDoesNotLeakParentModelOrOptions(t *testing.T) {
	base := t.TempDir()
	bin := filepath.Join(base, "offline-codex")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(base, "userdata"), 0o700); err != nil {
		t.Fatal(err)
	}
	settingsJSON, _ := json.Marshal(Object{
		"providerInstances": Object{
			"codex-local": Object{
				"driver":      "codex",
				"displayName": "Codex Local",
				"enabled":     true,
				"config":      Object{"binaryPath": bin},
			},
		},
	})
	if err := os.WriteFile(filepath.Join(base, "userdata/settings.json"), settingsJSON, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	app, err := New(ctx, Config{
		BaseDir:       base,
		Cwd:           base,
		EnvironmentID: "mcp-cross-provider",
		BaseURL:       "http://fixture.invalid",
		RPCScopes:     compat.RPCScopes(),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()

	providers, err := app.Providers.Snapshot(ctx, app.providerInstances())
	if err != nil {
		t.Fatal(err)
	}
	var expectedModel string
	for _, raw := range providers {
		p := orchestration.Obj(raw)
		if orchestration.Text(p["instanceId"]) != "codex-local" {
			continue
		}
		var modelCandidates []Object
		switch list := p["models"].(type) {
		case []Object:
			modelCandidates = list
		case []any:
			for _, m := range list {
				modelCandidates = append(modelCandidates, orchestration.Obj(m))
			}
		}
		for _, obj := range modelCandidates {
			if slug := orchestration.Text(obj["slug"]); slug != "" {
				expectedModel = slug
				break
			}
			if id := orchestration.Text(obj["id"]); id != "" {
				expectedModel = id
				break
			}
		}
	}
	if expectedModel == "" {
		t.Fatalf("expected codex-local fixture to expose models, got %#v", providers)
	}

	scope := mcpRunScope{
		ThreadID:           "parent-thread",
		RunID:              "run-1",
		Cwd:                base,
		RuntimeMode:        "full-access",
		InteractionMode:    "default",
		ProviderInstanceID: "claude",
		Model:              "claude-opus-4-6",
	}
	sel := app.resolveDelegatedModelSelection(ctx, scope, Object{
		"providerInstanceId": "Codex Local",
	})
	if orchestration.Text(sel["instanceId"]) != "codex-local" {
		t.Fatalf("expected target instance 'codex-local' for displayName 'Codex Local', got %#v", sel)
	}
	if orchestration.Text(sel["model"]) != expectedModel {
		t.Fatalf("expected target model %q without leaking parent model, got %#v", expectedModel, sel)
	}
	if opts, exists := sel["options"]; !exists || opts != nil {
		t.Fatalf("expected options explicitly cleared on cross-provider delegation, got %#v", sel)
	}
}

func TestOrchestratorMCPCrossAgentAliasesAndModelPreferences(t *testing.T) {
	base := t.TempDir()
	claudeBin := filepath.Join(base, "offline-claude")
	codexBin := filepath.Join(base, "offline-codex")
	for _, bin := range []string{claudeBin, codexBin} {
		if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(base, "userdata"), 0o700); err != nil {
		t.Fatal(err)
	}
	settingsJSON, _ := json.Marshal(Object{
		"providerInstances": Object{
			"deepseek-api": Object{
				"driver":      "claudeAgent",
				"displayName": "DeepSeek API (Claude)",
				"enabled":     true,
				"config": Object{
					"binaryPath":   claudeBin,
					"customModels": []any{"deepseek-flash[1m]"},
				},
			},
			"claudeAgent": Object{
				"driver":      "claudeAgent",
				"displayName": "Claude Code",
				"enabled":     true,
				"config": Object{
					"binaryPath":   claudeBin,
					"customModels": []any{"custom/claude-preferred", "codex/gpt-6.3-astra", "claude/claude-sonnet-5-5"},
				},
			},
			"codex": Object{
				"driver":      "codex",
				"displayName": "Codex",
				"enabled":     true,
				"config":      Object{"binaryPath": codexBin},
			},
		},
		"providerModelPreferences": Object{
			"claudeAgent": Object{
				"hiddenModels": []any{
					"claude-opus-4-6",
					"claude-opus-4-5",
					"claude-sonnet-4-6",
					"claude-sonnet-4-5",
					"claude-sonnet-5-5",
					"claude-haiku-4-5",
				},
				"modelOrder": []any{"custom/claude-preferred"},
			},
		},
	})
	if err := os.WriteFile(filepath.Join(base, "userdata/settings.json"), settingsJSON, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	app, err := New(ctx, Config{
		BaseDir:       base,
		Cwd:           base,
		EnvironmentID: "mcp-cross-agent-aliases",
		BaseURL:       "http://fixture.invalid",
		RPCScopes:     compat.RPCScopes(),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()

	// Verify capabilities surfaces preferred defaultModel and excludes hiddenModels.
	caps, err := app.mcpCapabilities(ctx, mcpRunScope{
		ThreadID:           "parent-codex",
		RunID:              "run-1",
		ProviderInstanceID: "codex",
		Model:              "gpt-5.4",
	})
	if err != nil {
		t.Fatal(err)
	}
	var claudeCap, codexCap Object
	for _, raw := range orchestration.Arr(caps["providers"]) {
		p := orchestration.Obj(raw)
		switch orchestration.Text(p["instanceId"]) {
		case "claudeAgent":
			claudeCap = p
		case "codex":
			codexCap = p
		}
	}
	if claudeCap == nil || codexCap == nil {
		t.Fatalf("expected both claudeAgent and codex in capabilities, got %#v", caps["providers"])
	}
	if got := orchestration.Text(claudeCap["defaultModel"]); got != "custom/claude-preferred" {
		t.Fatalf("expected claudeAgent defaultModel 'custom/claude-preferred', got %q (cap=%#v)", got, claudeCap)
	}
	for _, raw := range orchestration.Arr(claudeCap["models"]) {
		if slug := modelEntrySlug(orchestration.Obj(raw)); slug == "claude-opus-4-6" {
			t.Fatalf("expected hidden model claude-opus-4-6 filtered from capabilities, got %#v", claudeCap["models"])
		}
	}

	// Codex calling --provider claude resolves claudeAgent (never deepseek-api) + preferred visible model, clearing options.
	codexToClaude := app.resolveDelegatedModelSelection(ctx, mcpRunScope{
		ThreadID:           "parent-codex",
		RunID:              "run-1",
		Cwd:                base,
		ProviderInstanceID: "codex",
		Model:              "gpt-5.4",
	}, Object{"providerInstanceId": "claude"})
	if orchestration.Text(codexToClaude["instanceId"]) != "claudeAgent" {
		t.Fatalf("expected alias 'claude' to resolve 'claudeAgent', got %#v", codexToClaude)
	}
	if orchestration.Text(codexToClaude["model"]) != "custom/claude-preferred" {
		t.Fatalf("expected 'custom/claude-preferred', got %#v", codexToClaude)
	}
	if opts, exists := codexToClaude["options"]; !exists || opts != nil {
		t.Fatalf("expected options cleared on codex -> claude delegation, got %#v", codexToClaude)
	}

	// Token-bag, suffix, and hidden-bare-model upgrades resolve deterministically against visible models.
	for _, tc := range []struct {
		rawModel string
		want     string
	}{
		{"gpt-astra-6.3", "codex/gpt-6.3-astra"},
		{"gpt-6.3-astra", "codex/gpt-6.3-astra"},
		{"claude-sonnet-5-5", "claude/claude-sonnet-5-5"},
	} {
		got := app.resolveDelegatedModelSelection(ctx, mcpRunScope{
			ThreadID:           "parent-codex",
			RunID:              "run-1",
			Cwd:                base,
			ProviderInstanceID: "codex",
			Model:              "gpt-5.4",
		}, Object{"providerInstanceId": "claude", "model": tc.rawModel})
		if orchestration.Text(got["instanceId"]) != "claudeAgent" || orchestration.Text(got["model"]) != tc.want {
			t.Fatalf("rawModel=%q: expected claudeAgent/%q, got %#v", tc.rawModel, tc.want, got)
		}
	}

	// Claude calling --provider codex resolves codex + its default visible model, clearing options.
	expectedCodexModel := orchestration.Text(codexCap["defaultModel"])
	if expectedCodexModel == "" {
		t.Fatalf("expected codex defaultModel, got %#v", codexCap)
	}
	claudeToCodex := app.resolveDelegatedModelSelection(ctx, mcpRunScope{
		ThreadID:           "parent-claude",
		RunID:              "run-2",
		Cwd:                base,
		ProviderInstanceID: "claudeAgent",
		Model:              "custom/claude-preferred",
	}, Object{"providerInstanceId": "codex"})
	if orchestration.Text(claudeToCodex["instanceId"]) != "codex" {
		t.Fatalf("expected 'codex', got %#v", claudeToCodex)
	}
	if orchestration.Text(claudeToCodex["model"]) != expectedCodexModel {
		t.Fatalf("expected codex model %q, got %#v", expectedCodexModel, claudeToCodex)
	}
	if opts, exists := claudeToCodex["options"]; !exists || opts != nil {
		t.Fatalf("expected options cleared on claude -> codex delegation, got %#v", claudeToCodex)
	}
}
