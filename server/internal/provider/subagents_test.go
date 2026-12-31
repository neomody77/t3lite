package provider

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

func codexChildrenFixture(send func(any), notify func(string, map[string]any)) {
	type M = map[string]any
	call := M{"type": "collabAgentToolCall", "id": "spawn", "tool": "spawnAgent", "senderThreadId": "native-thread", "receiverThreadIds": []string{}, "status": "inProgress"}
	notify("item/started", M{"item": call})
	send(M{"method": "thread/started", "params": M{"thread": M{"id": "foreign", "parentThreadId": "other"}}})
	send(M{"method": "thread/started", "params": M{"thread": M{"id": "four", "parentThreadId": "native-thread"}}})
	call["receiverThreadIds"] = []string{"one", "two", "three"}
	call["status"] = "completed"
	call["agentsStates"] = M{"one": M{"status": "running"}, "two": M{"status": "pendingInit"}}
	notify("item/completed", M{"item": call})
	child := func(method string, data M) { data["threadId"] = "one"; send(M{"method": method, "params": data}) }
	child("turn/started", M{"turn": M{"id": "child-turn"}})
	child("turn/completed", M{"turn": M{"id": "wrong-turn", "status": "failed"}})
	child("item/agentMessage/delta", M{"delta": "secret"})
	child("item/reasoning/textDelta", M{"delta": "secret"})
	for range 2 {
		child("item/started", M{"turnId": "child-turn", "item": M{"id": "secret-item", "type": "commandExecution", "command": "secret", "status": "inProgress"}})
	}
	child("item/completed", M{"turnId": "wrong-turn", "item": M{"id": "other", "type": "commandExecution", "status": "completed"}})
	for range 2 {
		child("item/completed", M{"turnId": "child-turn", "item": M{"id": "secret-item", "type": "commandExecution", "status": "failed", "exitCode": 1, "aggregatedOutput": "secret"}})
	}
	child("item/completed", M{"item": M{"type": "agentMessage", "phase": "final_answer", "text": "answer"}})
	child("turn/completed", M{"turn": M{"id": "child-turn", "status": "completed"}})
	call["id"], call["tool"] = "wait", "wait"
	call["agentsStates"] = M{"one": M{"status": "errored"}, "two": M{"status": "errored", "message": "secret"}, "three": M{"status": "completed", "message": "last"}}
	notify("item/completed", M{"item": call})
}

func claudeChildrenFixture(scenario string, send func(any), read func() map[string]any) {
	type M = map[string]any
	agent := func(id, name string, bg bool) M {
		return M{"type": "tool_use", "id": id, "name": name, "input": M{"description": "title", "model": "test", "prompt": "goal", "run_in_background": bg}}
	}
	send(M{"type": "assistant", "message": M{"content": []M{agent("one", "Task", false), agent("two", "Agent", true), agent("three", "Agent", true), agent("four", "Agent", false)}}})
	send(M{"type": "system", "subtype": "task_started", "task_id": "shell", "task_type": "local_bash"})
	send(M{"type": "system", "subtype": "task_started", "tool_use_id": "two", "task_id": "native-two", "is_backgrounded": true})
	send(M{"type": "user", "message": M{"content": []M{{"type": "tool_result", "tool_use_id": "two", "content": "secret"}}}})
	send(M{"type": "assistant", "agent_id": "native-two", "message": M{"content": []M{{"type": "text", "text": "secret"}}}})
	if scenario == "claude-children-timeout" {
		if obj(read()["request"])["subtype"] != "stop_task" {
			os.Exit(44)
		}
		send(M{"type": "control_request", "request_id": "ask", "request": M{"subtype": "can_use_tool", "tool_name": "Bash"}})
		if obj(read()["response"])["request_id"] != "ask" {
			os.Exit(45)
		}
		return
	}
	if scenario == "claude-children-crash" {
		os.Exit(7)
	}
	if scenario == "claude-children-stop" {
		for _, status := range []string{"error", "success"} {
			msg := read()
			request := obj(msg["request"])
			if msg["type"] != "control_request" || request["subtype"] != "stop_task" || request["task_id"] != "native-two" || str(msg["request_id"]) == "" {
				os.Exit(42)
			}
			send(M{"type": "control_response", "response": M{"subtype": "success", "request_id": "unrelated"}})
			send(M{"type": "control_response", "response": M{"subtype": status, "request_id": msg["request_id"]}})
		}
		send(M{"type": "system", "subtype": "task_notification", "task_id": "native-two", "status": "stopped"})
		send(M{"type": "control_request", "parent_tool_use_id": "one", "session_id": "private-session", "request_id": "ask", "request": M{"subtype": "can_use_tool", "tool_name": "Bash"}})
		if obj(read()["response"])["request_id"] != "ask" {
			os.Exit(43)
		}
		return
	}
	tool := M{"type": "tool_use", "id": "secret-item", "name": "Read", "input": M{"path": "secret"}}
	send(M{"type": "stream_event", "parent_tool_use_id": "one", "event": M{"type": "content_block_start", "index": 0, "content_block": tool}})
	send(M{"type": "assistant", "parent_tool_use_id": "one", "message": M{"content": []M{{"type": "thinking", "thinking": "secret"}, {"type": "text", "text": "secret"}, tool}}})
	for range 2 {
		send(M{"type": "user", "parent_tool_use_id": "one", "message": M{"role": "user", "content": []M{{"type": "tool_result", "tool_use_id": "secret-item", "content": "secret", "is_error": true}}}})
	}
	send(M{"type": "user", "message": M{"content": []M{{"type": "tool_result", "tool_use_id": "one", "content": "answer\nagentId: secret"}}}})
	for range 3 {
		send(M{"type": "system", "subtype": "task_progress", "task_id": "native-two", "description": "run check", "last_tool_name": "Bash", "summary": "run check"})
	}
	send(M{"type": "system", "subtype": "task_notification", "task_id": "native-two", "status": "failed", "summary": "secret"})
	send(M{"type": "result", "parent_tool_use_id": "three", "subtype": "success", "result": "last"})
}

