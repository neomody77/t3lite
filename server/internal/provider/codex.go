package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

const maxCodexConsecutiveRetries = 5

type eventSink func(string, map[string]any)
type codexSession struct {
	agents                   *subagents
	ctx                      context.Context
	p                        *cliProcess
	run                      *activeRun
	emit                     eventSink
	seq                      int
	retryErrors              int
	nativeThread, nativeTurn string
	starting, completed      bool
	terminalErr              error
	requests                 map[string]any
	tools                    map[string]map[string]any
	streamedMessages         map[string]bool
}

var errForkUnavailable = errors.New("Codex could not confirm fork boundary")

func (m *Manager) runCodex(ctx context.Context, req Request, cfg instanceConfig, run *activeRun, emit eventSink) error {
	if fork := req.Fork; fork != nil && strings.TrimSpace(fork.SessionID) != "" && strings.TrimSpace(fork.TurnID) != "" && fork.NativePrompt != "" {
		native := req
		native.Prompt = fork.NativePrompt
		err := m.runCodexSession(ctx, native, cfg, run, emit)
		if !errors.Is(err, errForkUnavailable) || ctx.Err() != nil {
			return err
		}
	}
	req.Fork = nil
	return m.runCodexSession(ctx, req, cfg, run, emit)
}

// Older app-servers may ignore lastTurnId. Never start a turn on an unverified fork.
func (fork *ForkSource) matchesCodexThread(thread map[string]any) bool {
	id := str(thread["id"])
	turns, _ := thread["turns"].([]any)
	if strings.TrimSpace(id) == "" || id == fork.SessionID || thread["forkedFromId"] != fork.SessionID || len(turns) == 0 {
		return false
	}
	last := obj(turns[len(turns)-1])
	return last["id"] == fork.TurnID && last["status"] == "completed"
}

