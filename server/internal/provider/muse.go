package provider

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/google/uuid"
)

type musePending struct {
	id         string
	isQuestion bool
	choices    []string
}

type museSession struct {
	ctx       context.Context
	p         *cliProcess
	run       *activeRun
	emit      eventSink
	runtime   string
	seq       int
	sessionID string
	turnID    string
	items     map[string]string // itemId -> type
	tools     map[string]map[string]any
	pending   map[string]musePending
	messageID string
}

func (s *museSession) nextID() string {
	s.seq++
	return strconv.Itoa(s.seq)
}

func (s *museSession) finishMessage() {
	if s.messageID == "" {
		return
	}
	id := s.messageID
	s.messageID = ""
	if s.emit != nil {
		s.emit("text.completed", map[string]any{"messageId": id})
	}
}

func (s *museSession) sendReply(method string, params map[string]any) error {
	return s.p.write(map[string]any{
		"jsonrpc": "2.0",
		"id":      s.nextID(),
		"method":  method,
		"params":  params,
	})
}

func (s *museSession) call(method string, params map[string]any) (map[string]any, error) {
	id := s.nextID()
	if err := s.p.write(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	}); err != nil {
		return nil, err
	}
	for {
		select {
		case <-s.ctx.Done():
			return nil, s.ctx.Err()
		case frame, ok := <-s.p.frames:
			if !ok {
				return nil, s.p.exitError(s.ctx)
			}
			if frame.err != nil {
				return nil, fmt.Errorf("invalid Muse JSON stream: %w", frame.err)
			}
			msg := frame.data
			if msg["method"] != nil {
				_, _ = s.handleNotification(msg)
				continue
			}
			if fmt.Sprint(msg["id"]) != id {
				continue
			}
			if e := obj(msg["error"]); e != nil {
				return nil, fmt.Errorf("muse %s: %s", method, formatProtocolError(e))
			}
			if res := obj(msg["result"]); res != nil {
				return res, nil
			}
			return map[string]any{}, nil
		}
	}
}

func museApprovalChoices(raw any) []string {
	list, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, entry := range list {
		if s := str(entry); s != "" {
			out = append(out, s)
		} else if m := obj(entry); m != nil {
			if s := str(m["id"]); s != "" {
				out = append(out, s)
			} else if s := str(m["choice"]); s != "" {
				out = append(out, s)
			}
		}
	}
	return out
}

func musePickChoice(available []string, wants ...string) string {
	for _, want := range wants {
		if hasString(available, want) {
			return want
		}
	}
	if len(wants) > 0 {
		return wants[0]
	}
	return "deny"
}

