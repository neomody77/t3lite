package provider

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

func (m *Manager) runClaude(ctx context.Context, req Request, cfg instanceConfig, run *activeRun, emit eventSink) (err error) {
	req, selectionArgs, err := compileClaudeSelection(req, cfg)
	if err != nil {
		return err
	}
	permission, err := claudePermission(req, cfg)
	if err != nil {
		return err
	}
	content, err := m.claudeInput(req)
	if err != nil {
		return err
	}
	args := append([]string{}, cfg.args...)
	args = append(args, selectionArgs...)
	args = append(args, "--print", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose", "--include-partial-messages", "--permission-prompt-tool", "stdio")
	if model := modelID(req.Model); model != "" {
		args = append(args, "--model", model)
	}
	if req.ResumeID != "" {
		args = append(args, "--resume", req.ResumeID)
	}
	args = append(args, "--permission-mode", permission)
	if inst := strings.TrimSpace(req.HostInstructions); inst != "" {
		args = append(args, "--append-system-prompt", inst)
	}
	if len(req.MCPServers) > 0 {
		mcpConfigPath, cleanupMCP, mcpErr := writeClaudeMCPConfig(req.MCPServers)
		if mcpErr != nil {
			return mcpErr
		}
		defer cleanupMCP()
		args = append(args, "--mcp-config", mcpConfigPath)
	}
	for _, key := range []string{"effort", "maxBudgetUsd", "maxTurns"} {
		if value, ok := req.Options[key]; ok {
			flag := map[string]string{"effort": "--effort", "maxBudgetUsd": "--max-budget-usd", "maxTurns": "--max-turns"}[key]
			args = append(args, flag, fmt.Sprint(value))
		}
	}
	p, err := startProcess(ctx, cfg, req.Cwd, args)
	if err != nil {
		return err
	}
	agents := newClaudeAgents(emit)
	transcripts := newClaudeChildTranscripts(ctx, cfg.env, req.Cwd, req.ResumeID)
	defer transcripts.cancel()
	defer func() {
		p.close()
		if agents.written != nil {
			<-agents.written
		}
	}()
	defer agents.settle()
	defer func() {
		if ctx.Err() != nil {
			p.cancelProcess()
		}
	}()
	p.setInterrupt(map[string]any{"type": "control_request", "request_id": "t3lite-interrupt", "request": map[string]any{"subtype": "interrupt"}})
	tools := map[string]map[string]any{}
	knownTools := map[string]bool{}
	toolBlocks := map[string]string{}
	streamed := map[string]map[string]bool{}
	currentMessage := ""
	nativeSession := ""
	started := false
	steering := &run.steering
	promptID := uuid.NewString()
	var held map[string]any
	var heldTimeout <-chan time.Time
	var waitingForChildren bool
	complete := func(result map[string]any) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		agents.settle()
		settleTools(tools, nil, emit)
		emit("turn.completed", result)
		return nil
	}
	var replyWait claudeReplyWait
	defer func() { settleTools(tools, err, emit) }()
	announce := func(id string) {
		if id != "" && nativeSession != id {
			nativeSession = id
			emit("session.started", map[string]any{"resumeId": id, "nativeThreadId": id})
		}
	}
	startTurn := func() {
		if !started {
			started = true
			replyWait = claudeReplyWait{}
			emit("turn.started", map[string]any{"nativeThreadId": nativeSession})
		}
	}
	startTool := func(block map[string]any, partial bool) {
		id := str(block["id"])
		if id == "" {
			return
		}
		if agents.tool(block, partial) {
			if !partial {
				transcripts.launch(block)
			}
			return
		}
		if knownTools[id] {
			return
		}
		knownTools[id] = true
		item := cloneMap(block)
		item["itemId"] = id
		item["toolName"] = str(block["name"])
		tools[id] = item
		emit("tool.started", item)
	}
	if err = p.write(map[string]any{"type": "user", "uuid": promptID, "message": map[string]any{"role": "user", "content": content}, "parent_tool_use_id": nil, "session_id": req.ResumeID}); err != nil {
		return err
	}
	for {
		if held != nil && heldTimeout == nil {
			switch {
			case len(steering.pending) != 0:
				// A hook may drop a follow-up without producing its own result.
				heldTimeout = time.After(15 * time.Second)
			case agents.runningBackground():
				waitingForChildren = true
			case waitingForChildren:
				// Claude may automatically start a new reply on task notification.
				// Bound only the idle gap, never a running child or a streaming reply.
				heldTimeout = time.After(2 * time.Second)
			default:
				return complete(held)
			}
		}
		stops := run.stops
		if agents.written != nil || steering.written != nil {
			stops = nil
		}
		var frame processFrame
		var ok bool
		select {
		case <-ctx.Done():
			return ctx.Err()
		case r := <-stops:
			agents.stop(p, r)
			continue
		case writeErr := <-agents.written:
			agents.written = nil
			if writeErr != nil {
				agents.acknowledge(agents.writingID, writeErr)
			}
			continue
		case <-replyWait.deadline:
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return replyWait.failure("timeout", req.ResumeID != "")
		case <-heldTimeout:
			for id := range steering.pending {
				steering.finish(id, ErrSteerUnconfirmed)
			}
			heldTimeout, waitingForChildren = nil, false
			continue
		case <-steering.cancelled:
			steering.pruneCancelled()
			if len(steering.pending) == 0 {
				heldTimeout = nil
			}
			continue
		case writeErr := <-steering.written:
			steering.wrote(writeErr)
			if writeErr != nil && len(steering.pending) == 0 {
				heldTimeout = nil
			}
			continue
		case r := <-steering.inbox():
			heldTimeout = nil
			steering.send(p, r, map[string]any{"type": "user", "uuid": r.id, "message": map[string]any{"role": "user", "content": r.input}, "parent_tool_use_id": nil, "session_id": nativeSession})
			continue
		case reply := <-run.responses:
			if err = p.write(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": reply.id, "response": reply.result}}); err != nil {
				return err
			}
			continue
		case batch := <-transcripts.batches:
			batch.apply(agents, nativeSession)
			continue
		case frame, ok = <-p.frames:
			if !ok {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if replyWait.deadline != nil {
					return replyWait.failure("stdout_closed", req.ResumeID != "")
				}
				if held != nil {
					// A clean CLI exit makes any further notifications impossible.
					select {
					case <-p.done:
						if p.waitErr == nil {
							return complete(held)
						}
					case <-ctx.Done():
						return ctx.Err()
					case <-time.After(2 * time.Second):
					}
				}
				return p.exitError(ctx)
			}
			if frame.err != nil {
				return fmt.Errorf("invalid Claude stream-json: %w", frame.err)
			}
		}
		msg := frame.data
		kind := str(msg["type"])
		// Child assistant messages must not become the parent's visible answer/terminal.
		if kind == "control_response" {
			agents.control(msg)
			continue
		}
		if kind == "system" && agents.task(msg) {
			transcripts.task(agents, nativeSession, msg)
			continue
		}
		parent := str(msg["parent_tool_use_id"])
		if kind == "tool_progress" && parent == "" && agents.child(str(msg["tool_use_id"]), msg) {
			continue
		}
		if parent == "" && (kind == "assistant" || kind == "stream_event" || kind == "user" || kind == "result" || kind == "tool_progress") && str(msg["agent_id"]) != "" {
			if c := agents.tasks[str(msg["agent_id"])]; c != nil {
				agents.child(c.id, msg)
			}
			continue
		}
		if parent != "" && kind != "control_request" {
			if agents.child(parent, msg) {
				continue
			}
			emit("provider.child_event", msg)
			continue
		}
		// A delayed frame explicitly tied to an old prompt must not cancel
		// the grace period. Leave merged/steered answers to their own matcher.
		if replyWait.deadline != nil && (kind == "assistant" || kind == "stream_event") &&
			len(steering.pending) == 0 && (str(msg["user_message_uuid"]) != "" || len(claudePromptIDs(msg)) > 0) && !claudeAccepted(msg, promptID) {
			continue
		}
		if parent == "" {
			if kind == "system" && msg["subtype"] == "init" {
				transcripts.init(str(msg["session_id"]))
			}
			// A terminal frame alone must not redirect future resumes to an old session.
			if kind != "result" || started {
				announce(str(msg["session_id"]))
			}
		}
		// One reply can cover multiple merged inputs. A result for a subset
		// must not terminate the stream while other inputs await their reply.
		matched := false
		for id := range steering.pending {
			if !claudeAccepted(msg, id) {
				continue
			}
			matched = true
			var replyErr error
			if kind == "result" && (msg["is_error"] == true || msg["subtype"] != "success" || msg["num_turns"] == float64(0)) {
				replyErr = errors.New("Claude did not complete the message")
			}
			steering.finish(id, replyErr)
		}
		if held != nil && kind != "result" && (matched || claudeReplyStarted(msg)) {
			held, heldTimeout, waitingForChildren = nil, nil, false
		}
		switch kind {
		case "system":
			emit("provider.notification", msg)
		case "control_request":
			data := cloneMap(obj(msg["request"]))
			if parent := str(msg["parent_tool_use_id"]); parent != "" {
				data["parentToolUseId"] = parent
			}
			data["requestId"] = str(msg["request_id"])
			subtype := str(data["subtype"])
			if subtype != "can_use_tool" {
				if err = p.write(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "error", "request_id": msg["request_id"], "error": "unsupported provider control request: " + subtype}}); err != nil {
					return err
				}
				continue
			}
			event := "approval.requested"
			if str(data["tool_name"]) == "AskUserQuestion" {
				event = "question.requested"
			}
			emit(event, data)
		case "stream_event":
			event := obj(msg["event"])
			switch str(event["type"]) {
			case "message_start":
				currentMessage = str(obj(event["message"])["id"])
				startTurn()
			case "content_block_start":
				block := obj(event["content_block"])
				if str(block["type"]) == "tool_use" || str(block["type"]) == "server_tool_use" {
					startTool(block, true)
					toolBlocks[fmt.Sprint(event["index"])] = str(block["id"])
				}
			case "content_block_delta":
				startTurn()
				delta := obj(event["delta"])
				typ := str(delta["type"])
				if typ == "text_delta" || typ == "thinking_delta" {
					text := str(delta["text"])
					output := "text.delta"
					if typ == "thinking_delta" {
						text = str(delta["thinking"])
						output = "reasoning.delta"
					}
					if streamed[currentMessage] == nil {
						streamed[currentMessage] = map[string]bool{}
					}
					streamed[currentMessage][output] = true
					emit(output, map[string]any{"delta": text, "messageId": currentMessage})
				} else if typ == "input_json_delta" {
					if id := toolBlocks[fmt.Sprint(event["index"])]; id != "" && agents.byID[id] == nil {
						emit("tool.delta", map[string]any{"itemId": id, "delta": str(delta["partial_json"])})
					}
				}
			case "message_delta":
				if usage := obj(event["usage"]); usage != nil {
					emit("usage", usage)
				}
			}
		case "assistant":
			startTurn()
			message := obj(msg["message"])
			id := str(message["id"])
			if providerErr := str(msg["error"]); providerErr != "" {
				return fmt.Errorf("Claude: %s", providerErr)
			}
			content, _ := message["content"].([]any)
			for _, value := range content {
				block := obj(value)
				switch str(block["type"]) {
				case "text", "thinking":
					output, key := "text.delta", "text"
					if str(block["type"]) == "thinking" {
						output, key = "reasoning.delta", "thinking"
					}
					if !streamed[id][output] {
						emit(output, map[string]any{"delta": str(block[key]), "messageId": id})
					}
				case "tool_use", "server_tool_use":
					startTool(block, false)
				}
			}
			if usage := obj(message["usage"]); usage != nil {
				emit("usage", usage)
			}
		case "user":
			content, _ := obj(msg["message"])["content"].([]any)
			for _, value := range content {
				block := obj(value)
				if str(block["type"]) != "tool_result" {
					continue
				}
				id := str(block["tool_use_id"])
				var result map[string]any
				if len(content) == 1 {
					result = obj(msg["tool_use_result"])
				}
				if agents.receipt(id, block, result) {
					continue
				}
				item := cloneMap(tools[id])
				item["itemId"] = id
				item["result"] = block["content"]
				item["status"] = "completed"
				if block["is_error"] == true {
					item["status"] = "failed"
				}
				delete(tools, id)
				emit("tool.completed", item)
			}
		case "result":
			// On resume, an explicitly unrelated result cannot confirm the new input.
			if !started {
				current := claudeAccepted(msg, promptID)
				if !current && (str(msg["user_message_uuid"]) != "" || len(claudePromptIDs(msg)) > 0) {
					replyWait.begin()
					replyWait.unrelated++
					continue
				}
				if msg["subtype"] == "success" && msg["is_error"] != true && strings.TrimSpace(str(msg["result"])) == "" {
					replyWait.observeEmpty(msg, current)
					continue
				}
			}
			if usage := obj(msg["usage"]); usage != nil {
				emit("usage", usage)
			}
			if msg["is_error"] == true || str(msg["subtype"]) != "success" {
				detail := str(msg["result"])
				if detail == "" {
					detail = fmt.Sprint(msg["errors"])
				}
				return fmt.Errorf("Claude %s: %s", str(msg["subtype"]), detail)
			}
			if !started {
				text := str(msg["result"])
				announce(str(msg["session_id"]))
				startTurn()
				emit("text.delta", map[string]any{"delta": text})
			}
			if held != nil && str(msg["result"]) != "" && str(msg["result"]) != str(held["result"]) {
				// No assistant frame preceded this result-only follow-up.
				emit("text.delta", map[string]any{"delta": str(msg["result"])})
			}
			held, heldTimeout, waitingForChildren = msg, nil, false
		case "error":
			return errors.New("Claude: " + formatProtocolError(msg))
		case "rate_limit_event":
			emit("provider.warning", msg)
		default:
			if strings.HasPrefix(kind, "tool_") {
				emit("provider.notification", msg)
			}
		}
	}
}

func claudeReplyStarted(msg map[string]any) bool {
	switch msg["type"] {
	case "assistant", "thinking_tokens":
		return true
	case "stream_event":
		switch obj(msg["event"])["type"] {
		case "message_start", "content_block_start", "content_block_delta":
			return true
		}
	case "control_request":
		return str(msg["parent_tool_use_id"]) == "" && obj(msg["request"])["subtype"] == "can_use_tool"
	}
	return false
}

func claudePromptIDs(msg map[string]any) []any {
	ids, _ := msg["user_message_uuids"].([]any)
	return ids
}

func claudeAccepted(msg map[string]any, id string) bool {
	// Only documented reply frames correlate an input with an answer. A stdin
	// replay acknowledges receipt, not that the running turn picked it up.
	switch msg["type"] {
	case "assistant", "stream_event", "result", "thinking_tokens":
	default:
		return false
	}
	if msg["user_message_uuid"] == id {
		return true
	}
	for _, value := range claudePromptIDs(msg) {
		if value == id {
			return true
		}
	}
	return false
}
