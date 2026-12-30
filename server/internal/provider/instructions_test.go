package provider

import (
	"context"
	"strings"
	"testing"
)

func TestBuildHostInstructions(t *testing.T) {
	text := BuildHostInstructions(HostInstructionsInput{
		HostLabel:       "studio",
		Driver:          "antigravity",
		Model:           "gemini-pro-orchestrator-neon",
		InteractionMode: "plan",
		Cwd:             "/tmp/workspace",
		MCPServers: []MCPServer{
			{
				Name:              "t3lite_alpha",
				PluginID:          "alpha",
				PluginName:        "Alpha Notes",
				AgentInstructions: "Use alpha_read and alpha_write for local notes.",
			},
		},
	})
	for _, want := range []string{
		"## T3Lite runtime",
		"host: studio",
		"antigravity harness",
		"gemini-pro-orchestrator-neon",
		"Workspace directory: /tmp/workspace.",
		"Interaction mode: Plan.",
		"## Enabled plugins and MCP servers",
		"call_mcp_tool",
		"ToolSearch",
		"**Alpha Notes** (MCP server `t3lite_alpha`): Use alpha_read and alpha_write for local notes.",
		"## Host capability boundaries",
		"preview_*",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("expected instructions to contain %q, got:\n%s", want, text)
		}
	}
	if strings.Contains(strings.ToLower(text), "wiki") {
		t.Fatalf("host instructions must stay plugin-agnostic, got:\n%s", text)
	}
}

func TestBuildHostInstructionsActiveSkillsAndHash(t *testing.T) {
	base := BuildHostInstructions(HostInstructionsInput{
		HostLabel: "studio",
		Driver:    "codex",
		Cwd:       "/tmp/workspace",
	})
	withSkill := BuildHostInstructions(HostInstructionsInput{
		HostLabel: "studio",
		Driver:    "codex",
		Cwd:       "/tmp/workspace",
		ActiveSkills: []SkillInstruction{
			{
				ID:       "release-helper",
				Name:     "Release Helper",
				FilePath: "/tmp/base/skills/release-helper/SKILL.md",
				Content:  "Always verify checksums before publishing.",
			},
		},
	})
	for _, want := range []string{
		"## Active skills",
		"### Release Helper (`release-helper`)",
		"Managed file: `/tmp/base/skills/release-helper/SKILL.md`",
		"Always verify checksums before publishing.",
	} {
		if !strings.Contains(withSkill, want) {
			t.Fatalf("expected active skills section to contain %q, got:\n%s", want, withSkill)
		}
	}
	if instructionsHash(base) == instructionsHash(withSkill) {
		t.Fatalf("expected instructionsHash to change when active skills change")
	}
}

func TestWrapACPInstructionsPreservesSlashCommands(t *testing.T) {
	if got := wrapACPInstructions("/compact keep decisions", "hello"); got != "/compact keep decisions" {
		t.Fatalf("expected slash command untouched, got %q", got)
	}
	got := wrapACPInstructions("Check notes", "Use MCP")
	if !strings.HasPrefix(got, "<t3lite_instructions>\nUse MCP\n</t3lite_instructions>\n\n<user_request>\nCheck notes\n</user_request>") {
		t.Fatalf("unexpected wrapped prompt: %q", got)
	}
}

func TestACPInstructionsDedupAndReinject(t *testing.T) {
	m, req, capture := acpFixture(t, "normal")
	runPrompt := func(prompt, inst string, fresh bool) {
		t.Helper()
		r := req
		r.RunID = req.RunID + "-" + prompt
		r.Prompt = prompt
		r.HostInstructions = inst
		r.FreshContext = fresh
		if err := m.Run(context.Background(), r, func(Event) {}); err != nil {
			t.Fatal(err)
		}
	}

	runPrompt("first", "inst-v1", false)
	runPrompt("second", "inst-v1", false)
	runPrompt("third", "inst-v2", false)
	runPrompt("fourth", "inst-v2", true)

	var prompts []string
	for _, frame := range readCapture(t, capture) {
		if frame["method"] == "session/prompt" {
			blocks := objSlice(obj(frame["params"])["prompt"])
			if len(blocks) > 0 {
				prompts = append(prompts, str(blocks[0]["text"]))
			}
		}
	}
	if len(prompts) != 4 {
		t.Fatalf("expected 4 prompts, got %d", len(prompts))
	}
	if !strings.Contains(prompts[0], "<t3lite_instructions>\ninst-v1\n</t3lite_instructions>") {
		t.Fatalf("expected first turn wrapped, got %q", prompts[0])
	}
	if prompts[1] != "second" {
		t.Fatalf("expected unchanged second turn unwrapped, got %q", prompts[1])
	}
	if !strings.Contains(prompts[2], "<t3lite_instructions>\ninst-v2\n</t3lite_instructions>") {
		t.Fatalf("expected changed third turn re-wrapped, got %q", prompts[2])
	}
	if !strings.Contains(prompts[3], "<t3lite_instructions>\ninst-v2\n</t3lite_instructions>") {
		t.Fatalf("expected fresh fourth turn re-wrapped, got %q", prompts[3])
	}
}

func TestBuildHostInstructionsAvailableSkillsLeanMode(t *testing.T) {
	text := BuildHostInstructions(HostInstructionsInput{
		HostLabel: "studio",
		Driver:    "antigravity",
		Cwd:       "/tmp/workspace",
		AvailableSkills: []AvailableSkillEntry{
			{
				ID:       "wiki",
				Name:     "Workspace",
				Summary:  "Read/write Markdown pages and live SQLite widgets.",
				FilePath: "/tmp/plugins/wiki/SKILL.md",
			},
			{
				ID:       "t3lite-tasks",
				Name:     "Subagent tasks",
				Summary:  "Delegate async child threads via t3lite task CLI.",
				FilePath: "/tmp/runtime/skills/t3lite-tasks/SKILL.md",
			},
		},
	})
	for _, want := range []string{
		"## Available T3Lite skills",
		"on demand",
		"**Workspace** (`wiki`)",
		"`/tmp/plugins/wiki/SKILL.md`",
		"**Subagent tasks** (`t3lite-tasks`)",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("expected %q in:\n%s", want, text)
		}
	}
	for _, forbidden := range []string{
		"## Enabled plugins and MCP servers",
		"## Subagent delegation",
	} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("did not expect %q in lean skill-only mode:\n%s", forbidden, text)
		}
	}
}