func (s *museSession) handleNotification(msg map[string]any) (done bool, err error) {
	method := str(msg["method"])
	params := obj(msg["params"])
	switch method {
	case "item/started":
		item := obj(params["item"])
		itemID := str(item["id"])
		typ := str(item["type"])
		if itemID != "" && typ != "" {
			s.items[itemID] = typ
		}
		if typ == "toolCall" && s.emit != nil {
			s.finishMessage()
			name := str(item["toolName"])
			if name == "" {
				name = str(item["name"])
			}
			if name == "" {
				name = "tool"
			}
			rec := map[string]any{
				"itemId":         itemID,
				"toolCallId":     itemID,
				"toolName":       name,
				"nativeThreadId": s.sessionID,
				"nativeTurnId":   s.turnID,
			}
			if input := item["input"]; input != nil {
				rec["input"] = input
			}
			s.tools[itemID] = rec
			s.emit("tool.started", cloneMap(rec))
		}
	case "item/updated":
		item := obj(params["item"])
		itemID := str(item["id"])
		typ := str(item["type"])
		if itemID != "" && typ != "" {
			s.items[itemID] = typ
		}
	case "item/delta":
		if s.emit == nil {
			return false, nil
		}
		itemID := str(params["itemId"])
		deltaObj := obj(params["delta"])
		text := str(deltaObj["text"])
		if text == "" {
			text = str(deltaObj["visibleOutput"])
		}
		if text == "" {
			text = str(deltaObj["output"])
		}
		if text == "" {
			text = str(params["text"])
		}
		if text == "" {
			return false, nil
		}
		switch s.items[itemID] {
		case "reasoning":
			s.finishMessage()
			s.emit("reasoning.delta", map[string]any{"delta": text})
		case "toolCall":
			s.emit("tool.delta", map[string]any{"itemId": itemID, "delta": text})
		default:
			if s.messageID == "" {
				s.messageID = "msg:muse:" + uuid.NewString()
			}
			s.emit("text.delta", map[string]any{"messageId": s.messageID, "delta": text})
		}
	case "item/completed":
		item := obj(params["item"])
		itemID := str(item["id"])
		typ := str(item["type"])
		if typ == "" {
			typ = s.items[itemID]
		}
		if typ == "toolCall" && s.emit != nil {
			rec := s.tools[itemID]
			if rec == nil {
				rec = map[string]any{
					"itemId":         itemID,
					"toolCallId":     itemID,
					"toolName":       str(item["toolName"]),
					"nativeThreadId": s.sessionID,
					"nativeTurnId":   s.turnID,
				}
			}
			doneRec := cloneMap(rec)
			status := strings.ToLower(str(item["status"]))
			if status == "failed" || status == "error" {
				doneRec["status"] = "failed"
			} else if status == "cancelled" || status == "interrupted" {
				doneRec["status"] = "interrupted"
			} else {
				doneRec["status"] = "completed"
			}
			if outVal := item["output"]; outVal != nil {
				doneRec["result"] = outVal
			} else if outVal := item["result"]; outVal != nil {
				doneRec["result"] = outVal
			}
			delete(s.tools, itemID)
			s.emit("tool.completed", doneRec)
		} else if typ == "agentMessage" {
			s.finishMessage()
		}
	case "approval/requested":
		approvalID := str(params["approvalId"])
		if approvalID == "" {
			approvalID = str(params["id"])
		}
		if approvalID == "" {
			return false, nil
		}
		choices := museApprovalChoices(params["availableChoices"])
		if s.runtime == "full-access" {
			choice := musePickChoice(choices, "allowOnce", "allowSession", "allowAll", "allow")
			_ = s.sendReply("approval/decide", map[string]any{
				"commandId":  uuid.NewString(),
				"sessionId":  s.sessionID,
				"approvalId": approvalID,
				"choice":     choice,
			})
			return false, nil
		}
		if s.run == nil || s.emit == nil {
			_ = s.sendReply("approval/decide", map[string]any{
				"commandId":  uuid.NewString(),
				"sessionId":  s.sessionID,
				"approvalId": approvalID,
				"choice":     musePickChoice(choices, "deny", "reject", "cancel"),
			})
			return false, nil
		}
		s.pending[approvalID] = musePending{id: approvalID, choices: choices}
		title := str(params["title"])
		if title == "" {
			title = str(params["toolName"])
		}
		if title == "" {
			title = "Permission request"
		}
		payload := cloneMap(params)
		payload["requestId"] = approvalID
		payload["toolName"] = title
		payload["title"] = title
		s.emit("approval.requested", payload)
	case "userInput/requested":
		reqID := str(params["requestId"])
		if reqID == "" {
			reqID = str(params["id"])
		}
		if reqID == "" || s.run == nil || s.emit == nil {
			return false, nil
		}
		s.pending[reqID] = musePending{id: reqID, isQuestion: true}
		payload := cloneMap(params)
		payload["requestId"] = reqID
		s.emit("question.requested", payload)
	case "session/tokenUsage", "session/contextUsage":
		if s.emit != nil {
			s.emit("usage", cloneMap(params))
		}
	case "turn/completed":
		status := strings.ToLower(str(params["status"]))
		if status == "cancelled" || status == "interrupted" {
			return true, context.Canceled
		}
		if status == "failed" || status == "error" {
			msgText := str(obj(params["error"])["message"])
			if msgText == "" {
				msgText = str(params["message"])
			}
			if msgText == "" {
				msgText = "muse turn failed"
			}
			return true, errors.New(msgText)
		}
		return true, nil
	}
	return false, nil
}

