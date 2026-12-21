package provider

import (
	"encoding/json"
	"maps"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestClaudeSubagentToolDetails(t *testing.T) {
	type M = map[string]any
	var steps []M
	a := newClaudeAgents(func(_ string, d M) {
		if step := obj(d["step"]); step != nil {
			steps = append(steps, step)
		}
	})
	a.start("child", nil)
	send := func(role string, blocks ...any) { a.child("child", M{"type": role, "message": M{"content": blocks}}) }
	read := M{"type": "tool_use", "id": "first", "name": "Read"}
	a.child("child", M{"type": "stream_event", "event": M{"type": "content_block_start", "content_block": read}})
	read["input"] = M{"file_path": "source.go", "offset": float64(3), "limit": 9, "unknown": "private"}
	for range 2 {
		send("assistant", read, M{"type": "tool_use", "id": "second", "name": "Bash", "input": M{"command": "pwd", "description": "private"}})
	}
	send("user", M{"type": "tool_result", "tool_use_id": "second", "content": []any{M{"type": "image", "text": "private"}, M{"type": "text", "text": "/src"}, M{"type": "thinking", "text": "private"}}}, M{"type": "tool_result", "tool_use_id": "first", "content": "package demo"})
	a.child("child", M{"type": "tool_progress", "tool_use_id": "third", "tool_name": "Read", "input": read["input"]})
	if len(steps) != 6 {
		t.Fatalf("steps %v", steps)
	}
	want := []M{nil, {"filePath": "source.go", "offset": 3, "limit": 9}, {"command": "pwd"}, {"command": "pwd", "output": "/src"}, {"filePath": "source.go", "offset": 3, "limit": 9, "output": "package demo"}, nil}
	for i, step := range steps {
		if !maps.Equal(obj(step["detail"]), want[i]) || step["callOrdinal"] != []any{1, 1, 2, 2, 1, nil}[i] {
			t.Fatalf("step %d %v", i, step)
		}
	}
}

func TestCodexSubagentToolDetails(t *testing.T) {
	type M = map[string]any
	var steps []M
	a := newSubagents("codex", func(_ string, d M) {
		if step := obj(d["step"]); step != nil {
			steps = append(steps, step)
		}
	})
	a.start("child", nil)
	item := func(method string, v M) { a.codexChild("child", method, M{"item": v}) }
	for _, id := range []string{"first", "second"} {
		item("item/started", M{"type": "commandExecution", "id": id, "command": "pwd", "cwd": "private"})
	}
	for _, chunk := range []string{"/s", "rc"} {
		a.codexChild("child", "item/commandExecution/outputDelta", M{"itemId": "first", "delta": chunk})
	}
	for range 2 {
		item("item/completed", M{"type": "commandExecution", "id": "second", "exitCode": 2, "aggregatedOutput": "failed"})
	}
	item("item/completed", M{"type": "commandExecution", "id": "first", "exitCode": 0})
	item("item/completed", M{"type": "fileChange", "id": "third", "changes": []any{M{"path": "main.go", "diff": "+line", "kind": M{"type": "update"}}}})
	if len(steps) != 5 || steps[2]["callOrdinal"] != 2 || steps[3]["callOrdinal"] != 1 || !maps.Equal(obj(steps[2]["detail"]), M{"command": "pwd", "output": "failed", "exitCode": 2}) || !maps.Equal(obj(steps[3]["detail"]), M{"command": "pwd", "output": "/src", "exitCode": 0}) || !maps.Equal(obj(steps[4]["detail"]), M{"filePath": "main.go", "output": "+line"}) {
		t.Fatalf("steps %v", steps)
	}
}

func TestSubagentToolPreviewBounds(t *testing.T) {
	type M = map[string]any
	for _, fields := range []M{{"filePath": "/tmp/.env.local"}, {"filePath": ".ssh/id_ed25519"}, {"command": "cat ~/.aws/credentials"}, {"command": "curl -H 'Authorization: Bearer example'"}, {"newText": "API_KEY=example"}} {
		var call childCall
		call.mergePreview(fields)
		call.mergePreview(M{"output": "private"})
		if len(call.preview) > 0 {
			t.Fatalf("sensitive detail %v", call.preview)
		}
	}
	var call childCall
	call.mergePreview(M{"command": "pwd", "output": "sk-example123456"})
	if !maps.Equal(call.preview, M{"command": "pwd"}) {
		t.Fatal(call.preview)
	}
	for _, text := range []string{"界", "\n", "<"} {
		var edit childCall
		large := strings.Repeat(text, 5000)
		edit.mergePreview(claudeChildInput("Edit", M{"file_path": "main.go", "old_string": large, "new_string": large, "unknown": "private"}))
		edit.mergePreview(M{"output": large})
		data, err := json.Marshal(edit.preview)
		if err != nil || len(data) > 2048 || edit.preview["truncated"] != true {
			t.Fatalf("size=%d err=%v", len(data), err)
		}
		for _, key := range []string{"oldText", "newText"} {
			if s := str(edit.preview[key]); s == "" || !utf8.ValidString(s) {
				t.Fatalf("invalid %s", key)
			}
		}
	}
}
