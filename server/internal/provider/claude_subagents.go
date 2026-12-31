package provider

import (
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
)

type claudeAgents struct {
	*subagents

	tasks     map[string]*subagent
	pending   map[string]stopRequest
	written   chan error
	writingID string
}

func newClaudeAgents(emit eventSink) *claudeAgents {
	return &claudeAgents{subagents: newSubagents("claudeAgent", emit), tasks: map[string]*subagent{}, pending: map[string]stopRequest{}}
}

func (a *claudeAgents) tool(block map[string]any, partial bool) bool {
	if block["type"] != "tool_use" || block["name"] != "Agent" && block["name"] != "Task" {
		return false
	}
	id := str(block["id"])
	input := obj(block["input"])
	fields := map[string]any{"title": input["description"], "prompt": input["prompt"], "model": input["model"]}
	if bg, ok := input["run_in_background"].(bool); ok {
		fields["background"] = bg
	} else if _, present := input["run_in_background"]; !present && !partial && str(input["prompt"]) != "" {
		fields["background"] = false
	}
	a.start(id, fields)
	return true
}

func (a *claudeAgents) bind(c *subagent, task string) {
	if c.done || task == "" || c.taskID != "" || a.tasks[task] != nil {
		return
	}
	c.taskID = task
	a.tasks[task] = c
	a.send(c, "progress", map[string]any{"canStop": true})
}

// A tool_use only requests background execution. Wait for a native task
// binding before letting it extend the lifetime of the parent process.
func (a *claudeAgents) runningBackground() bool {
	for _, c := range a.tasks {
		if c.background && !c.done {
			return true
		}
	}
	return false
}

func (a *claudeAgents) complete(c *subagent, status, result string) {
	if c.done {
		return
	}
	for key, r := range a.pending {
		if r.id != c.id {
			continue
		}
		var err error
		if status != "cancelled" {
			err = errors.New("subagent ended before stop was confirmed")
		}
		a.acknowledge(key, err)
	}
	a.finish(c, status, result)
}

func (a *claudeAgents) task(msg map[string]any) bool {
	subtype := str(msg["subtype"])
	switch subtype {
	case "task_started", "task_progress", "task_updated", "task_notification":
	default:
		return false
	}
	if kind := str(msg["task_type"]); kind != "" && kind != "local_agent" || msg["subagent_type"] == "main-session" || msg["ambient"] == true {
		return false
	}
	task := str(msg["task_id"])
	id := str(msg["tool_use_id"])
	if parent := str(msg["parent_tool_use_id"]); parent != "" {
		if id != "" && id != parent {
			return true
		}
		id = parent
	}
	run := str(msg["run_id"])
	c := a.tasks[task]
	if c != nil && c.done && subtype == "task_started" && run != "" && c.taskRun != "" && run != c.taskRun {
		// A resumed task reuses its task_id, but has a different run_id.
		delete(a.tasks, task)
		c = nil
	}
	if c != nil && id != "" && id != c.id {
		return false
	}
	if c == nil {
		c = a.byID[id]
	}
	if c == nil {
		if subtype != "task_started" || (msg["task_type"] != "local_agent" && str(msg["subagent_type"]) == "") {
			return false
		}
		if id == "" {
			if task == "" {
				return false
			}
			id = uuid.NewString()
		}
		c = a.start(id, map[string]any{"title": msg["description"], "prompt": msg["prompt"], "model": msg["model"], "background": msg["is_backgrounded"]})
	}
	if c.done || c.taskID != "" && task != "" && c.taskID != task || c.taskRun != "" && run != "" && c.taskRun != run {
		return true
	}
	if run != "" {
		c.taskRun = run
	}
	switch subtype {
	case "task_started", "task_progress":
		if subtype == "task_started" {
			a.start(c.id, map[string]any{"title": msg["description"], "prompt": msg["prompt"], "model": msg["model"], "background": msg["is_backgrounded"]})
		}
		a.bind(c, task)
		if subtype == "task_progress" {
			label := claudeToolLabel(str(msg["last_tool_name"]))
			if label == "" {
				label = "Task progress"
			}
			if n, ok := asInt(obj(msg["usage"])["tool_uses"]); ok && n >= 0 && n <= 1000000 {
				label = fmt.Sprintf("%s · %d tool uses", label, n)
			}
			detail := strings.TrimSpace(str(msg["summary"]))
			if detail == "" {
				detail = strings.TrimSpace(str(msg["description"]))
			}
			if detail != "" {
				if r := []rune(detail); len(r) > 240 {
					detail = string(r[:240]) + "…"
				}
				label = fmt.Sprintf("%s: %s", label, detail)
			}
			a.update(c, "task:"+label, label)
		}
	case "task_updated":
		patch := obj(msg["patch"])
		if patch["is_backgrounded"] == true {
			a.start(c.id, map[string]any{"background": true})
			a.bind(c, task)
		}
		switch patch["status"] {
		case "killed", "stopped":
			a.complete(c, "cancelled", "")
		case "failed":
			a.complete(c, "failed", "")
		case "completed":
			if c.background {
				a.complete(c, "completed", "")
			}
		}
	case "task_notification":
		switch msg["status"] {
		case "completed", "failed":
			a.complete(c, str(msg["status"]), str(msg["result"]))
		case "stopped":
			a.complete(c, "cancelled", "")
		}
	}
	return true
}