func (m *Manager) runMuse(ctx context.Context, req Request, cfg instanceConfig, run *activeRun, emit eventSink) (err error) {
	mode, err := runtimeMode(req.RuntimeMode)
	if err != nil {
		return err
	}
	cwd := req.Cwd
	if cwd == "" {
		cwd = m.config.BaseDir
	}
	args := []string{"serve", "--trust-workspace"}
	if mode == "full-access" {
		args = append(args, "--disable-sandbox")
	}
	args = append(args, cfg.args...)
	p, err := startProcess(ctx, cfg, cwd, args)
	if err != nil {
		return err
	}
	defer p.close()
	defer func() {
		if ctx.Err() != nil {
			p.cancelProcess()
		}
	}()

	s := &museSession{
		ctx:     ctx,
		p:       p,
		run:     run,
		emit:    emit,
		runtime: mode,
		items:   map[string]string{},
		tools:   map[string]map[string]any{},
		pending: map[string]musePending{},
	}
	defer func() {
		s.finishMessage()
		settleTools(s.tools, err, emit)
	}()

	if _, err = s.call("initialize", map[string]any{
		"clientInfo": map[string]any{"name": "t3_code", "title": "T3Lite", "version": "1"},
		"capabilities": map[string]any{
			"requestedCapabilities": []any{"sessionMcp"},
		},
	}); err != nil {
		return err
	}

	approvalMode := "promptUnmatched"
	permissionProfile := ":ask-me"
	if mode == "full-access" {
		approvalMode = "allowAll"
		permissionProfile = ":unrestricted"
	}
	model := modelID(req.Model)

	resumed := false
	if req.ResumeID != "" {
		res, rErr := s.call("session/resume", map[string]any{
			"commandId":         uuid.NewString(),
			"sessionId":         req.ResumeID,
			"excludeItems":      true,
			"permissionProfile": permissionProfile,
		})
		if rErr == nil {
			s.sessionID = str(res["sessionId"])
			if s.sessionID == "" {
				s.sessionID = str(obj(res["session"])["id"])
			}
			if s.sessionID == "" {
				s.sessionID = req.ResumeID
			}
			resumed = true
		} else if !isACPSessionMissingError(rErr) {
			return rErr
		}
	}
	if !resumed {
		startParams := map[string]any{
			"commandId":         uuid.NewString(),
			"workspaceRoot":     cwd,
			"providerId":        "meta",
			"approvalMode":      approvalMode,
			"permissionProfile": permissionProfile,
		}
		if model != "" {
			startParams["modelId"] = model
		}
		res, sErr := s.call("session/start", startParams)
		if sErr != nil {
			return sErr
		}
		s.sessionID = str(res["sessionId"])
		if s.sessionID == "" {
			s.sessionID = str(obj(res["session"])["id"])
		}
		if s.sessionID == "" {
			return errors.New("muse did not return a sessionId")
		}
	} else {
		_, _ = s.call("session/setApprovalMode", map[string]any{
			"commandId":    uuid.NewString(),
			"sessionId":    s.sessionID,
			"approvalMode": approvalMode,
		})
		if model != "" {
			_, _ = s.call("session/setModel", map[string]any{
				"commandId":  uuid.NewString(),
				"sessionId":  s.sessionID,
				"modelId":    model,
				"providerId": "meta",
			})
		}
	}

	emit("session.started", map[string]any{
		"resumeId":       s.sessionID,
		"nativeThreadId": s.sessionID,
	})

	if strings.TrimSpace(req.Prompt) == "/compact" {
		if _, err = s.call("session/compact", map[string]any{
			"commandId": uuid.NewString(),
			"sessionId": s.sessionID,
		}); err != nil {
			return err
		}
		emit("turn.completed", map[string]any{"nativeTurnId": req.RunID, "nativeThreadId": s.sessionID})
		return nil
	}

	promptVal, err := m.promptWithAttachments(req)
	if err != nil {
		return err
	}
	turnParams := map[string]any{
		"commandId":      uuid.NewString(),
		"sessionId":      s.sessionID,
		"input":          []any{map[string]any{"type": "text", "text": promptVal}},
		"displayText":    req.Prompt,
		"workspaceRoots": []string{cwd},
		"ifBusy":         "queue",
	}
	if effort := strings.TrimSpace(str(req.Options["reasoningEffort"])); effort != "" {
		turnParams["reasoningEffort"] = effort
	}
	turnRes, err := s.call("turn/start", turnParams)
	if err != nil {
		return err
	}
	s.turnID = str(turnRes["turnId"])
	if s.turnID == "" {
		s.turnID = str(obj(turnRes["turn"])["id"])
	}
	if s.turnID == "" {
		s.turnID = req.RunID
	}
	p.setInterrupt(map[string]any{
		"jsonrpc": "2.0",
		"id":      s.nextID(),
		"method":  "turn/interrupt",
		"params": map[string]any{
			"commandId": uuid.NewString(),
			"sessionId": s.sessionID,
			"turnId":    s.turnID,
		},
	})
	emit("turn.started", map[string]any{
		"nativeTurnId":   s.turnID,
		"nativeThreadId": s.sessionID,
	})

	steerRPC := map[string]bool{}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-run.steering.cancelled:
			run.steering.pruneCancelled()
		case r := <-run.steering.inbox():
			text := extractSteerText(r.input)
			if run.steering.send(p, r, map[string]any{
				"jsonrpc": "2.0",
				"id":      r.id,
				"method":  "turn/steer",
				"params": map[string]any{
					"commandId":      uuid.NewString(),
					"sessionId":      s.sessionID,
					"expectedTurnId": s.turnID,
					"input":          []any{map[string]any{"type": "text", "text": text}},
				},
			}) {
				steerRPC[r.id] = true
			}
		case wErr := <-run.steering.written:
			if wErr != nil {
				delete(steerRPC, run.steering.writingID)
			}
			run.steering.wrote(wErr)
		case reply := <-run.responses:
			pend, ok := s.pending[reply.id]
			if !ok {
				continue
			}
			delete(s.pending, reply.id)
			if pend.isQuestion {
				answers := obj(reply.result["answers"])
				if answers == nil {
					answers = reply.result
				}
				_ = s.sendReply("userInput/answer", map[string]any{
					"commandId": uuid.NewString(),
					"sessionId": s.sessionID,
					"requestId": pend.id,
					"answers":   answers,
				})
				continue
			}
			choice := musePickChoice(pend.choices, "deny", "reject", "cancel")
			switch strings.ToLower(strings.TrimSpace(str(reply.result["decision"]))) {
			case "accept", "allow":
				choice = musePickChoice(pend.choices, "allowOnce", "allowSession", "allow")
			case "acceptforsession", "acceptalways", "allow_always":
				choice = musePickChoice(pend.choices, "allowSession", "allowAll", "allowOnce")
			}
			if strings.EqualFold(str(reply.result["behavior"]), "allow") {
				choice = musePickChoice(pend.choices, "allowOnce", "allowSession", "allow")
			}
			_ = s.sendReply("approval/decide", map[string]any{
				"commandId":  uuid.NewString(),
				"sessionId":  s.sessionID,
				"approvalId": pend.id,
				"choice":     choice,
			})
		case frame, ok := <-p.frames:
			if !ok {
				return p.exitError(ctx)
			}
			if frame.err != nil {
				return fmt.Errorf("invalid Muse JSON stream: %w", frame.err)
			}
			msg := frame.data
			if msg["method"] != nil {
				done, nErr := s.handleNotification(msg)
				if done {
					if nErr != nil {
						return nErr
					}
					s.finishMessage()
					settleTools(s.tools, nil, emit)
					emit("turn.completed", map[string]any{
						"nativeTurnId":   s.turnID,
						"nativeThreadId": s.sessionID,
					})
					return nil
				}
				continue
			}
			key := fmt.Sprint(msg["id"])
			if steerRPC[key] {
				delete(steerRPC, key)
				if e := obj(msg["error"]); e != nil {
					run.steering.finish(key, fmt.Errorf("muse turn/steer: %s", formatProtocolError(e)))
				} else {
					run.steering.finish(key, nil)
				}
			}
		}
	}
}

