package provider

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

var (
	acpConvIDPattern = regexp.MustCompile(`(?i)["']?(?:conversation_?id)["']?\s*[:=]\s*["']?([A-Za-z0-9][A-Za-z0-9_-]{7,127})["']?`)
)

type acpSubagents struct {
	*subagents
	byToolID    map[string]*subagent
	byConvID    map[string]*subagent
	bySwarmName map[string]*subagent
	toolText    map[string]*acpBoundedText
	killTools   map[string][]string
}

func newACPSubagents(driver string, emit eventSink) *acpSubagents {
	return &acpSubagents{
		subagents:   newSubagents(driver, emit),
		byToolID:    make(map[string]*subagent),
		byConvID:    make(map[string]*subagent),
		bySwarmName: make(map[string]*subagent),
		toolText:    make(map[string]*acpBoundedText),
		killTools:   make(map[string][]string),
	}
}

func acpToolIdentifier(update map[string]any) string {
	meta := obj(update["_meta"])
	for _, raw := range []any{
		update["name"],
		update["toolName"],
		meta["toolName"],
		meta["name"],
		update["title"],
	} {
		s := strings.TrimSpace(str(raw))
		if s == "" {
			continue
		}
		lower := strings.ToLower(s)
		lower = strings.TrimPrefix(lower, "default_api:")
		lower = strings.TrimPrefix(lower, "functions.")
		if idx := strings.IndexAny(lower, " \t\n("); idx > 0 {
			lower = lower[:idx]
		}
		if lower != "" {
			return lower
		}
	}
	return ""
}

func acpFirstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(str(m[k])); v != "" {
			return v
		}
	}
	return ""
}

func acpExtractConvID(raw any, fallbackText string) string {
	if m := obj(raw); m != nil {
		if id := acpFirstString(m, "conversationId", "conversation_id"); id != "" {
			return id
		}
	}
	if s, ok := raw.(string); ok {
		if match := acpConvIDPattern.FindStringSubmatch(s); len(match) == 2 {
			return match[1]
		}
	} else if raw != nil {
		if encoded, err := json.Marshal(raw); err == nil {
			if match := acpConvIDPattern.FindStringSubmatch(string(encoded)); len(match) == 2 {
				return match[1]
			}
		}
	}
	if fallbackText != "" {
		if match := acpConvIDPattern.FindStringSubmatch(fallbackText); len(match) == 2 {
			return match[1]
		}
	}
	return ""
}

func acpSubagentFields(update map[string]any, rawInput map[string]any) map[string]any {
	title := acpFirstString(rawInput, "Role", "role", "TypeName", "typeName", "title")
	if title == "" {
		title = strings.TrimSpace(str(update["title"]))
	}
	prompt := acpFirstString(rawInput, "Prompt", "prompt", "task")
	model := acpFirstString(rawInput, "Model", "model")
	if strings.EqualFold(model, "inherit") {
		model = ""
	}
	fields := map[string]any{
		"title":      title,
		"prompt":     prompt,
		"model":      model,
		"background": true,
	}
	return fields
}

func acpChildToolPreview(update map[string]any) map[string]any {
	preview := map[string]any{}
	if in := obj(update["rawInput"]); in != nil {
		if fp := acpFirstString(in, "Path", "path", "filePath", "file_path"); fp != "" {
			preview["filePath"] = fp
		}
		if cmd := acpFirstString(in, "CommandLine", "command", "cmd"); cmd != "" {
			preview["command"] = cmd
		}
		if pat := acpFirstString(in, "Query", "pattern", "query"); pat != "" {
			preview["pattern"] = pat
		}
	}
	if out := acpToolContentText(update["content"]); out != "" {
		preview["output"] = out
	} else if rawOut := update["rawOutput"]; rawOut != nil {
		if s, ok := rawOut.(string); ok && s != "" {
			preview["output"] = s
		} else if encoded, err := json.Marshal(rawOut); err == nil && len(encoded) > 0 {
			preview["output"] = string(encoded)
		}
	}
	return preview
}

