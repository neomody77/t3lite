package provider

import (
	"fmt"
	"reflect"
	"testing"
)

func validStepFields(step map[string]any) bool {
	if step["kind"] == "tool" {
		n, ok := step["callOrdinal"].(int)
		return (len(step) == 4 && step["detail"] == nil || len(step) == 5 && len(obj(step["detail"])) > 0) && ok && n > 0 && n <= maxChildCalls
	}
	return len(step) == 3 && step["callOrdinal"] == nil
}

func TestParallelSubagentCallOrdinals(t *testing.T) {
	var got []int
	a := newClaudeAgents(func(_ string, data map[string]any) {
		if step := obj(data["step"]); step != nil {
			got = append(got, step["callOrdinal"].(int))
		}
	})
	c := a.start("child", nil)
	a.childTool(c, "first", "Bash", "running", nil)
	a.childTool(c, "second", "Bash", "running", nil)
	a.childTool(c, "second", "", "failed", nil)
	a.childTool(c, "first", "", "completed", nil)
	if !reflect.DeepEqual(got, []int{1, 2, 2, 1}) {
		t.Fatalf("wrong call ordinals %v", got)
	}
}

func captureSteps(t *testing.T, got *[]string) eventSink {
	return func(kind string, data map[string]any) {
		if kind != "subagent.progress" || data["step"] == nil {
			return
		}
		step := obj(data["step"])
		if len(data) != 4 || !validStepFields(step) || data["progress"] != step["label"] {
			t.Fatalf("unexpected detail fields %v", data)
		}
		*got = append(*got, fmt.Sprintf("%s %s %s %s", data["id"], step["kind"], step["label"], step["status"]))
	}
}

func TestClaudeSubagentSteps(t *testing.T) {
	type M = map[string]any
	var got []string
	a := newClaudeAgents(captureSteps(t, &got))
	for _, id := range []string{"one", "two"} {
		a.bind(a.start(id, nil), "private-"+id)
	}
	start := func(id, name string) {
		a.child(id, M{"type": "assistant", "message": M{"content": []any{M{"type": "tool_use", "name": name, "id": "private-id", "input": M{"token": "secret"}}}}})
	}
	start("unknown", "Read")
	start("one", "Bash")
	start("two", "mcp__private__secret")
	a.child("two", M{"agent_id": "private-one", "type": "tool_progress", "tool_use_id": "private-id", "tool_name": "Read"})
	for range 10 {
		a.child("one", M{"type": "tool_progress", "tool_use_id": "private-id", "tool_name": "Bash", "elapsed_time_seconds": 3})
		a.task(M{"subtype": "task_progress", "task_id": "private-two", "tool_use_id": "one", "last_tool_name": "Read"})
		a.task(M{"subtype": "task_progress", "task_id": "private-two", "description": "/private/secret", "summary": "token", "usage": M{"tool_uses": float64(2), "total_tokens": 123}})
	}
	for _, id := range []string{"two", "one"} {
		a.child(id, M{"type": "user", "message": M{"content": []any{M{"type": "tool_result", "tool_use_id": "private-id", "content": "secret"}}}})
		start(id, "Bash")
	}
	want := []string{"one tool Bash running", "two tool Tool running", "one progress Bash · 3s info", "two progress Task progress · 2 tool uses: token info", "two tool Tool completed", "one tool Bash completed"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("steps %v", got)
	}
}

func TestCodexSubagentSteps(t *testing.T) {
	type M = map[string]any
	var got []string
	a := newSubagents("codex", captureSteps(t, &got))
	a.start("one", nil)
	a.codexChild("foreign", "item/started", M{"item": M{"id": "unknown", "type": "webSearch"}})
	item := M{"id": "private-item", "type": "mcpToolCall", "server": "secret", "tool": "/private/secret", "arguments": "secret", "status": "inProgress"}
	a.codexChild("one", "item/started", M{"turnId": "turn", "item": item})
	for range 5 {
		a.codexChild("one", "item/mcpToolCall/progress", M{"itemId": "private-item", "message": "token"})
		a.codexChild("one", "turn/plan/updated", M{"explanation": "secret", "plan": []any{M{"status": "completed", "step": "secret"}, M{"status": "inProgress", "step": "/path"}}})
	}
	item["status"] = "completed"
	a.codexChild("one", "item/completed", M{"item": item})
	a.codexChild("one", "turn/completed", M{"turn": M{"id": "turn", "status": "completed", "items": []any{item, M{"id": "private-two", "type": "fileChange", "status": "declined", "changes": "secret"}}}})
	a.codexChild("one", "item/started", M{"item": item})
	want := []string{"one tool MCP running", "one progress MCP info", "one progress Plan: 1/2 completed info", "one tool MCP completed", "one tool Edit failed"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("steps %v", got)
	}
}

func TestSubagentStepFlood(t *testing.T) {
	var got []string
	a := newSubagents("codex", captureSteps(t, &got))
	c := a.start("one", nil)
	for i := range maxChildCalls * 2 {
		id := fmt.Sprint(i)
		a.childTool(c, id, "Shell", "running", nil)
		a.update(c, id, "Shell")
	}
	for i := range maxChildCalls * 2 {
		a.childTool(c, fmt.Sprint(i), "Shell", "completed", nil)
	}
	if len(got) != 2*maxChildCalls+maxChildUpdates || got[0] != "one tool Shell running" || got[len(got)-1] != "one tool Shell completed" {
		t.Fatalf("unexpected step count or endpoints: %d", len(got))
	}
}