func TestNativeSubagents(t *testing.T) {
	for driver, scenario := range map[string]string{"claudeAgent": "claude-children", "codex": "codex-children"} {
		t.Run(driver, func(t *testing.T) {
			m, req, _ := fixture(t, driver, scenario)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			starts, ends, steps, results := map[string]int{}, map[string]string{}, map[string]string{}, map[string]string{}
			turns, canStop := 0, 0
			err := m.Run(ctx, req, func(e Event) {
				if strings.Contains(fmt.Sprint(e.Data), "secret") || strings.HasPrefix(e.Type, "tool.") {
					t.Errorf("unexpected child payload on %s", e.Type)
				}
				id := str(e.Data["id"])
				if strings.HasPrefix(e.Type, "subagent.") && (turns != 0 || e.Data["driver"] != driver || ends[id] != "") {
					t.Errorf("invalid event %v", e)
				}
				switch e.Type {
				case "subagent.started":
					starts[id]++
				case "subagent.progress":
					if e.Data["canStop"] == true {
						canStop++
					}
					if step := obj(e.Data["step"]); step != nil {
						if !validStepFields(step) || step["label"] != e.Data["progress"] {
							t.Errorf("unexpected step %v", step)
						}
						steps[id] += fmt.Sprintf("%s/%s/%s ", step["kind"], step["label"], step["status"])
					}
				case "subagent.completed":
					ends[id] = str(e.Data["status"])
					results[id] = str(e.Data["result"])
				case "turn.completed":
					turns++
				}
			})
			if err != nil || turns != 1 || !reflect.DeepEqual(starts, map[string]int{"one": 1, "two": 1, "three": 1, "four": 1}) || !reflect.DeepEqual(ends, map[string]string{"one": "completed", "two": "failed", "three": "completed", "four": "interrupted"}) || results["one"] != "answer" || results["three"] != "last" {
				t.Fatalf("err=%v turns=%d starts=%v ends=%v results=%v", err, turns, starts, ends, results)
			}
			if driver == "claudeAgent" && (steps["one"] != "tool/Read/running tool/Read/failed " || steps["two"] != "progress/Bash: run check/info " || canStop != 1) || driver == "codex" && (steps["one"] != "tool/Shell/running tool/Shell/failed " || canStop != 0) {
				t.Fatalf("steps=%v canStop=%d", steps, canStop)
			}
		})
	}
}