func acpIsSubagentLaunch(toolName string, rawInput map[string]any) bool {
	if toolName == "invoke_subagent" {
		return true
	}
	if rawInput != nil && strings.Contains(toolName, "subagent") {
		hasPrompt := acpFirstString(rawInput, "Prompt", "prompt", "task") != ""
		hasRoleOrType := acpFirstString(rawInput, "Role", "role", "TypeName", "typeName") != ""
		return hasPrompt && hasRoleOrType
	}
	return false
}

func (a *acpSubagents) findParent(update map[string]any) *subagent {
	meta := obj(update["_meta"])
	for _, key := range []string{"parentToolCallId", "parent_tool_call_id"} {
		if id := acpFirstString(update, key); id != "" {
			if c := a.byToolID[id]; c != nil {
				return c
			}
		}
		if id := acpFirstString(meta, key); id != "" {
			if c := a.byToolID[id]; c != nil {
				return c
			}
		}
	}
	for _, key := range []string{"parentConversationId", "parent_conversation_id"} {
		if id := acpFirstString(update, key); id != "" {
			if c := a.byConvID[id]; c != nil {
				return c
			}
		}
		if id := acpFirstString(meta, key); id != "" {
			if c := a.byConvID[id]; c != nil {
				return c
			}
		}
	}
	return nil
}

func acpMapChildToolStatus(rawStatus string) string {
	switch strings.ToLower(strings.TrimSpace(rawStatus)) {
	case "completed":
		return "completed"
	case "failed", "error":
		return "failed"
	case "cancelled", "interrupted":
		return "failed"
	default:
		return "running"
	}
}

func acpExtractResultText(rawOutput any, buf *acpBoundedText) string {
	if rawOutput != nil {
		switch v := rawOutput.(type) {
		case string:
			if strings.TrimSpace(v) != "" {
				return v
			}
		case map[string]any:
			for _, key := range []string{"result", "output", "message", "summary", "text"} {
				if s := strings.TrimSpace(str(v[key])); s != "" {
					return s
				}
			}
			if encoded, err := json.Marshal(v); err == nil {
				return string(encoded)
			}
		default:
			if encoded, err := json.Marshal(v); err == nil {
				return string(encoded)
			}
		}
	}
	if buf != nil {
		return buf.String()
	}
	return ""
}

