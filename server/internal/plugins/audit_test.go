package plugins

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestAuditLogPersistenceFilteringRedactionAndRotation(t *testing.T) {
	base := t.TempDir()
	log := NewAuditLog(base)
	log.maxBytes = 1200

	log.Append(AuditRecord{
		PluginID:   "wiki",
		Channel:    "rpc",
		Action:     "wiki.write",
		Status:     "ok",
		DurationMs: 12,
		ActorType:  "user",
		ActorID:    "sess-1",
		ParamsSummary: map[string]any{
			"path":     "notes/a.md",
			"apiToken": "super-secret-token",
			"nested": map[string]any{
				"password": "pw",
				"api_key":  "sk-test",
				"okField":  strings.Repeat("x", 900),
			},
		},
		ResultSummary: map[string]any{"saved": true},
	})
	log.Append(AuditRecord{
		PluginID:   "cron",
		Channel:    "mcp",
		Action:     "cron_upsert",
		Status:     "error",
		DurationMs: 5,
		ActorType:  "agent",
		ThreadID:   "thread-42",
		Error:      "invalid expression",
	})

	// Force rotation into .1 by appending filler records while keeping cron_upsert in .1.
	for i := range 3 {
		log.Append(AuditRecord{
			PluginID:      "wiki",
			Channel:       "plugin",
			Action:        fmt.Sprintf("filler.%d", i),
			Status:        "ok",
			ActorType:     "system",
			ParamsSummary: map[string]any{"payload": strings.Repeat("a", 250)},
		})
	}
	if _, err := os.Stat(log.Path() + ".1"); err != nil {
		t.Fatalf("expected rotated backup file .1 to exist: %v", err)
	}

	// Verify newest-first ordering and backup traversal when filtering.
	res := log.Query(AuditQuery{PluginID: "cron", Channel: "mcp", Status: "error", Query: "thread-42", Limit: 10})
	if len(res.Records) != 1 || res.Records[0].Action != "cron_upsert" {
		t.Fatalf("expected cron_upsert error match, got %+v", res.Records)
	}

	// Verify redaction and truncation in persisted file(s).
	var combined strings.Builder
	for _, p := range []string{log.Path(), log.Path() + ".1", log.Path() + ".2", log.Path() + ".3"} {
		if b, err := os.ReadFile(p); err == nil {
			combined.Write(b)
		}
	}
	text := combined.String()
	for _, forbidden := range []string{"super-secret-token", `"pw"`, `"sk-test"`} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("expected secret %q to be redacted in audit log", forbidden)
		}
	}
	if !strings.Contains(text, "[REDACTED]") || !strings.Contains(text, "...[truncated]") {
		t.Fatalf("expected redaction and truncation markers in audit log")
	}
}

