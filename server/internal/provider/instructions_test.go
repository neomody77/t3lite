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
