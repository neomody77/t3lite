package host

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"t3lite.local/server/internal/compat"
	"t3lite.local/server/internal/orchestration"
	"t3lite.local/server/internal/plugins"
)

func TestPluginHostCallbackAuthAndMethods(t *testing.T) {
	base := t.TempDir()
	bin := filepath.Join(base, "offline-fixture")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(base, "userdata"), 0o700); err != nil {
		t.Fatal(err)
	}
	settingsJSON, _ := json.Marshal(Object{
		"providerInstances": Object{
			"fixture": Object{"driver": "codex", "enabled": true, "config": Object{"binaryPath": bin}},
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
		EnvironmentID: "plugin-host-test",
		BaseURL:       "http://fixture.invalid",
		RPCScopes:     compat.RPCScopes(),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()

	if _, err := app.Engine.MutateProject(ctx, Object{
		"type":          "project.create",
		"commandId":     "proj-1",
		"projectId":     "proj-1",
		"workspaceRoot": base,
		"title":         "Demo Project",
	}); err != nil {
		t.Fatal(err)
	}

	post := func(token, method string, params Object) (int, Object) {
		t.Helper()
		raw, _ := json.Marshal(Object{"method": method, "params": params})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, app.pluginHostURL, bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out Object
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}

	if code, _ := post("", "host.listProjects", Object{}); code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", code)
	}
	if code, _ := post("wrong-token", "host.listProjects", Object{}); code != http.StatusUnauthorized {
		t.Fatalf("expected 401 with wrong token, got %d", code)
	}

	code, projRes := post(app.pluginHostToken, "host.listProjects", Object{})
	if code != http.StatusOK || len(orchestration.Arr(projRes["projects"])) != 1 {
		t.Fatalf("unexpected listProjects result: code=%d body=%#v", code, projRes)
	}

	code, provRes := post(app.pluginHostToken, "host.listProviders", Object{})
	if code != http.StatusOK || len(orchestration.Arr(provRes["providers"])) < 1 {
		t.Fatalf("unexpected listProviders result: code=%d body=%#v", code, provRes)
	}

	code, launched := post(app.pluginHostToken, "host.launchAgent", Object{
		"projectId":          "proj-1",
		"title":              "[Cron] Daily Check",
		"prompt":             "check status",
		"providerInstanceId": "fixture",
		"model":              "offline",
		"runKey":             "run-1",
	})
	if code != http.StatusOK || orchestration.Text(launched["threadId"]) == "" || launched["reused"] != false {
		t.Fatalf("unexpected launchAgent result: code=%d body=%#v", code, launched)
	}
	threadID := orchestration.Text(launched["threadId"])

	code, reused := post(app.pluginHostToken, "host.launchAgent", Object{
		"projectId":          "proj-1",
		"prompt":             "follow up",
		"providerInstanceId": "fixture",
		"model":              "offline",
		"threadMode":         "reuse",
		"threadId":           threadID,
		"runKey":             "run-2",
	})
	if code != http.StatusOK || orchestration.Text(reused["threadId"]) != threadID || reused["reused"] != true {
		t.Fatalf("unexpected reused launchAgent result: code=%d body=%#v", code, reused)
	}

	code, statusRes := post(app.pluginHostToken, "host.getThreadStatus", Object{"threadId": threadID})
	if code != http.StatusOK || orchestration.Text(statusRes["threadId"]) != threadID {
		t.Fatalf("unexpected getThreadStatus result: code=%d body=%#v", code, statusRes)
	}

	// Verify host usage summary and provider limits endpoints.
	if err := app.System.RecordUsage(ctx, Object{
		"timestampMs": time.Date(2026, 12, 22, 2, 0, 0, 0, time.UTC).UnixMilli(),
		"provider":    "codex",
		"model":       "offline",
		"sessionId":   "sess-usage-1",
		"totals":      Object{"uncachedInputTokens": 1200, "cachedInputTokens": 300, "outputTokens": 400},
	}); err != nil {
		t.Fatal(err)
	}
	code, usageRes := post(app.pluginHostToken, "host.getUsageSummary", Object{
		"timeZone": "UTC",
		"sinceDay": "2026-12-21",
		"untilDay": "2026-12-22",
	})
	if code != http.StatusOK || len(orchestration.Arr(usageRes["buckets"])) != 1 {
		t.Fatalf("unexpected getUsageSummary result: code=%d body=%#v", code, usageRes)
	}
	code, limitsRes := post(app.pluginHostToken, "host.getProviderLimits", Object{"refresh": false})
	if code != http.StatusOK || len(orchestration.Arr(limitsRes["providers"])) < 1 {
		t.Fatalf("unexpected getProviderLimits result: code=%d body=%#v", code, limitsRes)
	}

	// Verify host calls were audited automatically.
	hostAudit := app.Plugins.QueryAudit(plugins.AuditQuery{Channel: "host", Limit: 20})
	if len(hostAudit.Records) < 7 {
		t.Fatalf("expected at least 7 host audit records, got %d: %+v", len(hostAudit.Records), hostAudit.Records)
	}

	// Verify per-plugin HMAC token authentication and anti-spoofing on /internal/plugin/v1/audit.
	cronToken := app.pluginTokenFor("cron")
	if cronToken == app.pluginHostToken {
		t.Fatal("expected distinct per-plugin HMAC token")
	}
	postAudit := func(token string, body Object) int {
		t.Helper()
		raw, _ := json.Marshal(body)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, app.pluginAuditURL, bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	if code := postAudit("cron.badhex", Object{"channel": "mcp", "action": "spoof"}); code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for forged plugin HMAC token, got %d", code)
	}
	if code := postAudit(cronToken, Object{"pluginId": "wiki", "channel": "mcp", "action": "cron_list", "status": "ok"}); code != http.StatusOK {
		t.Fatalf("expected 200 for valid plugin HMAC token, got %d", code)
	}
	spoofCheck := app.Plugins.QueryAudit(plugins.AuditQuery{Channel: "mcp", Query: "cron_list", Limit: 5})
	if len(spoofCheck.Records) != 1 || spoofCheck.Records[0].PluginID != "cron" {
		t.Fatalf("expected pluginId enforced to authenticated 'cron', got %+v", spoofCheck.Records)
	}
}

func TestPluginHostCoreV1AndCapabilities(t *testing.T) {
	base := t.TempDir()
	bin := filepath.Join(base, "offline-fixture")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(base, "userdata"), 0o700); err != nil {
		t.Fatal(err)
	}
	settingsJSON, _ := json.Marshal(Object{
		"providerInstances": Object{
			"fixture": Object{"driver": "codex", "enabled": true, "config": Object{"binaryPath": bin}},
		},
	})
	if err := os.WriteFile(filepath.Join(base, "userdata/settings.json"), settingsJSON, 0o600); err != nil {
		t.Fatal(err)
	}
	// Create two test plugins: restricted (ui.contribute only) and full (all core caps).
	writeManifest := func(id string, caps []string) {
		dir := filepath.Join(base, "plugins", id)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(Object{"id": id, "name": id, "version": "1.0.0", "capabilities": caps})
		if err := os.WriteFile(filepath.Join(dir, "plugin.json"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeManifest("viewer", []string{"ui.contribute"})
	writeManifest("worker", []string{"workspace.read", "threads.read", "threads.write", "telemetry.read", "storage.kv"})
	writeManifest("manager", []string{"workspace.read", "workspace.write"})

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	app, err := New(ctx, Config{
		BaseDir:       base,
		Cwd:           base,
		EnvironmentID: "plugin-core-v1-test",
		BaseURL:       "http://fixture.invalid",
		RPCScopes:     compat.RPCScopes(),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()

	if _, err := app.Engine.MutateProject(ctx, Object{
		"type":          "project.create",
		"commandId":     "proj-1",
		"projectId":     "proj-1",
		"workspaceRoot": base,
		"title":         "Demo Project",
	}); err != nil {
		t.Fatal(err)
	}

	post := func(token, method string, params Object) (int, Object) {
		t.Helper()
		raw, _ := json.Marshal(Object{"method": method, "params": params})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, app.pluginHostURL, bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out Object
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}

	viewerTok := app.pluginTokenFor("viewer")
	workerTok := app.pluginTokenFor("worker")
	managerTok := app.pluginTokenFor("manager")

	// Restricted plugin gets 403 and emits a denied audit record.
	if code, body := post(viewerTok, "core.threads.create", Object{"prompt": "nope"}); code != http.StatusForbidden || body["requiredCapability"] != "threads.write" {
		t.Fatalf("expected 403 threads.write denial, got %d body=%#v", code, body)
	}
	if code, _ := post(viewerTok, "core.telemetry.queryUsageRecords", Object{}); code != http.StatusForbidden {
		t.Fatalf("expected 403 telemetry.read denial, got %d", code)
	}
	if code, body := post(workerTok, "core.workspace.addProject", Object{"workspaceRoot": base}); code != http.StatusForbidden || body["requiredCapability"] != "workspace.write" {
		t.Fatalf("expected 403 workspace.write denial, got %d body=%#v", code, body)
	}
	deniedAudit := app.Plugins.QueryAudit(plugins.AuditQuery{PluginID: "viewer", Channel: "host", Status: "denied", Limit: 10})
	if len(deniedAudit.Records) != 2 {
		t.Fatalf("expected 2 denied audit records, got %d: %+v", len(deniedAudit.Records), deniedAudit.Records)
	}

	// Authorized manager creates a project idempotently via core.workspace.addProject.
	newRepoDir := filepath.Join(base, "added-repo")
	if err := os.MkdirAll(newRepoDir, 0o700); err != nil {
		t.Fatal(err)
	}
	code, added := post(managerTok, "core.workspace.addProject", Object{"workspaceRoot": newRepoDir, "title": "Added Repo"})
	if code != http.StatusOK || added["created"] != true || orchestration.Text(orchestration.Obj(added["project"])["id"]) == "" {
		t.Fatalf("unexpected addProject create: %d %#v", code, added)
	}
	addedID := orchestration.Text(orchestration.Obj(added["project"])["id"])
	code, addedAgain := post(managerTok, "core.workspace.addProject", Object{"workspaceRoot": newRepoDir})
	if code != http.StatusOK || addedAgain["created"] != false || orchestration.Text(orchestration.Obj(addedAgain["project"])["id"]) != addedID {
		t.Fatalf("unexpected addProject idempotent repeat: %d %#v", code, addedAgain)
	}

	// Authorized plugin calls all core.* namespaces cleanly.
	if code, envRes := post(workerTok, "core.workspace.getEnvironment", Object{}); code != http.StatusOK || envRes["environmentId"] != "plugin-core-v1-test" {
		t.Fatalf("unexpected getEnvironment: %d %#v", code, envRes)
	}
	if code, provRes := post(workerTok, "core.workspace.listProviders", Object{"includeLimits": true}); code != http.StatusOK || len(orchestration.Arr(provRes["providers"])) < 1 {
		t.Fatalf("unexpected listProviders: %d %#v", code, provRes)
	}
	code, created := post(workerTok, "core.threads.create", Object{
		"projectId":          "proj-1",
		"title":              "Core v1 Thread",
		"prompt":             "hello core",
		"providerInstanceId": "fixture",
		"model":              "offline",
		"runKey":             "core-run-1",
	})
	if code != http.StatusOK || orchestration.Text(created["threadId"]) == "" {
		t.Fatalf("unexpected threads.create: %d %#v", code, created)
	}
	threadID := orchestration.Text(created["threadId"])
	if code, listRes := post(workerTok, "core.threads.list", Object{"projectId": "proj-1"}); code != http.StatusOK || len(orchestration.Arr(listRes["threads"])) < 1 {
		t.Fatalf("unexpected threads.list: %d %#v", code, listRes)
	}
	if code, got := post(workerTok, "core.threads.get", Object{"threadId": threadID, "includeMessages": true}); code != http.StatusOK || got["threadId"] != threadID {
		t.Fatalf("unexpected threads.get: %d %#v", code, got)
	}
	if code, sent := post(workerTok, "core.threads.sendMessage", Object{"threadId": threadID, "prompt": "second", "runKey": "core-run-2"}); code != http.StatusOK || sent["reused"] != true {
		t.Fatalf("unexpected threads.sendMessage: %d %#v", code, sent)
	}
	if code, stopped := post(workerTok, "core.threads.stop", Object{"threadId": threadID}); code != http.StatusOK || stopped["ok"] != true {
		t.Fatalf("unexpected threads.stop: %d %#v", code, stopped)
	}

	// Telemetry raw primitives.
	if err := app.System.RecordUsage(ctx, Object{
		"timestampMs": time.Date(2026, 12, 22, 2, 0, 0, 0, time.UTC).UnixMilli(),
		"provider":    "codex",
		"model":       "offline",
		"sessionId":   "sess-core-1",
		"totals":      Object{"uncachedInputTokens": 100, "outputTokens": 50},
	}); err != nil {
		t.Fatal(err)
	}
	if code, recRes := post(workerTok, "core.telemetry.queryUsageRecords", Object{}); code != http.StatusOK || len(orchestration.Arr(recRes["records"])) != 1 {
		t.Fatalf("unexpected queryUsageRecords: %d %#v", code, recRes)
	}
	if code, catRes := post(workerTok, "core.telemetry.getPricingCatalog", Object{"refresh": false}); code != http.StatusOK || catRes["pricing"] == nil {
		t.Fatalf("unexpected getPricingCatalog: %d %#v", code, catRes)
	}

	// Plugin-scoped storage.kv CRUD.
	if code, _ := post(workerTok, "core.storage.set", Object{"key": "cursor", "value": "abc-123"}); code != http.StatusOK {
		t.Fatalf("storage.set failed: %d", code)
	}
	if code, got := post(workerTok, "core.storage.get", Object{"key": "cursor"}); code != http.StatusOK || got["value"] != "abc-123" || got["exists"] != true {
		t.Fatalf("unexpected storage.get: %d %#v", code, got)
	}
	if code, keys := post(workerTok, "core.storage.list", Object{"prefix": "cur"}); code != http.StatusOK || len(orchestration.Arr(keys["keys"])) != 1 {
		t.Fatalf("unexpected storage.list: %d %#v", code, keys)
	}
	if code, del := post(workerTok, "core.storage.delete", Object{"key": "cursor"}); code != http.StatusOK || del["deleted"] != true {
		t.Fatalf("unexpected storage.delete: %d %#v", code, del)
	}
}

func TestPluginHostCrossPluginCall(t *testing.T) {
	base := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "userdata"), 0o700); err != nil {
		t.Fatal(err)
	}
	writePlugin := func(id string, manifest Object, files map[string]string) {
		dir := filepath.Join(base, "plugins", id)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(manifest)
		if err := os.WriteFile(filepath.Join(dir, "plugin.json"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		for name, content := range files {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o700); err != nil {
				t.Fatal(err)
			}
		}
	}
	writePlugin("restricted", Object{"id": "restricted", "name": "Restricted", "version": "1.0.0", "capabilities": []string{"ui.contribute"}}, nil)
	writePlugin("caller", Object{"id": "caller", "name": "Caller", "version": "1.0.0", "capabilities": []string{"plugins.call"}}, nil)
	writePlugin("echo", Object{
		"id":           "echo",
		"name":         "Echo",
		"version":      "1.0.0",
		"capabilities": []string{},
		"runtime": Object{
			"kind":       "stdio",
			"command":    []string{"node", "server.mjs"},
			"activation": "onDemand",
		},
	}, map[string]string{
		"server.mjs": `import readline from "node:readline";
const rl = readline.createInterface({ input: process.stdin, crlfDelay: Infinity });
rl.on("line", (line) => {
  const req = JSON.parse(line);
  if (req.method === "echo.ping") {
    process.stdout.write(JSON.stringify({ jsonrpc: "2.0", id: req.id, result: { echoed: req.params } }) + "\n");
  } else {
    process.stdout.write(JSON.stringify({ jsonrpc: "2.0", id: req.id, error: { code: -32601, message: "unknown" } }) + "\n");
  }
});
`,
	})

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	app, err := New(ctx, Config{
		BaseDir:       base,
		Cwd:           base,
		EnvironmentID: "plugin-call-test",
		BaseURL:       "http://fixture.invalid",
		RPCScopes:     compat.RPCScopes(),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()

	post := func(token, method string, params Object) (int, Object) {
		t.Helper()
		raw, _ := json.Marshal(Object{"method": method, "params": params})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, app.pluginHostURL, bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out Object
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}

	restrictedTok := app.pluginTokenFor("restricted")
	callerTok := app.pluginTokenFor("caller")

	if code, body := post(restrictedTok, "core.plugins.call", Object{"pluginId": "echo", "method": "echo.ping"}); code != http.StatusForbidden || body["requiredCapability"] != "plugins.call" {
		t.Fatalf("expected 403 plugins.call denial, got %d body=%#v", code, body)
	}
	deniedAudit := app.Plugins.QueryAudit(plugins.AuditQuery{PluginID: "restricted", Channel: "host", Status: "denied", Limit: 5})
	if len(deniedAudit.Records) != 1 {
		t.Fatalf("expected 1 denied audit record for restricted, got %+v", deniedAudit.Records)
	}

	if code, listRes := post(callerTok, "core.plugins.list", Object{}); code != http.StatusOK || len(orchestration.Arr(listRes["plugins"])) < 3 {
		t.Fatalf("unexpected core.plugins.list: %d %#v", code, listRes)
	}

	if code, selfRes := post(callerTok, "core.plugins.call", Object{"pluginId": "caller", "method": "caller.loop"}); code != http.StatusBadRequest {
		t.Fatalf("expected 400 on self-call, got %d body=%#v", code, selfRes)
	}

	code, callRes := post(callerTok, "core.plugins.call", Object{
		"pluginId": "echo",
		"method":   "echo.ping",
		"params":   Object{"msg": "hi"},
	})
	if code != http.StatusOK {
		t.Fatalf("expected 200 from core.plugins.call, got %d body=%#v", code, callRes)
	}
	echoed := orchestration.Obj(callRes["echoed"])
	if orchestration.Text(echoed["msg"]) != "hi" {
		t.Fatalf("unexpected echoed payload: %#v", callRes)
	}

	rpcAudit := app.Plugins.QueryAudit(plugins.AuditQuery{PluginID: "echo", Channel: "rpc", Limit: 5})
	if len(rpcAudit.Records) != 1 || rpcAudit.Records[0].ActorType != "plugin" || rpcAudit.Records[0].ActorID != "caller" {
		t.Fatalf("expected rpc audit actor plugin/caller, got %+v", rpcAudit.Records)
	}
}