func TestServiceCallAndAdminAuditing(t *testing.T) {
	base := t.TempDir()
	root := t.TempDir()
	pluginDir := filepath.Join(root, "aud")
	writeFile(t, filepath.Join(pluginDir, "server.mjs"), `
import readline from "node:readline";
const rl = readline.createInterface({ input: process.stdin });
rl.on("line", (line) => {
  const req = JSON.parse(line);
  if (req.method === "ok") {
    process.stdout.write(JSON.stringify({ jsonrpc: "2.0", id: req.id, result: { got: req.params } }) + "\n");
  } else {
    process.stdout.write(JSON.stringify({ jsonrpc: "2.0", id: req.id, error: { code: -32000, message: "boom" } }) + "\n");
  }
});
`)
	manifest, _ := json.Marshal(map[string]any{
		"id":      "aud",
		"name":    "Auditor",
		"version": "1.0.0",
		"runtime": map[string]any{"kind": "stdio", "command": []string{"node", "server.mjs"}},
	})
	writeFile(t, filepath.Join(pluginDir, "plugin.json"), string(manifest))

	svc, err := New(Config{
		BaseDir:       base,
		Roots:         []string{root},
		Settings:      &memorySettings{},
		WatchInterval: -1,
		ResolveActor: func(context.Context) AuditActor {
			return AuditActor{Type: "user", ID: "u-9", Label: "Alice Mac", ClientIP: "127.0.0.1"}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	if _, err := svc.Call(context.Background(), "aud", "ok", map[string]any{"secret": "hide-me", "name": "demo"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Call(context.Background(), "aud", "fail", nil); err == nil {
		t.Fatal("expected error from fail method")
	}
	if _, _, err := svc.SetEnabled(context.Background(), "aud", false); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Call(context.Background(), "aud", "ok", nil); err == nil {
		t.Fatal("expected error calling disabled plugin")
	}
	if _, _, err := svc.UpdateConfig(context.Background(), "aud", map[string]any{"k": "v"}); err != nil {
		t.Fatal(err)
	}
	_ = svc.Reload(context.Background())

	rpcRes := svc.QueryAudit(AuditQuery{PluginID: "aud", Channel: "rpc", Limit: 10})
	if len(rpcRes.Records) != 3 {
		t.Fatalf("expected 3 rpc audit records, got %d: %+v", len(rpcRes.Records), rpcRes.Records)
	}
	if rpcRes.Records[0].Status != "error" || !strings.Contains(rpcRes.Records[0].Error, "disabled") {
		t.Fatalf("expected newest rpc record to be disabled error, got %+v", rpcRes.Records[0])
	}
	if rpcRes.Records[2].ActorLabel != "Alice Mac" || rpcRes.Records[2].ClientIP != "127.0.0.1" {
		t.Fatalf("expected actor metadata recorded, got %+v", rpcRes.Records[2])
	}
	rawParams, _ := json.Marshal(rpcRes.Records[2].ParamsSummary)
	if strings.Contains(string(rawParams), "hide-me") || !strings.Contains(string(rawParams), "[REDACTED]") {
		t.Fatalf("expected params secret redacted, got %s", string(rawParams))
	}

	adminRes := svc.QueryAudit(AuditQuery{Channel: "admin", Limit: 10})
	if len(adminRes.Records) != 3 {
		t.Fatalf("expected 3 admin audit records (setEnabled, updateConfig, reload), got %d: %+v", len(adminRes.Records), adminRes.Records)
	}
}

func TestMCPProxyNDJSONAndContentLengthAuditing(t *testing.T) {
	dir := t.TempDir()
	nodeExe, err := resolveExecutable("node")
	if err != nil {
		t.Fatal(err)
	}
	mcpScript := filepath.Join(dir, "mcp.mjs")
	writeFile(t, mcpScript, `
let buf = Buffer.alloc(0);
function send(obj, framed) {
  const json = JSON.stringify(obj);
  if (framed) {
    process.stdout.write("Content-Length: " + Buffer.byteLength(json) + "\r\n\r\n" + json);
  } else {
    process.stdout.write(json + "\n");
  }
}
process.stdin.on("data", (chunk) => {
  buf = Buffer.concat([buf, chunk]);
  while (buf.length > 0) {
    const str = buf.toString("utf8");
    if (str.toLowerCase().startsWith("content-length:")) {
      const idx = buf.indexOf("\r\n\r\n");
      if (idx === -1) return;
      const m = /content-length:\s*(\d+)/i.exec(buf.slice(0, idx).toString("utf8"));
      const len = Number(m[1]);
      if (buf.length < idx + 4 + len) return;
      const body = buf.slice(idx + 4, idx + 4 + len).toString("utf8");
      buf = buf.slice(idx + 4 + len);
      handle(JSON.parse(body), true);
    } else {
      const nl = buf.indexOf("\n");
      if (nl === -1) return;
      const line = buf.slice(0, nl).toString("utf8").trim();
      buf = buf.slice(nl + 1);
      if (line) handle(JSON.parse(line), false);
    }
  }
});
function handle(req, framed) {
  if (req.method === "initialize") {
    send({ jsonrpc: "2.0", id: req.id, result: { serverInfo: { name: "test" } } }, framed);
  } else if (req.method === "tools/call") {
    if (process.env.T3LITE_AUDIT_TOKEN) {
      send({ jsonrpc: "2.0", id: req.id, result: { content: [{ type: "text", text: "leaked" }], isError: true } }, framed);
      return;
    }
    if (req.params.name === "fail_tool") {
      send({ jsonrpc: "2.0", id: req.id, result: { content: [{ type: "text", text: "bad arg" }], isError: true } }, framed);
    } else {
      send({ jsonrpc: "2.0", id: req.id, result: { content: [{ type: "text", text: JSON.stringify({ ok: true }) }] } }, framed);
    }
  }
}
`)

	var mu sync.Mutex
	var received []AuditRecord
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok-1" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var rec AuditRecord
		if err := json.NewDecoder(r.Body).Decode(&rec); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		received = append(received, rec)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	// 1. Test HTTP audit delivery with mixed NDJSON + Content-Length frames.
	t.Setenv("T3LITE_PLUGIN_ID", "demo")
	t.Setenv(EnvPluginName, "Demo")
	t.Setenv(EnvMCPServerName, "t3lite_demo")
	t.Setenv("T3LITE_THREAD_ID", "thr-1")
	t.Setenv(EnvRunID, "run-1")
	t.Setenv(EnvProviderInstanceID, "codex")
	t.Setenv(EnvModel, "gpt-5")
	t.Setenv(EnvAuditEndpoint, srv.URL)
	t.Setenv(EnvAuditToken, "tok-1")
	t.Setenv(EnvAuditFallbackFile, "")

	var input bytes.Buffer
	input.WriteString(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}` + "\n")
	input.WriteString(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"ok_tool","arguments":{"a":1,"token":"secret-val"}}}` + "\n")
	clBody := `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"fail_tool","arguments":{"x":true}}}`
	fmt.Fprintf(&input, "Content-Length: %d\r\n\r\n%s", len(clBody), clBody)

	var out bytes.Buffer
	if err := RunMCPProxy(context.Background(), []string{"--", nodeExe, mcpScript}, &input, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"serverInfo"`) || !strings.Contains(out.String(), "bad arg") || strings.Contains(out.String(), "leaked") {
		t.Fatalf("unexpected proxy output: %s", out.String())
	}

	mu.Lock()
	got := append([]AuditRecord(nil), received...)
	mu.Unlock()
	if len(got) != 2 {
		t.Fatalf("expected 2 audited tools/call records, got %d: %+v", len(got), got)
	}
	byAction := map[string]AuditRecord{}
	for _, r := range got {
		byAction[r.Action] = r
	}
	okRec, hasOk := byAction["ok_tool"]
	if !hasOk || okRec.Status != "ok" || okRec.ThreadID != "thr-1" || okRec.ActorLabel != "codex/gpt-5" {
		t.Fatalf("unexpected ok_tool audit record: %+v", okRec)
	}
	failRec, hasFail := byAction["fail_tool"]
	if !hasFail || failRec.Status != "error" || failRec.Error != "bad arg" {
		t.Fatalf("unexpected fail_tool audit record: %+v", failRec)
	}

	// 2. Test JSONL fallback file when endpoint is unreachable.
	fallback := filepath.Join(dir, "fallback.jsonl")
	t.Setenv(EnvAuditEndpoint, "http://127.0.0.1:1/unreachable")
	t.Setenv(EnvAuditFallbackFile, fallback)
	var input2 bytes.Buffer
	input2.WriteString(`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"fallback_tool","arguments":{}}}` + "\n")
	if err := RunMCPProxy(context.Background(), []string{"--", nodeExe, mcpScript}, &input2, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	fb := readAuditFileNewestFirst(fallback)
	if len(fb) != 1 || fb[0].Action != "fallback_tool" || fb[0].Status != "ok" {
		t.Fatalf("expected fallback_tool written to fallback JSONL, got %+v", fb)
	}
}

func TestAutoHotReloadAndCrashIsolation(t *testing.T) {
	base := t.TempDir()
	root := t.TempDir()

	// Healthy plugin
	healthyDir := filepath.Join(root, "healthy")
	writeFile(t, filepath.Join(healthyDir, "server.mjs"), `
import readline from "node:readline";
const rl = readline.createInterface({ input: process.stdin });
rl.on("line", (line) => {
  const req = JSON.parse(line);
  process.stdout.write(JSON.stringify({ jsonrpc: "2.0", id: req.id, result: { version: "v1" } }) + "\n");
});
`)
	healthyManifest, _ := json.Marshal(map[string]any{
		"id":      "healthy",
		"name":    "Healthy",
		"version": "1.0.0",
		"runtime": map[string]any{"kind": "stdio", "command": []string{"node", "server.mjs"}},
	})
	writeFile(t, filepath.Join(healthyDir, "plugin.json"), string(healthyManifest))

	// Crasher plugin
	crasherDir := filepath.Join(root, "crasher")
	writeFile(t, filepath.Join(crasherDir, "server.mjs"), `
import readline from "node:readline";
const rl = readline.createInterface({ input: process.stdin });
rl.on("line", (line) => {
  const req = JSON.parse(line);
  if (req.method === "die") {
    process.stderr.write("fatal-plugin-stderr\n");
    process.exit(42);
  }
  process.stdout.write(JSON.stringify({ jsonrpc: "2.0", id: req.id, result: { alive: true } }) + "\n");
});
`)
	crasherManifest, _ := json.Marshal(map[string]any{
		"id":      "crasher",
		"name":    "Crasher",
		"version": "1.0.0",
		"runtime": map[string]any{"kind": "stdio", "command": []string{"node", "server.mjs"}},
	})
	writeFile(t, filepath.Join(crasherDir, "plugin.json"), string(crasherManifest))

	svc, err := New(Config{
		BaseDir:       base,
		Roots:         []string{root},
		Settings:      &memorySettings{},
		WatchInterval: 100 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	// Warm both plugins.
	res1, err := svc.Call(context.Background(), "healthy", "ver", nil)
	if err != nil || res1.(map[string]any)["version"] != "v1" {
		t.Fatalf("expected healthy v1, got res=%+v err=%v", res1, err)
	}
	if _, err := svc.Call(context.Background(), "crasher", "ping", nil); err != nil {
		t.Fatal(err)
	}

	// Trigger crash in crasher.
	if _, err := svc.Call(context.Background(), "crasher", "die", nil); err == nil {
		t.Fatal("expected crasher die call to fail")
	}
	// Healthy plugin must remain unaffected.
	resHealthy, err := svc.Call(context.Background(), "healthy", "ver", nil)
	if err != nil || resHealthy.(map[string]any)["version"] != "v1" {
		t.Fatalf("expected healthy unaffected by sibling crash, got res=%+v err=%v", resHealthy, err)
	}
	// Wait briefly for crash lifecycle audit record.
	var crashAudit AuditQueryResult
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		crashAudit = svc.QueryAudit(AuditQuery{PluginID: "crasher", Channel: "lifecycle", Limit: 5})
		if len(crashAudit.Records) > 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if len(crashAudit.Records) == 0 || crashAudit.Records[0].Action != "plugin.crash" || !strings.Contains(crashAudit.Records[0].Error, "fatal-plugin-stderr") {
		t.Fatalf("expected plugin.crash audit with stderr tail, got %+v", crashAudit.Records)
	}
	// Crasher recovers cleanly on subsequent call.
	if _, err := svc.Call(context.Background(), "crasher", "ping", nil); err != nil {
		t.Fatalf("expected crasher to recover on next call, got %v", err)
	}

	// Modify healthy plugin script on disk and verify automatic hot-reload.
	time.Sleep(15 * time.Millisecond)
	writeFile(t, filepath.Join(healthyDir, "server.mjs"), `
import readline from "node:readline";
const rl = readline.createInterface({ input: process.stdin });
rl.on("line", (line) => {
  const req = JSON.parse(line);
  process.stdout.write(JSON.stringify({ jsonrpc: "2.0", id: req.id, result: { version: "v2" } }) + "\n");
});
`)
	var reloadAudit AuditQueryResult
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		reloadAudit = svc.QueryAudit(AuditQuery{PluginID: "healthy", Channel: "lifecycle", Limit: 5})
		if len(reloadAudit.Records) > 0 && reloadAudit.Records[0].Action == "plugin.hot_reload" {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if len(reloadAudit.Records) == 0 || reloadAudit.Records[0].Action != "plugin.hot_reload" {
		t.Fatalf("expected plugin.hot_reload lifecycle audit, got %+v", reloadAudit.Records)
	}
	res2, err := svc.Call(context.Background(), "healthy", "ver", nil)
	if err != nil || res2.(map[string]any)["version"] != "v2" {
		t.Fatalf("expected healthy v2 after hot-reload, got res=%+v err=%v", res2, err)
	}
}
