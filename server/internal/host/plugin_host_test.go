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
