package provider

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

func TestMCPConfigSerializers(t *testing.T) {
	servers := []MCPServer{
		{
			Name:    "t3lite_wiki",
			Command: "/usr/local/bin/node",
			Args:    []string{"/path/with space/mcp.mjs"},
			Env: map[string]string{
				"T3LITE_THREAD_ID": "t-1",
				"T3LITE_PLUGIN_ID": "wiki",
			},
		},
	}

	// Claude JSON file
	path, cleanup, err := writeClaudeMCPConfig(servers)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatal(err)
	}
	wiki := obj(obj(parsed["mcpServers"])["t3lite_wiki"])
	if wiki["command"] != "/usr/local/bin/node" {
		t.Fatalf("unexpected claude MCP config: %+v", parsed)
	}

	// Codex TOML -c args
	gotArgs := codexMCPConfigArgs(servers)
	wantArgs := []string{
		"-c", `mcp_servers.t3lite_wiki.command="/usr/local/bin/node"`,
		"-c", `mcp_servers.t3lite_wiki.args=["/path/with space/mcp.mjs"]`,
		"-c", `mcp_servers.t3lite_wiki.env={ T3LITE_PLUGIN_ID = "wiki", T3LITE_THREAD_ID = "t-1" }`,
	}
	if !reflect.DeepEqual(gotArgs, wantArgs) {
		t.Fatalf("codex args mismatch:\n got: %#v\nwant: %#v", gotArgs, wantArgs)
	}

	// ACP McpServerStdio payload (env must be sorted array of {name, value})
	v1 := acpMCPServersPayload(servers, 1)
	entry := obj(v1[0])
	if _, hasType := entry["type"]; hasType {
		t.Fatalf("ACP v1 entry must omit type: %+v", entry)
	}
	envSlice, ok := entry["env"].([]map[string]any)
	if !ok || len(envSlice) != 2 || envSlice[0]["name"] != "T3LITE_PLUGIN_ID" || envSlice[1]["name"] != "T3LITE_THREAD_ID" {
		t.Fatalf("unexpected ACP env slice: %#v", entry["env"])
	}
	v2 := acpMCPServersPayload(servers, 2)
	if obj(v2[0])["type"] != "stdio" {
		t.Fatalf("ACP v2 entry must include type=stdio: %+v", v2[0])
	}
}