// Never expose generated progress descriptions, arbitrary MCP names, thinking,
// tool parameters or child session IDs as UI progress.
func claudeToolLabel(name string) string {
	switch name {
	case "Read", "Write", "Edit", "MultiEdit", "Bash", "Grep", "Glob", "WebSearch", "WebFetch", "Agent", "Task", "TodoWrite", "NotebookEdit", "Skill", "ToolSearch", "AskUserQuestion":
		return name
	case "":
		return ""
	default:
		return "Tool"
	}
}

func (a *claudeAgents) child(id string, msg map[string]any) bool {
	c := a.byID[id]
	if c == nil {
		return false
	}
	if c.done {
		return true
	}
	if agent := str(msg["agent_id"]); agent != "" && (c.taskID != "" && c.taskID != agent || a.tasks[agent] != nil && a.tasks[agent] != c) {
		return true
	}
	start := func(b map[string]any) {
		if b["type"] == "tool_use" {
			label := claudeToolLabel(str(b["name"]))
			a.childTool(c, str(b["id"]), label, "running", claudeChildInput(label, obj(b["input"])))
		}
	}
	switch msg["type"] {
	case "tool_progress":
		tool := str(msg["tool_use_id"])
		name := str(msg["tool_name"])
		if tool == id {
			if name == "Agent" || name == "Task" {
				a.bind(c, str(msg["task_id"]))
			}
			return true
		}
		if tool != "" && len(tool) <= 256 && !c.calls[tool].done {
			if label := claudeToolLabel(name); label != "" {
				if elapsed, ok := asInt(msg["elapsed_time_seconds"]); ok && elapsed >= 0 && elapsed <= 86400 {
					label = fmt.Sprintf("%s · %ds", label, elapsed)
				}
				a.update(c, "tool:"+tool+":"+label, label)
			}
		}
	case "stream_event":
		event := obj(msg["event"])
		if event["type"] == "content_block_start" {
			start(obj(event["content_block"]))
		}
	case "assistant", "user":
		blocks, _ := obj(msg["message"])["content"].([]any)
		for _, v := range blocks {
			b := obj(v)
			if msg["type"] == "assistant" {
				start(b)
				continue
			}
			if b["type"] == "tool_result" {
				status := "completed"
				if b["is_error"] == true {
					status = "failed"
				} else if b["is_error"] != nil && b["is_error"] != false {
					continue
				}
				tool := str(b["tool_use_id"])
				var fields map[string]any
				if call := c.calls[tool]; !call.done && !call.blocked && len(call.preview) > 0 {
					fields = map[string]any{"output": childResultText(b["content"])}
					if call.label == "Bash" && len(blocks) == 1 {
						fields["exitCode"] = obj(msg["tool_use_result"])["exitCode"]
					}
				}
				a.childTool(c, tool, "", status, fields)
			}
		}
	case "result":
		if msg["is_error"] == true || strings.HasPrefix(str(msg["subtype"]), "error") {
			a.complete(c, "failed", "")
		} else if msg["subtype"] == "success" {
			a.complete(c, "completed", str(msg["result"]))
		}
	}
	return true
}

func (a *claudeAgents) receipt(id string, block, result map[string]any) bool {
	c := a.byID[id]
	if c == nil {
		return false
	}
	if c.done {
		return true
	}
	switch {
	case block["is_error"] == true || result["status"] == "failed":
		a.complete(c, "failed", "")
	case result["status"] == "stopped" || result["status"] == "killed":
		a.complete(c, "cancelled", "")
	case result["status"] == "async_launched" || result["isAsync"] == true:
		a.start(c.id, map[string]any{"background": true})
		a.bind(c, str(result["agentId"]))
	case c.background && result["status"] != "completed":
		return true
	default:
		content := result["content"]
		if content == nil {
			content = block["content"]
		}
		text := str(content)
		if blocks, ok := content.([]any); ok {
			var parts []string
			for _, v := range blocks {
				if b := obj(v); b["type"] == "text" {
					parts = append(parts, str(b["text"]))
				}
			}
			text = strings.Join(parts, "\n")
		}
		// CLI transcript renderings can append resume metadata to the answer.
		text, _, _ = strings.Cut(text, "\nagentId:")
		if strings.HasPrefix(text, "agentId:") {
			text = ""
		}
		a.complete(c, "completed", text)
	}
	return true
}