func acpExtractStringSlice(raw any) []string {
	slice, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(slice))
	for _, item := range slice {
		if s := strings.TrimSpace(str(item)); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func (a *acpSubagents) handleToolUpdate(update map[string]any) bool {
	toolID := str(update["toolCallId"])
	if toolID == "" {
		return false
	}
	if parent := a.findParent(update); parent != nil && parent.id != toolID {
		label := acpFirstString(update, "title", "name", "toolName", "kind")
		a.childTool(parent, toolID, label, acpMapChildToolStatus(str(update["status"])), acpChildToolPreview(update))
		return true
	}

	rawInput := obj(update["rawInput"])
	toolName := acpToolIdentifier(update)
	c := a.byToolID[toolID]

	if c == nil && acpIsSubagentLaunch(toolName, rawInput) {
		c = a.start(toolID, acpSubagentFields(update, rawInput))
		a.byToolID[toolID] = c
		a.toolText[toolID] = &acpBoundedText{}
	}

	if c != nil {
		a.start(toolID, acpSubagentFields(update, rawInput))
		buf := a.toolText[toolID]
		if buf == nil {
			buf = &acpBoundedText{}
			a.toolText[toolID] = buf
		}
		if chunk := acpToolContentText(update["content"]); chunk != "" {
			if delta := buf.append(chunk); delta != "" {
				firstLine := strings.TrimSpace(strings.SplitN(delta, "\n", 2)[0])
				if firstLine != "" {
					a.update(c, "out:"+toolID+":"+firstLine, firstLine)
				}
			}
		}
		if convID := acpExtractConvID(update["rawOutput"], buf.String()); convID != "" {
			a.byConvID[convID] = c
		}
		status := strings.ToLower(str(update["status"]))
		if status == "completed" || status == "failed" || status == "cancelled" || status == "error" {
			result := acpExtractResultText(update["rawOutput"], buf)
			delete(a.toolText, toolID)
			switch status {
			case "completed":
				a.finish(c, "completed", result)
			case "cancelled":
				a.finish(c, "cancelled", result)
			default:
				a.finish(c, "failed", result)
			}
		}
		return true
	}

	if toolName == "send_message" && rawInput != nil {
		recipient := acpFirstString(rawInput, "Recipient", "recipient")
		if target := a.byConvID[recipient]; target != nil && !target.done {
			msg := acpFirstString(rawInput, "Message", "message")
			label := "Sent follow-up message"
			if msg != "" {
				first := strings.TrimSpace(strings.SplitN(msg, "\n", 2)[0])
				if len(first) > 96 {
					first = first[:96] + "…"
				}
				label = "Message: " + first
			}
			a.update(target, "msg:"+toolID, label)
		}
		return false
	}

	if toolName == "swarm" && rawInput != nil {
		return a.handleSwarmTool(toolID, rawInput, update)
	}

	if toolName == "manage_subagents" {
		if rawInput != nil {
			action := strings.ToLower(acpFirstString(rawInput, "Action", "action"))
			switch action {
			case "kill_all":
				a.killTools[toolID] = []string{"*"}
			case "kill":
				ids := acpExtractStringSlice(rawInput["ConversationIds"])
				if len(ids) == 0 {
					ids = acpExtractStringSlice(rawInput["conversationIds"])
				}
				if len(ids) > 0 {
					a.killTools[toolID] = ids
				}
			}
		}
		status := strings.ToLower(str(update["status"]))
		if targets, ok := a.killTools[toolID]; ok {
			if status == "completed" {
				delete(a.killTools, toolID)
				if len(targets) == 1 && targets[0] == "*" {
					for _, sub := range a.byID {
						a.finish(sub, "cancelled", "")
					}
				} else {
					for _, id := range targets {
						if sub := a.byConvID[id]; sub != nil {
							a.finish(sub, "cancelled", "")
						}
					}
				}
			} else if status == "failed" || status == "cancelled" || status == "error" {
				delete(a.killTools, toolID)
			}
		}
		return false
	}

	return false
}

func (a *acpSubagents) handleSwarmTool(toolID string, rawInput map[string]any, update map[string]any) bool {
	action := strings.ToLower(acpFirstString(rawInput, "action", "Action"))
	status := strings.ToLower(str(update["status"]))
	name := acpFirstString(rawInput, "name", "Name")
	model := acpFirstString(rawInput, "model", "Model")
	brief := acpFirstString(rawInput, "brief", "Brief")

	switch action {
	case "add":
		if name == "" {
			return false
		}
		tasks := acpExtractStringSlice(rawInput["tasks"])
		count := 1
		if len(tasks) > 0 {
			count = len(tasks)
		} else if n, ok := asInt(rawInput["n"]); ok && n > 1 && n <= 32 {
			count = n
		}
		for i := 0; i < count; i++ {
			workerName := name
			if count > 1 {
				workerName = fmt.Sprintf("%s-%d", name, i+1)
			}
			workerPrompt := brief
			if i < len(tasks) && tasks[i] != "" {
				if workerPrompt != "" {
					workerPrompt = tasks[i] + "\n\n" + workerPrompt
				} else {
					workerPrompt = tasks[i]
				}
			}
			id := "swarm:" + workerName
			fields := map[string]any{
				"title":      workerName,
				"prompt":     workerPrompt,
				"model":      model,
				"background": true,
			}
			c := a.start(id, fields)
			a.bySwarmName[workerName] = c
		}
		if status == "failed" || status == "error" || status == "cancelled" {
			for i := 0; i < count; i++ {
				workerName := name
				if count > 1 {
					workerName = fmt.Sprintf("%s-%d", name, i+1)
				}
				if c := a.bySwarmName[workerName]; c != nil {
					a.finish(c, "failed", acpExtractResultText(update["rawOutput"], nil))
				}
			}
		}
		return true
	case "model":
		if name == "" || model == "" {
			return false
		}
		if c := a.bySwarmName[name]; c != nil && !c.done {
			a.start(c.id, map[string]any{"model": model})
			a.update(c, "model:"+toolID, "Switched model to "+model)
			return true
		}
		return false
	case "kill":
		if name == "" {
			return false
		}
		if status == "completed" {
			if c := a.bySwarmName[name]; c != nil {
				a.finish(c, "cancelled", "")
			}
		}
		return true
	default:
		return false
	}
}