func TestClaudeStopSubagent(t *testing.T) {
	m, req, _ := fixture(t, "claudeAgent", "claude-children-stop")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	events := make(chan Event, 64)
	done := make(chan error, 1)
	go func() { done <- m.Run(ctx, req, func(e Event) { events <- e }); close(events) }()
	ready, stopped, approved, completed := false, false, false, false
	for e := range events {
		switch e.Type {
		case "subagent.progress":
			if e.Data["canStop"] != true {
				continue
			}
			ready = true
			for _, id := range []string{"native-two", "one", "unknown"} {
				if err := m.StopSubagent(ctx, req.RunID, id); err == nil {
					t.Fatalf("accepted %s", id)
				}
			}
			cancelled, abort := context.WithCancel(ctx)
			abort()
			if !errors.Is(m.StopSubagent(cancelled, req.RunID, "two"), context.Canceled) {
				t.Fatal("ignored cancellation")
			}
			if m.StopSubagent(ctx, req.RunID, "two") == nil {
				t.Fatal("ignored control error")
			}
			if err := m.StopSubagent(ctx, req.RunID, "two"); err != nil {
				t.Fatal(err)
			}
		case "subagent.completed":
			if e.Data["id"] == "two" {
				stopped = e.Data["status"] == "cancelled"
			}
		case "approval.requested":
			if !stopped || e.Data["parentToolUseId"] != "one" || m.StopSubagent(ctx, req.RunID, "two") == nil {
				t.Fatal("terminal stop or child approval routing")
			}
			if err := m.Respond(req.RunID, "ask", map[string]any{"behavior": "deny"}); err != nil {
				t.Fatal(err)
			}
			approved = true
		case "session.started":
			if e.Data["resumeId"] == "private-session" {
				t.Fatal("replaced parent session")
			}
		case "turn.completed":
			completed = approved
		}
	}
	if err := <-done; err != nil || !ready || !completed {
		t.Fatalf("ready=%t completed=%t err=%v", ready, completed, err)
	}
}

func TestClaudeSubagentExit(t *testing.T) {
	m, req, _ := fixture(t, "claudeAgent", "claude-children-crash")
	interrupted := 0
	err := m.Run(t.Context(), req, func(e Event) {
		if e.Type == "subagent.completed" && e.Data["status"] == "interrupted" {
			interrupted++
		}
	})
	if err == nil || interrupted != 4 {
		t.Fatalf("err=%v interrupted=%d", err, interrupted)
	}
}

func TestClaudeStopSubagentMissingAck(t *testing.T) {
	m, req, _ := fixture(t, "claudeAgent", "claude-children-timeout")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	events := make(chan Event, 64)
	done := make(chan error, 1)
	go func() { done <- m.Run(ctx, req, func(e Event) { events <- e }); close(events) }()
	timedOut, completed := false, false
	for e := range events {
		switch e.Type {
		case "subagent.progress":
			if e.Data["canStop"] != true {
				continue
			}
			deadline, stop := context.WithTimeout(ctx, 300*time.Millisecond)
			err := m.StopSubagent(deadline, req.RunID, "two")
			stop()
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("missing ack: %v", err)
			}
			timedOut = true
		case "approval.requested":
			if err := m.Respond(req.RunID, "ask", map[string]any{"behavior": "deny"}); err != nil {
				t.Fatal(err)
			}
		case "turn.completed":
			completed = true
		}
	}
	if err := <-done; err != nil || !timedOut || !completed {
		t.Fatalf("timeout=%t completed=%t err=%v", timedOut, completed, err)
	}
}

func TestClaudeSubagentTaskReuse(t *testing.T) {
	type M = map[string]any
	starts := map[string]bool{}
	ends := map[string]string{}
	a := newClaudeAgents(func(kind string, data M) {
		id := str(data["id"])
		if kind == "subagent.started" {
			starts[id] = true
		}
		if kind == "subagent.completed" {
			ends[id] = str(data["status"])
		}
	})
	for _, id := range []string{"first", "second"} {
		a.task(M{"subtype": "task_started", "task_type": "local_agent", "tool_use_id": id, "task_id": "shared", "run_id": id})
		if id == "second" {
			a.task(M{"subtype": "task_notification", "status": "failed", "task_id": "shared", "run_id": "first"})
		}
		a.task(M{"subtype": "task_notification", "status": "completed", "task_id": "shared", "run_id": id})
	}
	if len(starts) != 2 || ends["first"] != "completed" || ends["second"] != "completed" {
		t.Fatalf("starts=%v ends=%v", starts, ends)
	}
}
