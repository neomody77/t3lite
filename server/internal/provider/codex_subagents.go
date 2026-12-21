package provider

import (
	"fmt"
	"strings"
)

func (s *codexSession) childThread(thread map[string]any) bool {
	if s.nativeThread == "" || !s.starting {
		return false
	}
	id, parent := str(thread["id"]), str(thread["parentThreadId"])
	spawn := obj(obj(obj(thread["source"])["subAgent"])["thread_spawn"])
	if origin := str(spawn["parent_thread_id"]); origin != "" {
		if parent != "" && origin != parent {
			return false
		}
		parent = origin
	}
	if parent != s.nativeThread || id == "" || id == parent {
		return false
	}
	s.agents.start(id, map[string]any{"title": thread["agentNickname"]})
	return true
}

// Only an item on the current parent can establish a collab relationship.
// A collab tool's own status describes the RPC, not the receiver's turn.
func (s *codexSession) collab(data, item map[string]any) bool {
	if s.nativeThread == "" || data["threadId"] != s.nativeThread || (!s.starting && s.nativeTurn == "") {
		return false
	}
	a := s.agents
	switch item["type"] {
	case "subAgentActivity":
		id := str(item["agentThreadId"])
		if id == "" || id == s.nativeThread {
			return false
		}
		switch item["kind"] {
		case "started", "interacted", "interrupted", "completed":
			c := a.start(id, map[string]any{"model": item["model"]})
			if item["kind"] == "completed" || item["kind"] == "interrupted" {
				a.finish(c, str(item["kind"]), c.answer)
			}
			return true
		}
	case "collabAgentToolCall":
		if sender := str(item["senderThreadId"]); sender != "" && sender != s.nativeThread {
			return false
		}
		switch item["tool"] {
		case "spawnAgent", "sendInput", "resumeAgent", "wait", "closeAgent", "sendMessage", "followupTask", "interruptAgent", "listAgents":
		default:
			return false
		}
		states := obj(item["agentsStates"])
		ids, _ := item["receiverThreadIds"].([]any)
		visit := func(id string) {
			if id == "" || id == s.nativeThread {
				return
			}
			state := obj(states[id])
			if state["status"] == "notFound" && a.byID[id] == nil {
				return
			}
			c := a.start(id, map[string]any{"prompt": item["prompt"], "model": item["model"]})
			switch state["status"] {
			case "completed":
				result := str(state["message"])
				if result == "" {
					result = c.answer
				}
				a.finish(c, "completed", result)
			case "errored", "notFound":
				a.finish(c, "failed", "")
			case "interrupted", "shutdown":
				a.finish(c, "interrupted", "")
			}
		}
		for _, id := range ids {
			visit(str(id))
		}
		if len(ids) == 0 {
			for id := range states {
				visit(id)
			}
		}
		return true
	}
	return false
}

func (a *subagents) codexTool(c *subagent, item map[string]any, started bool) {
	var label string
	switch item["type"] {
	case "commandExecution":
		label = "Shell"
	case "fileChange":
		label = "Edit"
	case "mcpToolCall":
		label = "MCP"
	case "webSearch":
		label = "WebSearch"
	case "dynamicToolCall":
		label = "Tool"
	case "imageView":
		label = "ImageView"
	default:
		return
	}
	status := "running"
	if !started {
		switch item["status"] {
		case "failed", "declined":
			status = "failed"
		case "completed", nil:
			status = "completed"
			if code, ok := asInt(item["exitCode"]); ok && code != 0 || item["success"] == false || item["error"] != nil || obj(item["result"])["isError"] == true {
				status = "failed"
			}
		default:
			return
		}
	}
	id := str(item["id"])
	a.childTool(c, id, label, status, codexChildFields(item, c.calls[id], started))
}

func (a *subagents) codexChild(id, method string, data map[string]any) bool {
	c := a.byID[id]
	if c == nil {
		return false
	}
	turn := obj(data["turn"])
	turnID := str(data["turnId"])
	if nested := str(turn["id"]); nested != "" {
		if turnID != "" && turnID != nested {
			return true
		}
		turnID = nested
	}
	if c.done || c.turnID != "" && turnID != "" && turnID != c.turnID {
		return true
	}
	if c.turnID == "" && turnID != "" {
		c.turnID = turnID
	}
	switch method {
	case "item/commandExecution/outputDelta":
		// Filter only after assembly so credentials split across deltas stay private.
		key := str(data["itemId"])
		if call := c.calls[key]; call.label == "Shell" && !call.done && !call.blocked && len(call.delta) < childScanLimit {
			delta := str(data["delta"])
			if room := childScanLimit - len(call.delta); len(delta) > room {
				delta = strings.Clone(delta[:room])
			}
			call.delta += delta
			c.calls[key] = call
		}
	case "item/mcpToolCall/progress":
		if itemID := str(data["itemId"]); itemID != "" && len(itemID) <= 256 && !c.calls[itemID].done {
			a.update(c, "mcp:"+itemID, "MCP")
		}
	case "turn/plan/updated":
		plan, _ := data["plan"].([]any)
		if len(plan) == 0 || len(plan) > 1000 {
			return true
		}
		completed := 0
		for _, v := range plan {
			switch obj(v)["status"] {
			case "completed":
				completed++
			case "pending", "inProgress":
			default:
				return true
			}
		}
		label := fmt.Sprintf("Plan: %d/%d completed", completed, len(plan))
		a.update(c, label, label)
	case "item/started", "item/completed":
		item := obj(data["item"])
		a.codexTool(c, item, method == "item/started")
		if item["type"] == "agentMessage" && method == "item/completed" && item["phase"] == "final_answer" {
			c.answer = str(item["text"])
		}
	case "turn/completed":
		items, _ := turn["items"].([]any)
		for _, v := range items {
			item := obj(v)
			if item["status"] != nil {
				a.codexTool(c, item, false)
			}
			if item["type"] == "agentMessage" && item["phase"] == "final_answer" && str(item["text"]) != "" {
				c.answer = str(item["text"])
			}
		}
		switch turn["status"] {
		case "completed", "failed", "interrupted":
			a.finish(c, str(turn["status"]), c.answer)
		}
	case "error":
		if data["willRetry"] == false {
			a.finish(c, "failed", "")
		}
	}
	return true
}