func (m *Manager) runCodexSession(ctx context.Context, req Request, cfg instanceConfig, run *activeRun, emit eventSink) (err error) {
	policy, err := codexPolicy(req)
	if err != nil {
		return err
	}
	input, err := m.codexInput(req)
	if err != nil {
		return err
	}
	if req.InteractionMode != "" && req.InteractionMode != "default" && req.InteractionMode != "plan" {
		return fmt.Errorf("unsupported interaction mode %q", req.InteractionMode)
	}
	args := append([]string{"app-server", "-c", "thread_unload_delay_secs=0"}, codexMCPConfigArgs(req.MCPServers)...)
	args = append(args, cfg.args...)
	p, err := startProcess(ctx, cfg, req.Cwd, args)
	if err != nil {
		return err
	}
	defer p.close()
	defer func() {
		if ctx.Err() != nil {
			p.cancelProcess()
		}
	}()
	s := &codexSession{ctx: ctx, p: p, run: run, emit: emit, requests: map[string]any{}, tools: map[string]map[string]any{}, streamedMessages: map[string]bool{}}
	s.agents = newSubagents("codex", emit)
	defer s.agents.settle()
	defer func() { settleTools(s.tools, err, emit) }()
	if _, err = s.call("initialize", map[string]any{"clientInfo": map[string]any{"name": "t3lite", "title": "T3lite", "version": "0.1.0"}, "capabilities": map[string]any{"experimentalApi": true}}); err != nil {
		return err
	}
	if err = p.write(map[string]any{"method": "initialized"}); err != nil {
		return err
	}
	params := map[string]any{"cwd": req.Cwd, "approvalPolicy": policy["approvalPolicy"], "approvalsReviewer": policy["approvalsReviewer"]}
	switch str(obj(policy["sandboxPolicy"])["type"]) {
	case "readOnly":
		params["sandbox"] = "read-only"
	case "workspaceWrite":
		params["sandbox"] = "workspace-write"
	case "dangerFullAccess":
		params["sandbox"] = "danger-full-access"
	}
	if model := modelID(req.Model); model != "" {
		params["model"] = model
	}
	for _, key := range []string{"approvalPolicy", "sandbox", "config", "developerInstructions", "baseInstructions"} {
		if value, ok := req.Options[key]; ok {
			params[key] = value
		}
	}
	if inst := strings.TrimSpace(req.HostInstructions); inst != "" {
		if existing, ok := params["developerInstructions"].(string); ok && strings.TrimSpace(existing) != "" {
			params["developerInstructions"] = strings.TrimSpace(existing) + "\n\n" + inst
		} else {
			params["developerInstructions"] = inst
		}
	}
	method := "thread/start"
	if req.Fork != nil {
		method = "thread/fork"
		params["threadId"] = req.Fork.SessionID
		params["lastTurnId"] = req.Fork.TurnID
		params["excludeTurns"] = false
	} else if req.ResumeID != "" {
		method = "thread/resume"
		params["threadId"] = req.ResumeID
	}
	result, err := s.call(method, params)
	if req.Fork != nil && (err != nil || !req.Fork.matchesCodexThread(obj(result["thread"]))) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errForkUnavailable
	}
	if err != nil {
		return err
	}
	s.nativeThread = str(obj(result["thread"])["id"])
	if s.nativeThread == "" {
		return errors.New("Codex did not return a thread id")
	}
	emit("session.started", map[string]any{"resumeId": s.nativeThread, "nativeThreadId": s.nativeThread})
	turn := deepMerge(policy, map[string]any{"threadId": s.nativeThread, "cwd": req.Cwd, "input": input})
	effort := strings.TrimSpace(str(req.Options["effort"]))
	if effort == "" {
		effort = strings.TrimSpace(str(req.Options["reasoningEffort"]))
	}
	if req.InteractionMode != "" {
		model := modelID(req.Model)
		if model == "" {
			model = str(result["model"])
		}
		if model == "" && req.InteractionMode == "plan" {
			return errors.New("Codex plan mode requires a native model selection")
		}
		if model != "" {
			settings := map[string]any{"model": model}
			if effort != "" {
				settings["reasoning_effort"] = effort
			}
			turn["collaborationMode"] = map[string]any{"mode": req.InteractionMode, "settings": settings}
		}
	}
	if model := modelID(req.Model); model != "" {
		turn["model"] = model
	}
	for _, key := range []string{"approvalPolicy", "sandboxPolicy", "effort", "summary", "serviceTier", "collaborationMode", "outputSchema"} {
		if value, ok := req.Options[key]; ok {
			turn[key] = value
		}
	}
	if turn["effort"] == nil && effort != "" {
		turn["effort"] = effort
	}
	s.starting = true
	result, err = s.call("turn/start", turn)
	if err != nil {
		return err
	}
	if id := str(obj(result["turn"])["id"]); id != "" && s.nativeTurn == "" {
		s.nativeTurn = id
		s.setInterrupt()
		emit("turn.started", map[string]any{"nativeTurnId": id, "nativeThreadId": s.nativeThread})
	}
	if s.nativeTurn == "" && !s.completed {
		return errors.New("Codex did not return a turn id")
	}
	for !s.completed {
		msg, readErr := s.read()
		if readErr != nil {
			return readErr
		}
		if err = s.handle(msg); err != nil {
			return err
		}
	}
	return s.terminalErr
}
func (s *codexSession) call(method string, params map[string]any) (map[string]any, error) {
	s.seq++
	id := s.seq
	if err := s.p.write(map[string]any{"id": id, "method": method, "params": params}); err != nil {
		return nil, err
	}
	for {
		msg, err := s.read()
		if err != nil {
			return nil, err
		}
		if msg["method"] == nil && fmt.Sprint(msg["id"]) == strconv.Itoa(id) {
			if e := obj(msg["error"]); e != nil {
				return nil, fmt.Errorf("Codex %s: %s", method, formatProtocolError(e))
			}
			result, ok := msg["result"].(map[string]any)
			if !ok {
				return nil, fmt.Errorf("Codex %s returned no result object", method)
			}
			return result, nil
		}
		// thread/started may carry copied history before the fork boundary is verified.
		if method == "thread/fork" {
			if msg["id"] != nil {
				return nil, errForkUnavailable
			}
			continue
		}
		if err := s.handle(msg); err != nil {
			return nil, err
		}
	}
}
func (s *codexSession) read() (map[string]any, error) {
	for {
		select {
		case <-s.ctx.Done():
			return nil, s.ctx.Err()
		case <-s.run.steering.cancelled:
			s.run.steering.pruneCancelled()
		case writeErr := <-s.run.steering.written:
			s.run.steering.wrote(writeErr)
		case r := <-s.run.steering.inbox():
			s.run.steering.send(s.p, r, map[string]any{"id": r.id, "method": "turn/steer", "params": map[string]any{
				"threadId": s.nativeThread, "expectedTurnId": s.nativeTurn, "input": r.input,
			}})
		case reply := <-s.run.responses:
			id, ok := s.requests[reply.id]
			if !ok {
				continue
			}
			delete(s.requests, reply.id)
			if err := s.p.write(map[string]any{"id": id, "result": reply.result}); err != nil {
				return nil, err
			}
		case frame, ok := <-s.p.frames:
			if !ok {
				return nil, s.p.exitError(s.ctx)
			}
			if frame.err != nil {
				return nil, fmt.Errorf("invalid Codex JSON stream: %w", frame.err)
			}
			msg := frame.data
			id, _ := msg["id"].(string)
			if msg["method"] == nil && s.run.steering.pending[id] != nil {
				var err error
				if failure := obj(msg["error"]); failure != nil {
					err = fmt.Errorf("Codex turn/steer: %s", formatProtocolError(failure))
				} else if str(obj(msg["result"])["turnId"]) != s.nativeTurn {
					err = fmt.Errorf("%w: Codex turn/steer returned an unexpected turnId", ErrSteerUnconfirmed)
				}
				s.run.steering.finish(id, err)
				continue
			}
			return msg, nil
		}
	}
}
func (s *codexSession) handle(msg map[string]any) error {
	method := str(msg["method"])
	if method == "" {
		return nil
	}
	data := cloneMap(obj(msg["params"]))
	if id, ok := msg["id"]; ok {
		requestID := nativeRequestID(id)
		s.requests[requestID] = id
		data["requestId"] = requestID
		data["method"] = method
		kind := "approval.requested"
		if strings.Contains(strings.ToLower(method), "requestuserinput") || strings.Contains(strings.ToLower(method), "elicitation") {
			kind = "question.requested"
		}
		// Unknown native requests are explicitly rejected rather than being auto-approved.
		known := strings.Contains(method, "requestApproval") || kind == "question.requested"
		if !known {
			delete(s.requests, requestID)
			return s.p.write(map[string]any{"id": id, "error": map[string]any{"code": -32601, "message": "unsupported provider request: " + method}})
		}
		s.emit(kind, data)
		return nil
	}
	if method == "thread/started" && s.agents != nil && s.childThread(obj(data["thread"])) {
		return nil
	}
	if thread := str(data["threadId"]); thread != "" && s.nativeThread != "" && thread != s.nativeThread {
		if s.agents != nil && s.agents.codexChild(thread, method, data) {
			return nil
		}
		s.emit("provider.child_event", map[string]any{"method": method, "params": data})
		return nil
	}
	if turn := str(data["turnId"]); turn != "" && s.nativeTurn != "" && turn != s.nativeTurn {
		return nil
	}
	switch method {
	case "turn/started":
		turn := obj(data["turn"])
		id := str(turn["id"])
		if !s.starting || s.nativeTurn != "" && id != s.nativeTurn {
			return nil
		}
		if id == "" {
			return errors.New("Codex turn/started has no turn id")
		}
		if s.nativeTurn == "" {
			s.nativeTurn = id
			s.setInterrupt()
			data["nativeTurnId"] = id
			s.emit("turn.started", data)
		}
	case "item/agentMessage/delta":
		s.retryErrors = 0
		s.streamedMessages[str(data["itemId"])] = true
		s.emit("text.delta", data)
	case "item/reasoning/textDelta", "item/reasoning/summaryTextDelta":
		s.retryErrors = 0
		s.emit("reasoning.delta", data)
	case "item/started", "item/completed":
		s.retryErrors = 0
		item := cloneMap(obj(data["item"]))
		if s.agents != nil && s.collab(data, item) {
			return nil
		}
		kind := str(item["type"])
		id := str(item["id"])
		if kind == "agentMessage" || kind == "plan" {
			item["itemId"] = id
			if kind == "agentMessage" {
				kind = "text"
				if method == "item/completed" {
					if s.streamedMessages[id] && str(item["text"]) == "" {
						delete(item, "text")
					}
					delete(s.streamedMessages, id)
				}
			}
			s.emit(kind+"."+strings.TrimPrefix(method, "item/"), item)
			return nil
		}
		if kind == "reasoning" || kind == "userMessage" {
			return nil
		}
		item["itemId"] = id
		item["nativeThreadId"] = s.nativeThread
		item["nativeTurnId"] = str(data["turnId"])
		if method == "item/started" {
			s.tools[id] = item
			s.emit("tool.started", item)
		} else {
			delete(s.tools, id)
			s.emit("tool.completed", item)
		}
	case "item/commandExecution/outputDelta":
		s.retryErrors = 0
		data["type"] = "commandExecution"
		s.emit("tool.delta", data)
	case "item/fileChange/outputDelta", "item/mcpToolCall/progress":
		s.retryErrors = 0
		s.emit("tool.delta", data)
	case "item/plan/delta":
		s.retryErrors = 0
		s.emit("plan.delta", data)
	case "turn/plan/updated":
		s.emit("plan.updated", data)
	case "thread/tokenUsage/updated":
		s.emit("usage", data)
	case "turn/completed":
		turn := obj(data["turn"])
		id := str(turn["id"])
		if s.nativeTurn == "" || id != s.nativeTurn {
			return nil
		}
		status := str(turn["status"])
		data["nativeTurnId"] = id
		switch status {
		case "completed":
			if s.agents != nil {
				s.agents.settle()
			}
			settleTools(s.tools, nil, s.emit)
			s.emit("turn.completed", data)
		case "interrupted":
			s.terminalErr = context.Canceled
		default:
			s.terminalErr = fmt.Errorf("Codex turn %s: %s", status, formatProtocolError(obj(turn["error"])))
		}
		s.completed = true
	case "error":
		if retry, ok := data["willRetry"].(bool); ok && retry {
			s.retryErrors++
			if s.retryErrors <= maxCodexConsecutiveRetries {
				s.emit("provider.warning", data)
				return nil
			}
			return fmt.Errorf("Codex: %s (exceeded %d consecutive retries)", formatProtocolError(obj(data["error"])), maxCodexConsecutiveRetries)
		}
		return fmt.Errorf("Codex: %s", formatProtocolError(obj(data["error"])))
	default:
		s.emit("provider.notification", map[string]any{"method": method, "params": data})
	}
	return nil
}
func settleTools(tools map[string]map[string]any, err error, emit eventSink) {
	for id, item := range tools {
		item = cloneMap(item)
		item["status"] = "interrupted"
		item["message"] = "provider turn ended without a tool result"
		if err != nil {
			item["error"] = err.Error()
		}
		delete(tools, id)
		emit("tool.completed", item)
	}
}
func (s *codexSession) setInterrupt() {
	s.p.setInterrupt(map[string]any{"id": 1000000000, "method": "turn/interrupt", "params": map[string]any{"threadId": s.nativeThread, "turnId": s.nativeTurn}})
}
func nativeRequestID(id any) string {
	if s, ok := id.(string); ok {
		return s
	}
	b, _ := json.Marshal(id)
	return string(b)
}
func formatProtocolError(data map[string]any) string {
	if message := str(data["message"]); message != "" {
		return message
	}
	if data == nil {
		return "unknown provider error"
	}
	b, _ := json.Marshal(data)
	return string(b)
}
