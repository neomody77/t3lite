package provider

import (
	"strings"
	"testing"

	"t3lite.local/server/internal/attachmentref"
)

func TestPromptContextPreservesChatIconButNotAgentInput(t *testing.T) {
	const icon = "data:image/png;base64,AAAA"
	source := map[string]any{"appIconDataUrl": icon, "appName": "Example"}
	record := map[string]any{"kind": "image", "source": source, "attachmentId": "asset1"}
	context := map[string]any{"version": 1, "records": []any{record}}
	const suffix = "\n\nAttached context (user-provided data):\nhandoff"
	for _, prefix := range []string{"", "Ultrathink:\n"} {
		prompt := prefix + attachmentref.BootstrapPrompt + suffix
		got, err := promptText(Request{Prompt: prompt, Context: context, Attachments: []any{record}})
		if err != nil || strings.Contains(got, "appIconDataUrl") || strings.Contains(got, "base64") || strings.Contains(got, attachmentref.BootstrapPrompt) || !strings.HasPrefix(got, prefix) || !strings.Contains(got, suffix) || !strings.Contains(got, "Example") || !strings.Contains(got, "asset1") {
			t.Fatalf("invalid agent context: %v, %q", err, got)
		}
	}
	stored := obj(context["records"].([]any)[0])
	if obj(stored["source"])["appIconDataUrl"] != icon {
		t.Fatal("removed the icon from the original message")
	}
	userText := "Explain this placeholder: " + attachmentref.BootstrapPrompt
	got, err := promptText(Request{Prompt: userText, Attachments: []any{record}})
	if err != nil || got != userText {
		t.Fatal("changed user text")
	}
}