func (m *Manager) probeMuseSnapshot(ctx context.Context, _ string, cfg instanceConfig, modelCfg, snapshot map[string]any) {
	probeCtx, cancel := context.WithTimeout(ctx, m.config.ProbeTimeout)
	version, probeErr := collect(probeCtx, cfg, m.config.BaseDir, []string{"--version"})
	cancel()
	if probeErr != nil {
		snapshot["message"] = fmt.Sprintf("provider version probe failed: %v", probeErr)
		return
	}
	snapshot["installed"] = true
	snapshot["status"] = "ready"
	snapshot["auth"] = map[string]any{"status": "authenticated"}
	if parsed := versionPattern.FindString(version); parsed != "" {
		snapshot["version"] = parsed
	}

	probeCtx, cancel = context.WithTimeout(ctx, m.config.ProbeTimeout)
	defer cancel()
	p, err := startProcess(probeCtx, cfg, m.config.BaseDir, []string{"serve", "--disable-shell", "--disable-write", "--no-session-log"})
	if err != nil {
		return
	}
	defer p.close()

	s := &museSession{ctx: probeCtx, p: p, items: map[string]string{}, tools: map[string]map[string]any{}, pending: map[string]musePending{}}
	if _, err := s.call("initialize", map[string]any{
		"clientInfo":   map[string]any{"name": "t3_code", "title": "T3Lite", "version": "1"},
		"capabilities": map[string]any{"requestedCapabilities": []any{}},
	}); err != nil {
		return
	}
	res, err := s.call("model/list", map[string]any{})
	if err != nil {
		lower := strings.ToLower(err.Error())
		if strings.Contains(lower, "auth") || strings.Contains(lower, "login") || strings.Contains(lower, "unauthenticated") {
			snapshot["auth"] = map[string]any{"status": "unauthenticated"}
			snapshot["status"] = "warning"
			snapshot["message"] = "provider is not authenticated"
		}
		return
	}
	var models []map[string]any
	if list, ok := res["models"].([]any); ok {
		for _, entry := range list {
			item := obj(entry)
			if item == nil {
				continue
			}
			slug := str(item["id"])
			if slug == "" {
				slug = str(item["modelId"])
			}
			if slug == "" {
				continue
			}
			name := str(item["displayName"])
			if name == "" {
				name = str(item["name"])
			}
			if name == "" {
				name = slug
			}
			mItem := map[string]any{
				"slug":     slug,
				"name":     name,
				"isCustom": false,
			}
			if desc := str(item["description"]); desc != "" {
				mItem["description"] = desc
			}
			if efforts, ok := item["reasoningEfforts"].([]any); ok && len(efforts) > 0 {
				vals := make([]any, 0, len(efforts))
				for _, e := range efforts {
					if es := str(e); es != "" {
						vals = append(vals, map[string]any{"value": es, "label": es})
					}
				}
				if len(vals) > 0 {
					mItem["supportsReasoning"] = true
					mItem["capabilities"] = map[string]any{
						"optionDescriptors": []any{
							map[string]any{"id": "reasoningEffort", "key": "reasoningEffort", "label": "Reasoning Effort", "values": vals},
						},
					}
				}
			}
			models = append(models, mItem)
		}
	}
	merged := MergeModels(models, modelCfg["models"])
	snapshot["models"] = MergeModels(merged, modelCfg["customModels"])
}
