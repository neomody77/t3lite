package provider

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
)

type SkillInstruction struct {
	ID          string
	Name        string
	Description string
	FilePath    string
	Content     string
}

type AvailableSkillEntry struct {
	ID       string
	Name     string
	Summary  string
	FilePath string
}

type HostInstructionsInput struct {
	HostLabel       string
	Driver          string
	Model           string
	InteractionMode string
	Cwd             string
	MCPServers      []MCPServer
	AvailableSkills []AvailableSkillEntry
	ActiveSkills    []SkillInstruction
}

// BuildHostInstructions builds concise, plugin-agnostic runtime guidance so
// providers know the host identity, interaction mode, attached plugin MCP
// servers, and capability boundaries.
func BuildHostInstructions(in HostInstructionsInput) string {
	var sections []string

	var runtimeLines []string
	runtimeLines = append(runtimeLines, "## T3Lite runtime")
	host := "T3Lite"
	if label := strings.TrimSpace(in.HostLabel); label != "" {
		host += fmt.Sprintf(" (host: %s)", label)
	}
	details := fmt.Sprintf("You are running in %s", host)
	if driver := strings.TrimSpace(in.Driver); driver != "" {
		details += fmt.Sprintf(" through the %s harness", driver)
	}
	if model := strings.TrimSpace(in.Model); model != "" && model != "auto" && model != "default" {
		details += fmt.Sprintf(", as %s", model)
	}
	details += "."
	if cwd := strings.TrimSpace(in.Cwd); cwd != "" {
		details += fmt.Sprintf(" Workspace directory: %s.", cwd)
	}
	runtimeLines = append(runtimeLines, details)

	if strings.TrimSpace(in.InteractionMode) == "plan" {
		runtimeLines = append(runtimeLines, "Interaction mode: Plan. Investigate with read-only actions, do not edit files or execute implementation changes, and return a concrete implementation plan.")
	} else {
		runtimeLines = append(runtimeLines, "Interaction mode: Default. Prefer making reasonable assumptions and carrying out the user's request. Ask a concise question only when a missing user decision would materially change the result.")
	}
	runtimeLines = append(runtimeLines, "Formatting: link cited or produced files by absolute path, and embed images, video, or audio using Markdown image syntax with absolute file paths.")
	sections = append(sections, strings.Join(runtimeLines, "\n"))

	if len(in.AvailableSkills) > 0 {
		var availLines []string
		availLines = append(availLines,
			"## Available T3Lite skills",
			"Read a skill's SKILL.md on demand before calling its CLI; skip unused skills to keep context lean.",
		)
		for _, sk := range in.AvailableSkills {
			id := strings.TrimSpace(sk.ID)
			name := strings.TrimSpace(sk.Name)
			if name == "" {
				name = id
			}
			if name == "" || strings.TrimSpace(sk.FilePath) == "" {
				continue
			}
			line := fmt.Sprintf("- **%s**", name)
			if id != "" {
				line += fmt.Sprintf(" (`%s`)", id)
			}
			if summary := strings.TrimSpace(sk.Summary); summary != "" {
				line += ": " + summary
			}
			line += fmt.Sprintf(" Guide: `%s`", strings.TrimSpace(sk.FilePath))
			availLines = append(availLines, line)
		}
		sections = append(sections, strings.Join(availLines, "\n"))
	}

	if len(in.MCPServers) > 0 {
		var pluginLines []string
		pluginLines = append(pluginLines,
			"## Enabled plugins and MCP servers",
			"The following T3Lite plugin MCP servers are attached to this session. MCP tools may be lazy-loaded (for example via `call_mcp_tool` after reading `<appDataDir>/mcp/<serverName>/<toolName>.json` in Antigravity ACP, or via `ToolSearch` in Claude Code). Always inspect or try calling the MCP server's tools before claiming a capability or tool is unavailable.",
		)
		for _, srv := range in.MCPServers {
			name := strings.TrimSpace(srv.Name)
			if name == "" {
				continue
			}
			display := strings.TrimSpace(srv.PluginName)
			if display == "" {
				display = name
			}
			desc := strings.TrimSpace(srv.AgentInstructions)
			if desc == "" {
				desc = strings.TrimSpace(srv.Description)
			}
			if desc != "" {
				pluginLines = append(pluginLines, fmt.Sprintf("- **%s** (MCP server `%s`): %s", display, name, desc))
			} else {
				pluginLines = append(pluginLines, fmt.Sprintf("- **%s** (MCP server `%s`)", display, name))
			}
		}
		sections = append(sections, strings.Join(pluginLines, "\n"))
	}

	hasOrchestrator := false
	for _, srv := range in.MCPServers {
		if strings.TrimSpace(srv.Name) == "t3_code" {
			hasOrchestrator = true
			break
		}
	}
	if hasOrchestrator {
		sections = append(sections, strings.Join([]string{
			"## Subagent delegation",
			"This session includes the `t3_code` orchestrator MCP server with `orchestrator_capabilities`, `delegate_task`, `task_status`, and `task_cancel`. Default to `mode: \"async\"`: completion wakes this thread automatically, so do not poll or wait in loops. Use `task_cancel` to stop a delegated child task.",
		}, "\n"))
	}

	if len(in.ActiveSkills) > 0 {
		var skillLines []string
		skillLines = append(skillLines,
			"## Active skills",
			"The following T3Lite skills are enabled for this session. Follow their instructions when relevant.",
		)
		for _, sk := range in.ActiveSkills {
			name := strings.TrimSpace(sk.Name)
			id := strings.TrimSpace(sk.ID)
			if name == "" {
				name = id
			}
			if name == "" {
				continue
			}
			heading := fmt.Sprintf("### %s", name)
			if id != "" {
				heading = fmt.Sprintf("### %s (`%s`)", name, id)
			}
			skillLines = append(skillLines, heading)
			if path := strings.TrimSpace(sk.FilePath); path != "" {
				skillLines = append(skillLines, fmt.Sprintf("Managed file: `%s`", path))
			}
			if body := strings.TrimSpace(sk.Content); body != "" {
				skillLines = append(skillLines, body)
			}
		}
		sections = append(sections, strings.Join(skillLines, "\n\n"))
	}

	boundary := "Built-in capabilities in this session are limited to the provider's own workspace, file, and shell tools plus the enabled plugins and MCP servers listed above. Do not assume T3Lite desktop-only tools such as `preview_*`, `device_*`, `delegate_task`, or built-in Git RPC tools exist unless they actually appear in your tool list."
	if hasOrchestrator {
		boundary = "Built-in capabilities in this session are limited to the provider's own workspace, file, and shell tools plus the enabled plugins and MCP servers listed above. Do not assume T3Lite desktop-only tools such as `preview_*`, `device_*`, or built-in Git RPC tools exist unless they actually appear in your tool list."
	}
	sections = append(sections, strings.Join([]string{
		"## Host capability boundaries",
		boundary,
	}, "\n"))

	return strings.Join(sections, "\n\n")
}

func wrapACPInstructions(prompt, instructions string) string {
	inst := strings.TrimSpace(instructions)
	if inst == "" || strings.HasPrefix(strings.TrimSpace(prompt), "/") {
		return prompt
	}
	return "<t3lite_instructions>\n" + inst + "\n</t3lite_instructions>\n\n<user_request>\n" + prompt + "\n</user_request>"
}

func instructionsHash(instructions string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(instructions)))
	return hex.EncodeToString(sum[:])
}

func InstructionsHash(instructions string) string {
	return instructionsHash(instructions)
}
