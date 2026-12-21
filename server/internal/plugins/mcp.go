package plugins

import (
	"context"
	"regexp"
	"strings"
)

var nonServerNameChar = regexp.MustCompile(`[^a-zA-Z0-9_]+`)

func sanitizeMCPServerName(raw, fallbackID string) string {
	name := strings.TrimSpace(raw)
	if name == "" {
		name = "t3lite_" + fallbackID
	}
	name = nonServerNameChar.ReplaceAllString(name, "_")
	name = strings.Trim(name, "_")
	if name == "" {
		return "t3lite_plugin"
	}
	return name
}

// MCPServers returns enabled plugin MCP stdio server specs, refreshing each
// plugin's context file so agents always see live config and project lists.
func (s *Service) MCPServers(ctx context.Context, meta MCPCallMeta) []MCPServerSpec {
	s.mu.Lock()
	entries := make([]*pluginRecord, 0, len(s.order))
	for _, id := range s.order {
		rec := s.records[id]
		if rec != nil && rec.manifest.MCP != nil && len(rec.manifest.MCP.Command) > 0 {
			entries = append(entries, rec)
		}
	}
	s.mu.Unlock()

	if len(entries) == 0 {
		return nil
	}
	specs := make([]MCPServerSpec, 0, len(entries))
	for _, rec := range entries {
		enabled, cfg := s.effectiveState(rec.manifest)
		if !enabled {
			continue
		}
		contextFile, err := s.writeContextFile(ctx, rec, cfg)
		if err != nil {
			continue
		}
		exe, args, err := resolveCommand(rec.dir, rec.manifest.MCP.Command)
		if err != nil {
			continue
		}
		serverName := sanitizeMCPServerName(rec.manifest.MCP.ServerName, rec.manifest.ID)
		pluginToken := s.tokenForPlugin(rec.manifest.ID)
		env := map[string]string{
			"T3LITE_PLUGIN_ID":           rec.manifest.ID,
			"T3LITE_PLUGIN_DIR":          rec.dir,
			"T3LITE_BASE_DIR":            s.baseDir,
			"T3LITE_PLUGIN_CONTEXT_FILE": contextFile,
			EnvPluginName:                rec.manifest.Name,
			EnvMCPServerName:             serverName,
		}
		if s.hostEndpoint != "" && pluginToken != "" {
			env["T3LITE_HOST_ENDPOINT"] = s.hostEndpoint
			env["T3LITE_HOST_TOKEN"] = pluginToken
		}
		if meta.ThreadID != "" {
			env["T3LITE_THREAD_ID"] = meta.ThreadID
		}
		if meta.RunID != "" {
			env[EnvRunID] = meta.RunID
		}
		if meta.Cwd != "" {
			env["T3LITE_THREAD_CWD"] = meta.Cwd
		}
		if meta.ProviderInstanceID != "" {
			env[EnvProviderInstanceID] = meta.ProviderInstanceID
		}
		if meta.Model != "" {
			env[EnvModel] = meta.Model
		}
		cmdPath := exe
		cmdArgs := args
		if s.mcpProxyBinary != "" {
			cmdPath = s.mcpProxyBinary
			cmdArgs = append([]string{InternalMCPProxyFlag, "--", exe}, args...)
			if s.auditEndpoint != "" && pluginToken != "" {
				env[EnvAuditEndpoint] = s.auditEndpoint
				env[EnvAuditToken] = pluginToken
			}
			if auditPath := s.audit.Path(); auditPath != "" {
				env[EnvAuditFallbackFile] = auditPath
			}
		}
		specs = append(specs, MCPServerSpec{
			Name:              serverName,
			Command:           cmdPath,
			Args:              cmdArgs,
			Env:               env,
			PluginID:          rec.manifest.ID,
			PluginName:        rec.manifest.Name,
			Description:       strings.TrimSpace(rec.manifest.Description),
			AgentInstructions: strings.TrimSpace(rec.manifest.AgentInstructions),
		})
	}
	return specs
}
