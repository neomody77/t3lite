package plugins

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type memorySettings struct {
	data map[string]any
}

func (m *memorySettings) Get() map[string]any {
	if m.data == nil {
		return map[string]any{}
	}
	return m.data
}

func (m *memorySettings) Update(patch map[string]any, _ map[string]any) (map[string]any, error) {
	if m.data == nil {
		m.data = map[string]any{}
	}
	for k, v := range patch {
		if existing, ok := m.data[k].(map[string]any); ok {
			if next, ok := v.(map[string]any); ok {
				merged := map[string]any{}
				for ek, ev := range existing {
					merged[ek] = ev
				}
				for nk, nv := range next {
					merged[nk] = nv
				}
				m.data[k] = merged
				continue
			}
		}
		m.data[k] = v
	}
	return m.data, nil
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestDiscoverReadPageAndTraversalProtection(t *testing.T) {
	base := t.TempDir()
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "secret.html")
	writeFile(t, outside, "<h1>secret</h1>")

	pluginDir := filepath.Join(root, "demo")
	writeFile(t, filepath.Join(pluginDir, "ui/index.html"), `<!doctype html><html><head><link rel="stylesheet" href="./styles.css"></head><body><h1>Hello</h1><script src="./app.js"></script><script src="../../secret.js"></script></body></html>`)
	writeFile(t, filepath.Join(pluginDir, "ui/styles.css"), `body { color: var(--t3-text); }`)
	writeFile(t, filepath.Join(pluginDir, "ui/app.js"), `window.__loaded = true;`)
	if err := os.Symlink(outside, filepath.Join(pluginDir, "ui/escape.html")); err != nil {
		t.Fatal(err)
	}
	manifest := map[string]any{
		"id":                "demo",
		"name":              "Demo",
		"version":           "1.0.0",
		"agentInstructions": "Use t3lite_demo tools for demo tasks.",
		"contributes": map[string]any{
			"sidebarPages": []any{
				map[string]any{"id": "home", "title": "Home", "icon": "puzzle", "entry": "ui/index.html"},
				map[string]any{"id": "bad", "title": "Bad", "entry": "../secret.html"},
				map[string]any{"id": "sym", "title": "Sym", "entry": "ui/escape.html"},
			},
		},
		"mcp": map[string]any{
			"command": []string{"node", "mcp.mjs"},
		},
		"settingsSchema": []any{
			map[string]any{"key": "greeting", "label": "Greeting", "type": "string", "default": "hi"},
		},
	}
	raw, _ := json.Marshal(manifest)
	writeFile(t, filepath.Join(pluginDir, "plugin.json"), string(raw))
	writeFile(t, filepath.Join(pluginDir, "mcp.mjs"), "// noop\n")

	settings := &memorySettings{}
	svc, err := New(Config{
		BaseDir:  base,
		Roots:    []string{root},
		Settings: settings,
		ListProjects: func(context.Context) []ProjectRef {
			return []ProjectRef{{ID: "p1", Title: "Proj", WorkspaceRoot: "/tmp/proj"}}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	list := svc.List()
	if len(list) != 1 {
		t.Fatalf("expected 1 plugin, got %d", len(list))
	}
	if len(list[0].SidebarPages) != 1 || list[0].SidebarPages[0].ID != "home" {
		t.Fatalf("expected traversal and symlink pages filtered out, got %+v", list[0].SidebarPages)
	}
	if list[0].Config["greeting"] != "hi" {
		t.Fatalf("expected schema default applied, got %+v", list[0].Config)
	}

	title, html, err := svc.ReadPage("demo", "home")
	if err != nil {
		t.Fatal(err)
	}
	if title != "Home" {
		t.Fatalf("unexpected title: %s", title)
	}
	if !strings.Contains(html, "body { color: var(--t3-text); }") {
		t.Fatalf("expected CSS inlined in HTML")
	}
	if !strings.Contains(html, "window.__loaded = true;") {
		t.Fatalf("expected JS inlined in HTML")
	}
	if !strings.Contains(html, "window.t3Plugin") {
		t.Fatalf("expected bootstrap shim injected")
	}
	if !strings.Contains(html, "setHeader") || !strings.Contains(html, "onHeaderAction") {
		t.Fatalf("expected header bridge injected in bootstrap shim")
	}
	if !strings.Contains(html, "setRoute") || !strings.Contains(html, "onRouteChange") {
		t.Fatalf("expected route bridge injected in bootstrap shim")
	}
	if strings.Contains(html, "<h1>secret</h1>") {
		t.Fatalf("unexpected secret inclusion")
	}

	specs := svc.MCPServers(context.Background(), MCPCallMeta{ThreadID: "thread-1", Cwd: "/tmp/proj"})
	if len(specs) != 1 {
		t.Fatalf("expected 1 MCP spec, got %d", len(specs))
	}
	if specs[0].Name != "t3lite_demo" || specs[0].Env["T3LITE_THREAD_ID"] != "thread-1" {
		t.Fatalf("unexpected MCP spec: %+v", specs[0])
	}
	if specs[0].PluginName != "Demo" || specs[0].AgentInstructions != "Use t3lite_demo tools for demo tasks." {
		t.Fatalf("expected plugin metadata and agentInstructions on MCP spec, got %+v", specs[0])
	}
	if !filepath.IsAbs(specs[0].Command) || !filepath.IsAbs(specs[0].Args[0]) {
		t.Fatalf("expected absolute MCP command and script path: %+v", specs[0])
	}
	ctxBytes, err := os.ReadFile(specs[0].Env["T3LITE_PLUGIN_CONTEXT_FILE"])
	if err != nil {
		t.Fatal(err)
	}
	var ctxFile ContextFile
	if err := json.Unmarshal(ctxBytes, &ctxFile); err != nil {
		t.Fatal(err)
	}
	if len(ctxFile.Projects) != 1 || ctxFile.Projects[0].ID != "p1" {
		t.Fatalf("expected project written to context file, got %+v", ctxFile)
	}

	if _, _, err := svc.SetEnabled(context.Background(), "demo", false); err != nil {
		t.Fatal(err)
	}
	if specs := svc.MCPServers(context.Background(), MCPCallMeta{ThreadID: "thread-1", Cwd: "/tmp/proj"}); len(specs) != 0 {
		t.Fatalf("expected disabled plugin omitted from MCP servers, got %+v", specs)
	}
	if _, _, err := svc.ReadPage("demo", "home"); err == nil {
		t.Fatal("expected disabled plugin page read to fail")
	}
}

func TestStdioRPCCallAndConfigUpdate(t *testing.T) {
	base := t.TempDir()
	root := t.TempDir()
	pluginDir := filepath.Join(root, "echo")
	serverScript := `
import readline from "node:readline";
import fs from "node:fs";
const rl = readline.createInterface({ input: process.stdin });
rl.on("line", (line) => {
  const req = JSON.parse(line);
  if (req.method === "echo") {
    const ctx = JSON.parse(fs.readFileSync(process.env.T3LITE_PLUGIN_CONTEXT_FILE, "utf8"));
    process.stdout.write(JSON.stringify({ jsonrpc: "2.0", id: req.id, result: { params: req.params, label: ctx.config.label } }) + "\n");
  } else {
    process.stdout.write(JSON.stringify({ jsonrpc: "2.0", id: req.id, error: { code: -32601, message: "not found" } }) + "\n");
  }
});
`
	writeFile(t, filepath.Join(pluginDir, "server.mjs"), serverScript)
	manifest := map[string]any{
		"id":      "echo",
		"name":    "Echo",
		"version": "1.0.0",
		"runtime": map[string]any{"kind": "stdio", "command": []string{"node", "server.mjs"}},
		"settingsSchema": []any{
			map[string]any{"key": "label", "label": "Label", "type": "string", "default": "default-label"},
		},
	}
	raw, _ := json.Marshal(manifest)
	writeFile(t, filepath.Join(pluginDir, "plugin.json"), string(raw))

	svc, err := New(Config{BaseDir: base, Roots: []string{root}, Settings: &memorySettings{}})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	res, err := svc.Call(context.Background(), "echo", "echo", map[string]any{"msg": "hello"})
	if err != nil {
		t.Fatal(err)
	}
	m, ok := res.(map[string]any)
	if !ok || m["label"] != "default-label" {
		t.Fatalf("unexpected RPC result: %+v", res)
	}

	if _, _, err := svc.UpdateConfig(context.Background(), "echo", map[string]any{"label": "updated"}); err != nil {
		t.Fatal(err)
	}
	res, err = svc.Call(context.Background(), "echo", "echo", map[string]any{"msg": "again"})
	if err != nil {
		t.Fatal(err)
	}
	m, ok = res.(map[string]any)
	if !ok || m["label"] != "updated" {
		t.Fatalf("expected updated config after restart, got %+v", res)
	}
}

func TestOnStartupActivationAndHostEnv(t *testing.T) {
	base := t.TempDir()
	root := t.TempDir()
	pluginDir := filepath.Join(root, "daemon")
	marker := filepath.Join(base, "started.json")
	serverScript := `
import fs from "node:fs";
import readline from "node:readline";
fs.writeFileSync(` + "`" + marker + "`" + `, JSON.stringify({
  endpoint: process.env.T3LITE_HOST_ENDPOINT || "",
  token: process.env.T3LITE_HOST_TOKEN || "",
  ctx: JSON.parse(fs.readFileSync(process.env.T3LITE_PLUGIN_CONTEXT_FILE, "utf8")),
}));
const rl = readline.createInterface({ input: process.stdin });
rl.on("line", (line) => {
  const req = JSON.parse(line);
  process.stdout.write(JSON.stringify({ jsonrpc: "2.0", id: req.id, result: { ok: true } }) + "\n");
});
`
	writeFile(t, filepath.Join(pluginDir, "server.mjs"), serverScript)
	manifest := map[string]any{
		"id":      "daemon",
		"name":    "Daemon",
		"version": "1.0.0",
		"runtime": map[string]any{"kind": "stdio", "command": []string{"node", "server.mjs"}, "activation": "onStartup"},
	}
	raw, _ := json.Marshal(manifest)
	writeFile(t, filepath.Join(pluginDir, "plugin.json"), string(raw))

	svc, err := New(Config{
		BaseDir:      base,
		Roots:        []string{root},
		Settings:     &memorySettings{},
		HostEndpoint: "http://127.0.0.1:9999/internal/plugin/v1/call",
		HostToken:    "secret-host-token",
	})
	if err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(5 * time.Second)
	var data []byte
	for time.Now().Before(deadline) {
		data, err = os.ReadFile(marker)
		if err == nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if err != nil {
		svc.Close()
		t.Fatalf("expected onStartup plugin to start automatically: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(data, &payload); err != nil {
		svc.Close()
		t.Fatal(err)
	}
	if payload["endpoint"] != "http://127.0.0.1:9999/internal/plugin/v1/call" || payload["token"] != "secret-host-token" {
		svc.Close()
		t.Fatalf("expected host env vars injected, got %+v", payload)
	}
	ctxBytes, _ := json.Marshal(payload["ctx"])
	if strings.Contains(string(ctxBytes), "secret-host-token") {
		svc.Close()
		t.Fatalf("host token must not be written into context file: %s", string(ctxBytes))
	}
	svc.Close()
}

func TestManifestCapabilitiesNormalizationAndLookup(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "plugins")
	dir := filepath.Join(root, "capdemo")
	writeFile(t, filepath.Join(dir, "plugin.json"), `{"id":"capdemo","name":"CapDemo","version":"1.0.0","capabilities":[" Workspace.Read ","telemetry.read","workspace.read",""]}`)

	svc, err := New(Config{
		BaseDir:  base,
		Roots:    []string{root},
		Settings: &memorySettings{},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	list := svc.List()
	if len(list) != 1 {
		t.Fatalf("expected 1 plugin, got %d", len(list))
	}
	if len(list[0].Capabilities) != 2 || list[0].Capabilities[0] != "telemetry.read" || list[0].Capabilities[1] != "workspace.read" {
		t.Fatalf("unexpected normalized capabilities: %+v", list[0].Capabilities)
	}
	if allowed, known := svc.HasCapability("capdemo", "workspace.read"); !known || !allowed {
		t.Fatalf("expected workspace.read allowed, got allowed=%v known=%v", allowed, known)
	}
	if allowed, known := svc.HasCapability("capdemo", "threads.write"); !known || allowed {
		t.Fatalf("expected threads.write denied, got allowed=%v known=%v", allowed, known)
	}
	if _, known := svc.HasCapability("missing", "workspace.read"); known {
		t.Fatal("expected unknown plugin reported as known=false")
	}
	if _, err := svc.PluginDataDir("../escape"); err == nil {
		t.Fatal("expected invalid plugin id rejected")
	}
}

func TestPluginBootstrapOpensExternalLinksViaHost(t *testing.T) {
	script := pluginBootstrapScript("demo", "home")
	for _, needle := range []string{
		`openExternal: function(url)`,
		`action: "openExternal"`,
		`saveFile: function(payload)`,
		`action: "saveFile"`,
		`document.addEventListener("click"`,
		`closest("a[href]")`,
		`/^(?:https?|mailto):/i`,
		`window.t3Plugin.host.openExternal(href)`,
	} {
		if !strings.Contains(script, needle) {
			t.Fatalf("plugin bootstrap script missing %q", needle)
		}
	}
}

func TestPluginAgentModeSkillMCPOff(t *testing.T) {
	base := t.TempDir()
	root := t.TempDir()
	pluginDir := filepath.Join(root, "alpha")
	writeFile(t, filepath.Join(pluginDir, "SKILL.md"), "# Alpha\nUse cli.mjs\n")
	writeFile(t, filepath.Join(pluginDir, "mcp.mjs"), "// noop\n")
	manifest := map[string]any{
		"id":      "alpha",
		"name":    "Alpha",
		"version": "1.0.0",
		"skill":   map[string]any{"file": "SKILL.md", "summary": "Manage Alpha via CLI."},
		"mcp":     map[string]any{"serverName": "t3lite_alpha", "command": []string{"node", "mcp.mjs"}},
		"settingsSchema": []any{
			map[string]any{"key": "agentMode", "label": "Agent mode", "type": "string", "default": "skill"},
		},
	}
	raw, _ := json.Marshal(manifest)
	writeFile(t, filepath.Join(pluginDir, "plugin.json"), string(raw))

	settings := &memorySettings{}
	svc, err := New(Config{
		BaseDir:            base,
		Roots:              []string{root},
		Settings:           settings,
		HostTokenForPlugin: func(id string) string { return "tok-" + id },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	// Default mode is skill: zero MCP servers, one SkillEntry with token + context env.
	if got := svc.MCPServers(context.Background(), MCPCallMeta{}); len(got) != 0 {
		t.Fatalf("expected 0 MCP servers in skill mode, got %+v", got)
	}
	skills := svc.SkillEntries(context.Background(), MCPCallMeta{ThreadID: "t1"})
	if len(skills) != 1 || skills[0].ID != "alpha" || skills[0].Env["T3LITE_PLUGIN_TOKEN_ALPHA"] != "tok-alpha" {
		t.Fatalf("unexpected skill entries: %+v", skills)
	}
	if sum := svc.List()[0]; !sum.HasSkill || sum.AgentMode != "skill" {
		t.Fatalf("unexpected summary in skill mode: %+v", sum)
	}

	// Override to mcp: returns MCP server, zero skill entries.
	if _, _, err := svc.UpdateConfig(context.Background(), "alpha", map[string]any{"agentMode": "mcp"}); err != nil {
		t.Fatal(err)
	}
	if got := svc.SkillEntries(context.Background(), MCPCallMeta{}); len(got) != 0 {
		t.Fatalf("expected 0 skill entries in mcp mode, got %+v", got)
	}
	if got := svc.MCPServers(context.Background(), MCPCallMeta{}); len(got) != 1 || got[0].Name != "t3lite_alpha" {
		t.Fatalf("expected 1 MCP server in mcp mode, got %+v", got)
	}
	if sum := svc.List()[0]; sum.AgentMode != "mcp" {
		t.Fatalf("expected agentMode=mcp, got %+v", sum)
	}

	// Override to off: neither MCP nor skill.
	if _, _, err := svc.UpdateConfig(context.Background(), "alpha", map[string]any{"agentMode": "off"}); err != nil {
		t.Fatal(err)
	}
	if len(svc.SkillEntries(context.Background(), MCPCallMeta{})) != 0 || len(svc.MCPServers(context.Background(), MCPCallMeta{})) != 0 {
		t.Fatal("expected neither skill nor MCP in off mode")
	}
}
