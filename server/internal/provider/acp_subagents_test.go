package provider

import (
	"testing"
)

func TestACPSubagentsLifecycle(t *testing.T) {
	var events []Event
	s := &acpSession{
		sessionID:   "sess-1",
		turnID:      "turn-1",
		tools:       map[string]map[string]any{},
		toolOutputs: map[string]*acpBoundedText{},
		emit: func(kind string, data map[string]any) {
			events = append(events, Event{Type: kind, Data: data})
		},
	}
	s.subagents = newACPSubagents("antigravity", s.emit)

	// Start invoke_subagent
	s.handleToolUpdate("tool_call", map[string]any{
		"toolCallId": "call-sub-1",
		"title":      "invoke_subagent",
		"status":     "running",
		"rawInput": map[string]any{
			"TypeName": "research",
			"Role":     "Codebase Researcher",
			"Prompt":   "Inspect routing logic",
			"Model":    "inherit",
		},
	})
	// Child tool nested under parentToolCallId
	s.handleToolUpdate("tool_call", map[string]any{
		"toolCallId":       "call-child-read",
		"parentToolCallId": "call-sub-1",
		"title":            "read_file",
		"status":           "running",
		"rawInput":         map[string]any{"Path": "/tmp/routes.ts"},
	})
	s.handleToolUpdate("tool_call_update", map[string]any{
		"toolCallId":       "call-child-read",
		"parentToolCallId": "call-sub-1",
		"title":            "read_file",
		"status":           "completed",
		"content":          "route contents",
	})
	// Update with conversationId returned
	s.handleToolUpdate("tool_call_update", map[string]any{
		"toolCallId": "call-sub-1",
		"content":    `{"conversationId":"conv-abc12345","state":"running"}`,
	})
	// Follow-up send_message attaches progress to the tracked subagent
	s.handleToolUpdate("tool_call", map[string]any{
		"toolCallId": "call-msg-1",
		"title":      "send_message",
		"status":     "completed",
		"rawInput": map[string]any{
			"Recipient": "conv-abc12345",
			"Message":   "Also check failover",
		},
	})
	// Complete invoke_subagent
	s.handleToolUpdate("tool_call_update", map[string]any{
		"toolCallId": "call-sub-1",
		"status":     "completed",
		"rawOutput":  map[string]any{"result": "Found all routes"},
	})

	// Non-subagent tool passes through normally
	s.handleToolUpdate("tool_call", map[string]any{
		"toolCallId": "call-shell-1",
		"title":      "run_command",
		"status":     "running",
	})

	var started, completed, genericToolStarted int
	var gotModel any
	var gotResult string
	var gotProgressMsg bool
	for _, ev := range events {
		switch ev.Type {
		case "subagent.started":
			started++
			gotModel = ev.Data["model"]
			if ev.Data["driver"] != "antigravity" || ev.Data["title"] != "Codebase Researcher" || ev.Data["prompt"] != "Inspect routing logic" {
				t.Fatalf("unexpected subagent.started: %#v", ev.Data)
			}
		case "subagent.progress":
			if p, _ := ev.Data["progress"].(string); p == "Message: Also check failover" {
				gotProgressMsg = true
			}
		case "subagent.completed":
			completed++
			gotResult, _ = ev.Data["result"].(string)
			if ev.Data["status"] != "completed" {
				t.Fatalf("unexpected status: %#v", ev.Data)
			}
		case "tool.started":
			genericToolStarted++
			if ev.Data["toolCallId"] == "call-sub-1" || ev.Data["toolCallId"] == "call-child-read" {
				t.Fatalf("claimed subagent tool leaked as generic tool.started: %#v", ev.Data)
			}
		}
	}
	if started != 1 || completed != 1 || gotModel != nil || gotResult != "Found all routes" || !gotProgressMsg {
		t.Fatalf("unexpected lifecycle: started=%d completed=%d model=%v result=%q progressMsg=%v events=%#v", started, completed, gotModel, gotResult, gotProgressMsg, events)
	}
	if genericToolStarted != 2 {
		t.Fatalf("expected send_message and run_command as tool.started, got %d", genericToolStarted)
	}
}

func TestACPSubagentsManageKillAndSettle(t *testing.T) {
	var events []Event
	sa := newACPSubagents("antigravity", func(kind string, data map[string]any) {
		events = append(events, Event{Type: kind, Data: data})
	})

	sa.handleToolUpdate(map[string]any{
		"toolCallId": "sub-1",
		"title":      "invoke_subagent",
		"rawInput":   map[string]any{"Role": "Worker A", "Prompt": "work A"},
		"content":    `conversationId: "conv-worker-a1"`,
	})
	sa.handleToolUpdate(map[string]any{
		"toolCallId": "sub-2",
		"title":      "invoke_subagent",
		"rawInput":   map[string]any{"Role": "Worker B", "Prompt": "work B"},
	})
	sa.handleToolUpdate(map[string]any{
		"toolCallId": "kill-1",
		"title":      "manage_subagents",
		"status":     "completed",
		"rawInput": map[string]any{
			"Action":          "kill",
			"ConversationIds": []any{"conv-worker-a1"},
		},
	})
	sa.settle()

	statuses := map[string]string{}
	for _, ev := range events {
		if ev.Type == "subagent.completed" {
			statuses[ev.Data["id"].(string)] = ev.Data["status"].(string)
		}
	}
	if statuses["sub-1"] != "cancelled" || statuses["sub-2"] != "interrupted" {
		t.Fatalf("unexpected statuses: %#v", statuses)
	}
}
