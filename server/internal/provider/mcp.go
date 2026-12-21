package provider

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
)

// MCPServer describes a stdio MCP server injected into a provider session.
type MCPServer struct {
	Name              string
	Command           string
	Args              []string
	Env               map[string]string
	PluginID          string
	PluginName        string
	Description       string
	AgentInstructions string
}

func writeClaudeMCPConfig(servers []MCPServer) (string, func(), error) {
	if len(servers) == 0 {
		return "", func() {}, nil
	}
	entries := make(map[string]any, len(servers))
	for _, s := range servers {
		args := s.Args
		if args == nil {
			args = []string{}
		}
		entry := map[string]any{
			"command": s.Command,
			"args":    args,
		}
		if len(s.Env) > 0 {
			entry["env"] = s.Env
		}
		entries[s.Name] = entry
	}
	data, err := json.Marshal(map[string]any{"mcpServers": entries})
	if err != nil {
		return "", nil, err
	}
	f, err := os.CreateTemp("", "t3lite-mcp-*.json")
	if err != nil {
		return "", nil, err
	}
	path := f.Name()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return "", nil, err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return "", nil, err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		return "", nil, err
	}
	return path, func() { _ = os.Remove(path) }, nil
}

func tomlQuote(s string) string {
	return strconv.Quote(s)
}

func tomlStringArray(items []string) string {
	if len(items) == 0 {
		return "[]"
	}
	parts := make([]string, len(items))
	for i, item := range items {
		parts[i] = tomlQuote(item)
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

func tomlInlineTable(m map[string]string) string {
	if len(m) == 0 {
		return "{}"
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s = %s", k, tomlQuote(m[k]))
	}
	return "{ " + strings.Join(parts, ", ") + " }"
}

func codexMCPConfigArgs(servers []MCPServer) []string {
	if len(servers) == 0 {
		return nil
	}
	args := make([]string, 0, len(servers)*6)
	for _, s := range servers {
		args = append(args,
			"-c", fmt.Sprintf("mcp_servers.%s.command=%s", s.Name, tomlQuote(s.Command)),
			"-c", fmt.Sprintf("mcp_servers.%s.args=%s", s.Name, tomlStringArray(s.Args)),
		)
		if len(s.Env) > 0 {
			args = append(args, "-c", fmt.Sprintf("mcp_servers.%s.env=%s", s.Name, tomlInlineTable(s.Env)))
		}
	}
	return args
}

func acpMCPServersPayload(servers []MCPServer, protocolVersion int) []any {
	if len(servers) == 0 {
		return []any{}
	}
	out := make([]any, 0, len(servers))
	for _, s := range servers {
		args := s.Args
		if args == nil {
			args = []string{}
		}
		keys := make([]string, 0, len(s.Env))
		for k := range s.Env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		env := make([]map[string]any, 0, len(keys))
		for _, k := range keys {
			env = append(env, map[string]any{"name": k, "value": s.Env[k]})
		}
		entry := map[string]any{
			"name":    s.Name,
			"command": s.Command,
			"args":    args,
			"env":     env,
		}
		if protocolVersion >= 2 {
			entry["type"] = "stdio"
		}
		out = append(out, entry)
	}
	return out
}

func isACPMCPRejectedError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "mcp") || strings.Contains(msg, "invalid param") || strings.Contains(msg, "-32602")
}
