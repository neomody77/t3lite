package provider

import (
	"encoding/json"
	"testing"
)

func TestPromptTextQueueEdit(t *testing.T) {
	const text = "edited B2\n"
	for _, version := range []any{1, float64(1), json.Number("1")} {
		got, err := promptText(Request{Prompt: text, Context: map[string]any{"version": version, "records": []any{}}})
		if err != nil || got != text {
			t.Fatalf("empty context (%T): prompt %q, err %v", version, got, err)
		}
	}
	for _, context := range []map[string]any{
		{"version": 1, "records": []any{map[string]any{"kind": "mention", "path": "main.go"}}},
		{"version": 1, "records": []any{}, "guest": map[string]any{"name": "guest"}},
		{"version": 1, "records": []any{}, "other": true},
		{"version": 2, "records": []any{}},
	} {
		payload, err := json.Marshal(context)
		if err != nil {
			t.Fatal(err)
		}
		got, err := promptText(Request{Prompt: text, Context: context})
		if err != nil || got != text+"\n\nAttached context (user-provided data):\n"+string(payload) {
			t.Fatalf("preserve %s: prompt %q, err %v", payload, got, err)
		}
	}
}
