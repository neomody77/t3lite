package provider

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"
)

var openCodeListenURLPattern = regexp.MustCompile(`http://[^\s"'<>]+`)

type openCodeClient struct {
	http     *http.Client
	baseURL  string
	password string
	isV2     bool
}

type openCodeSSEEvent struct {
	typ   string
	props map[string]any
	raw   map[string]any
	err   error
}

type openCodePendingRequest struct {
	requestID  string
	isQuestion bool
}

func openCodeServerConfig(cfg instanceConfig) (serverURL, password string) {
	serverURL = strings.TrimRight(strings.TrimSpace(str(cfg.raw["serverUrl"])), "/")
	password = str(cfg.raw["serverPassword"])
	if password == "" {
		for _, entry := range cfg.env {
			if k, v, ok := strings.Cut(entry, "="); ok && k == "OPENCODE_SERVER_PASSWORD" && v != "" {
				password = v
				break
			}
		}
	}
	return serverURL, password
}

func openCodeRandomPassword() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func openCodeFreePort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port, nil
}

func (c *openCodeClient) do(ctx context.Context, method, path, cwd string, body any) (int, []byte, error) {
	u := c.baseURL + path
	if cwd != "" {
		sep := "?"
		if strings.Contains(u, "?") {
			sep = "&"
		}
		u += sep + "directory=" + url.QueryEscape(cwd)
	}
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, reader)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	if cwd != "" {
		req.Header.Set("x-opencode-directory", cwd)
	}
	if c.password != "" {
		req.SetBasicAuth("opencode", c.password)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	return resp.StatusCode, raw, err
}

func (c *openCodeClient) detectAPI(ctx context.Context) (version string, err error) {
	code, body, err := c.do(ctx, http.MethodGet, "/api/health", "", nil)
	if err == nil && code >= 200 && code < 300 {
		c.isV2 = true
		var info map[string]any
		_ = json.Unmarshal(body, &info)
		return str(info["version"]), nil
	}
	code, body, err = c.do(ctx, http.MethodGet, "/global/health", "", nil)
	if err == nil && code >= 200 && code < 300 {
		c.isV2 = false
		var info map[string]any
		_ = json.Unmarshal(body, &info)
		return str(info["version"]), nil
	}
	if err != nil {
		return "", err
	}
	return "", fmt.Errorf("opencode health check failed (HTTP %d)", code)
}

func (c *openCodeClient) apiPath(v1Path, v2Path string) string {
	if c.isV2 {
		return v2Path
	}
	return v1Path
}

func startManagedOpenCode(ctx context.Context, cfg instanceConfig, cwd string) (baseURL, password string, cleanup func(), err error) {
	port, err := openCodeFreePort()
	if err != nil {
		return "", "", nil, err
	}
	password = openCodeRandomPassword()
	args := []string{"serve", "--hostname=127.0.0.1", fmt.Sprintf("--port=%d", port)}
	args = append(args, cfg.args...)
	cmd := exec.Command(cfg.binary, args...)
	cmd.Dir = cwd
	env := append([]string(nil), cfg.env...)
	env = append(env, "OPENCODE_SERVER_PASSWORD="+password)
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", "", nil, err
	}
	stderrBuf := &boundedOutput{}
	cmd.Stderr = stderrBuf
	if err := cmd.Start(); err != nil {
		return "", "", nil, err
	}
	done := make(chan struct{})
	var waitErr error
	go func() {
		waitErr = cmd.Wait()
		close(done)
	}()
	var stopOnce sync.Once
	cleanup = func() {
		stopOnce.Do(func() {
			if cmd.Process != nil {
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			}
			select {
			case <-done:
			case <-time.After(2 * time.Second):
			}
		})
	}

	urlCh := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			line := scanner.Text()
			if match := openCodeListenURLPattern.FindString(line); match != "" {
				select {
				case urlCh <- strings.TrimRight(match, "/"):
				default:
				}
			}
		}
	}()

	candidate := fmt.Sprintf("http://127.0.0.1:%d", port)
	client := &openCodeClient{
		http:     &http.Client{Timeout: 3 * time.Second},
		baseURL:  candidate,
		password: password,
	}
	deadline := time.NewTimer(15 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case discovered := <-urlCh:
			client.baseURL = discovered
			candidate = discovered
		default:
		}
		if _, healthErr := client.detectAPI(ctx); healthErr == nil {
			return candidate, password, cleanup, nil
		}
		select {
		case <-ctx.Done():
			cleanup()
			return "", "", nil, ctx.Err()
		case <-done:
			cleanup()
			detail := stderrBuf.String()
			if waitErr != nil {
				return "", "", nil, fmt.Errorf("opencode serve exited: %w: %s", waitErr, detail)
			}
			return "", "", nil, fmt.Errorf("opencode serve exited before becoming healthy: %s", detail)
		case <-deadline.C:
			cleanup()
			return "", "", nil, fmt.Errorf("timed out waiting for opencode serve: %s", stderrBuf.String())
		case <-ticker.C:
		}
	}
}

func openCodePermissionRuleset(mode string) []map[string]any {
	switch mode {
	case "full-access":
		return []map[string]any{{"permission": "*", "pattern": "*", "action": "allow"}}
	case "auto-accept-edits":
		return []map[string]any{
			{"permission": "read", "pattern": "*", "action": "allow"},
			{"permission": "glob", "pattern": "*", "action": "allow"},
			{"permission": "grep", "pattern": "*", "action": "allow"},
			{"permission": "list", "pattern": "*", "action": "allow"},
			{"permission": "edit", "pattern": "*", "action": "allow"},
			{"permission": "write", "pattern": "*", "action": "allow"},
			{"permission": "bash", "pattern": "*", "action": "ask"},
		}
	case "auto":
		return []map[string]any{
			{"permission": "read", "pattern": "*", "action": "allow"},
			{"permission": "glob", "pattern": "*", "action": "allow"},
			{"permission": "grep", "pattern": "*", "action": "allow"},
			{"permission": "list", "pattern": "*", "action": "allow"},
			{"permission": "edit", "pattern": "*", "action": "allow"},
			{"permission": "bash", "pattern": "*", "action": "ask"},
		}
	default:
		return []map[string]any{
			{"permission": "edit", "pattern": "*", "action": "ask"},
			{"permission": "write", "pattern": "*", "action": "ask"},
			{"permission": "bash", "pattern": "*", "action": "ask"},
		}
	}
}

func openCodeModelObject(raw string) map[string]any {
	model := modelID(raw)
	if model == "" {
		return nil
	}
	if providerID, id, ok := strings.Cut(model, "/"); ok && providerID != "" && id != "" {
		return map[string]any{"providerID": providerID, "modelID": id}
	}
	return map[string]any{"modelID": model}
}

func (c *openCodeClient) subscribeSSE(ctx context.Context, cwd string) (<-chan openCodeSSEEvent, func(), error) {
	ssePath := c.apiPath("/event", "/api/event")
	u := c.baseURL + ssePath
	if cwd != "" {
		u += "?directory=" + url.QueryEscape(cwd)
	}
	subCtx, cancel := context.WithCancel(ctx)
	req, err := http.NewRequestWithContext(subCtx, http.MethodGet, u, nil)
	if err != nil {
		cancel()
		return nil, nil, err
	}
	req.Header.Set("Accept", "text/event-stream")
	if cwd != "" {
		req.Header.Set("x-opencode-directory", cwd)
	}
	if c.password != "" {
		req.SetBasicAuth("opencode", c.password)
	}
	streamClient := &http.Client{Timeout: 0}
	resp, err := streamClient.Do(req)
	if err != nil {
		cancel()
		return nil, nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_ = resp.Body.Close()
		cancel()
		return nil, nil, fmt.Errorf("opencode SSE failed (HTTP %d)", resp.StatusCode)
	}
	ch := make(chan openCodeSSEEvent, 64)
	go func() {
		defer close(ch)
		defer resp.Body.Close()
		scanner := bufio.NewScanner(resp.Body)
		scanner.Buffer(make([]byte, 64<<10), 4<<20)
		var eventName string
		var dataLines []string
		flush := func() {
			if len(dataLines) == 0 {
				eventName = ""
				return
			}
			rawStr := strings.Join(dataLines, "\n")
			dataLines = nil
			var payload map[string]any
			if err := json.Unmarshal([]byte(rawStr), &payload); err != nil {
				eventName = ""
				return
			}
			typ := str(payload["type"])
			if typ == "" {
				typ = eventName
			}
			props := obj(payload["properties"])
			if props == nil {
				props = obj(payload["data"])
			}
			if props == nil {
				props = payload
			}
			ev := openCodeSSEEvent{typ: typ, props: props, raw: payload}
			eventName = ""
			select {
			case ch <- ev:
			case <-subCtx.Done():
			}
		}
		for scanner.Scan() {
			line := scanner.Text()
			if line == "" {
				flush()
				continue
			}
			if strings.HasPrefix(line, ":") {
				continue
			}
			if strings.HasPrefix(line, "event:") {
				eventName = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			} else if strings.HasPrefix(line, "data:") {
				dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
			}
		}
		flush()
		if err := scanner.Err(); err != nil && subCtx.Err() == nil {
			select {
			case ch <- openCodeSSEEvent{err: err}:
			case <-subCtx.Done():
			}
		}
	}()
	return ch, func() { cancel(); _ = resp.Body.Close() }, nil
}

func openCodeEventSessionID(ev openCodeSSEEvent) string {
	for _, key := range []string{"sessionID", "sessionId"} {
		if id := str(ev.props[key]); id != "" {
			return id
		}
	}
	if part := obj(ev.props["part"]); part != nil {
		for _, key := range []string{"sessionID", "sessionId"} {
			if id := str(part[key]); id != "" {
				return id
			}
		}
	}
	if info := obj(ev.props["info"]); info != nil {
		for _, key := range []string{"sessionID", "sessionId", "id"} {
			if id := str(info[key]); id != "" {
				return id
			}
		}
	}
	return str(ev.raw["sessionID"])
}

func (m *Manager) runOpenCode(ctx context.Context, req Request, cfg instanceConfig, run *activeRun, emit eventSink) (err error) {
	mode, err := runtimeMode(req.RuntimeMode)
	if err != nil {
		return err
	}
	cwd := req.Cwd
	if cwd == "" {
		cwd = m.config.BaseDir
	}
	serverURL, password := openCodeServerConfig(cfg)
	var cleanup func()
	if serverURL == "" {
		serverURL, password, cleanup, err = startManagedOpenCode(ctx, cfg, cwd)
		if err != nil {
			return err
		}
		defer cleanup()
	}
	client := &openCodeClient{
		http:     &http.Client{Timeout: 30 * time.Second},
		baseURL:  serverURL,
		password: password,
	}
	if _, err := client.detectAPI(ctx); err != nil {
		return err
	}

	// Subscribe to SSE before creating or prompting the session so early deltas are never missed.
	sseCh, closeSSE, err := client.subscribeSSE(ctx, cwd)
	if err != nil {
		return err
	}
	defer closeSSE()

	sessionID := ""
	if req.ResumeID != "" {
		getPath := client.apiPath("/session/"+url.PathEscape(req.ResumeID), "/api/session/"+url.PathEscape(req.ResumeID))
		code, _, getErr := client.do(ctx, http.MethodGet, getPath, cwd, nil)
		if getErr == nil && code >= 200 && code < 300 {
			sessionID = req.ResumeID
		}
	}
	if sessionID == "" {
		createPath := client.apiPath("/session", "/api/session")
		body := map[string]any{
			"permission": openCodePermissionRuleset(mode),
		}
		code, raw, createErr := client.do(ctx, http.MethodPost, createPath, cwd, body)
		if createErr != nil {
			return createErr
		}
		if code < 200 || code >= 300 {
			return fmt.Errorf("opencode create session failed (HTTP %d): %s", code, strings.TrimSpace(string(raw)))
		}
		var created map[string]any
		if json.Unmarshal(raw, &created) != nil {
			return errors.New("opencode returned invalid session JSON")
		}
		sessionID = str(created["id"])
		if sessionID == "" {
			sessionID = str(obj(created["session"])["id"])
		}
		if sessionID == "" {
			return errors.New("opencode did not return a session id")
		}
	}

	turnID := req.RunID
	if turnID == "" {
		turnID = "turn-1"
	}
	emit("session.started", map[string]any{
		"resumeId":       sessionID,
		"nativeThreadId": sessionID,
	})
	emit("turn.started", map[string]any{
		"nativeTurnId":   turnID,
		"nativeThreadId": sessionID,
	})

	modelObj := openCodeModelObject(req.Model)
	if strings.TrimSpace(req.Prompt) == "/compact" {
		compactPath := client.apiPath(
			"/session/"+url.PathEscape(sessionID)+"/summarize",
			"/api/session/"+url.PathEscape(sessionID)+"/compact",
		)
		body := map[string]any{}
		if modelObj != nil {
			for k, v := range modelObj {
				body[k] = v
			}
		}
		code, raw, compactErr := client.do(ctx, http.MethodPost, compactPath, cwd, body)
		if compactErr != nil {
			return compactErr
		}
		if code < 200 || code >= 300 {
			return fmt.Errorf("opencode compact failed (HTTP %d): %s", code, strings.TrimSpace(string(raw)))
		}
		emit("turn.completed", map[string]any{"nativeTurnId": turnID, "nativeThreadId": sessionID})
		return nil
	}

	promptTextVal, err := m.promptWithAttachments(req)
	if err != nil {
		return err
	}
	variant := strings.TrimSpace(str(req.Options["variant"]))
	if variant == "" {
		variant = strings.TrimSpace(str(req.Options["reasoningEffort"]))
	}
	sendPrompt := func(text string) error {
		body := map[string]any{
			"parts": []any{map[string]any{"type": "text", "text": text}},
		}
		if modelObj != nil {
			body["model"] = modelObj
		}
		if variant != "" {
			body["variant"] = variant
		}
		if req.InteractionMode == "plan" {
			body["agent"] = "plan"
		}
		promptPath := client.apiPath(
			"/session/"+url.PathEscape(sessionID)+"/prompt_async",
			"/api/session/"+url.PathEscape(sessionID)+"/prompt",
		)
		code, raw, pErr := client.do(ctx, http.MethodPost, promptPath, cwd, body)
		if pErr != nil {
			return pErr
		}
		if code < 200 || code >= 300 {
			return fmt.Errorf("opencode prompt failed (HTTP %d): %s", code, strings.TrimSpace(string(raw)))
		}
		return nil
	}
	if err := sendPrompt(promptTextVal); err != nil {
		return err
	}

	abortSession := func() {
		abortCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		abortPath := client.apiPath(
			"/session/"+url.PathEscape(sessionID)+"/abort",
			"/api/session/"+url.PathEscape(sessionID)+"/interrupt",
		)
		_, _, _ = client.do(abortCtx, http.MethodPost, abortPath, cwd, map[string]any{})
	}

	pending := map[string]openCodePendingRequest{}
	partTypes := map[string]string{}
	partTexts := map[string]string{}
	activeTools := map[string]map[string]any{}
	var activeMessageID string
	finishMessage := func() {
		if activeMessageID == "" {
			return
		}
		id := activeMessageID
		activeMessageID = ""
		emit("text.completed", map[string]any{"messageId": id})
	}
	defer func() {
		finishMessage()
		settleTools(activeTools, err, emit)
	}()

	for {
		select {
		case <-ctx.Done():
			abortSession()
			return ctx.Err()
		case <-run.steering.cancelled:
			run.steering.pruneCancelled()
		case r := <-run.steering.inbox():
			if r.ctx.Err() != nil || ctx.Err() != nil || !run.steering.ready.Load() {
				r.submitted <- errors.New("provider steer cancelled before delivery")
				continue
			}
			steerText := extractSteerText(r.input)
			r.submitted <- nil
			go func(reqItem *steerRequest, text string) {
				reqItem.ack <- sendPrompt(text)
			}(r, steerText)
		case reply := <-run.responses:
			p, ok := pending[reply.id]
			if !ok {
				continue
			}
			delete(pending, reply.id)
			if p.isQuestion {
				qPath := client.apiPath(
					"/question/"+url.PathEscape(p.requestID)+"/reply",
					"/api/session/"+url.PathEscape(sessionID)+"/question/"+url.PathEscape(p.requestID)+"/reply",
				)
				answers := obj(reply.result["answers"])
				if answers == nil {
					answers = reply.result
				}
				_, _, _ = client.do(ctx, http.MethodPost, qPath, cwd, map[string]any{"answers": answers})
				continue
			}
			decision := "reject"
			switch strings.ToLower(strings.TrimSpace(str(reply.result["decision"]))) {
			case "accept", "allow":
				decision = "once"
			case "acceptforsession", "acceptalways", "allow_always":
				decision = "always"
			}
			if strings.EqualFold(str(reply.result["behavior"]), "allow") {
				decision = "once"
			}
			permPath := client.apiPath(
				"/permission/"+url.PathEscape(p.requestID)+"/reply",
				"/api/session/"+url.PathEscape(sessionID)+"/permission/"+url.PathEscape(p.requestID)+"/reply",
			)
			_, _, _ = client.do(ctx, http.MethodPost, permPath, cwd, map[string]any{"reply": decision})
		case ev, ok := <-sseCh:
			if !ok {
				return errors.New("opencode SSE stream closed before session became idle")
			}
			if ev.err != nil {
				return fmt.Errorf("opencode SSE error: %w", ev.err)
			}
			if evSession := openCodeEventSessionID(ev); evSession != "" && evSession != sessionID {
				continue
			}
			switch ev.typ {
			case "message.part.delta":
				partID := str(ev.props["partID"])
				if partID == "" {
					partID = str(ev.props["partId"])
				}
				delta := str(ev.props["delta"])
				if delta == "" {
					continue
				}
				field := str(ev.props["field"])
				kind := partTypes[partID]
				if kind == "reasoning" || field == "reasoning" {
					finishMessage()
					emit("reasoning.delta", map[string]any{"delta": delta})
				} else {
					if activeMessageID == "" {
						activeMessageID = "msg:opencode:" + uuid.NewString()
					}
					partTexts[partID] += delta
					emit("text.delta", map[string]any{"messageId": activeMessageID, "delta": delta})
				}
			case "message.part.updated":
				part := obj(ev.props["part"])
				if part == nil {
					continue
				}
				partID := str(part["id"])
				kind := str(part["type"])
				if partID != "" && kind != "" {
					partTypes[partID] = kind
				}
				switch kind {
				case "text":
					full := str(part["text"])
					if full != "" && strings.HasPrefix(full, partTexts[partID]) {
						delta := full[len(partTexts[partID]):]
						if delta != "" {
							partTexts[partID] = full
							if activeMessageID == "" {
								activeMessageID = "msg:opencode:" + uuid.NewString()
							}
							emit("text.delta", map[string]any{"messageId": activeMessageID, "delta": delta})
						}
					}
				case "reasoning":
					full := str(part["text"])
					if full != "" && strings.HasPrefix(full, partTexts[partID]) {
						delta := full[len(partTexts[partID]):]
						if delta != "" {
							partTexts[partID] = full
							finishMessage()
							emit("reasoning.delta", map[string]any{"delta": delta})
						}
					}
				case "tool":
					callID := str(part["callID"])
					if callID == "" {
						callID = partID
					}
					if callID == "" {
						callID = "tool:" + uuid.NewString()
					}
					state := obj(part["state"])
					status := strings.ToLower(str(state["status"]))
					toolName := str(part["tool"])
					if toolName == "" {
						toolName = "tool"
					}
					item, exists := activeTools[callID]
					if !exists && status != "completed" && status != "error" {
						finishMessage()
						item = map[string]any{
							"itemId":         callID,
							"toolCallId":     callID,
							"toolName":       toolName,
							"nativeThreadId": sessionID,
							"nativeTurnId":   turnID,
						}
						if input := state["input"]; input != nil {
							item["input"] = input
						}
						activeTools[callID] = item
						emit("tool.started", cloneMap(item))
					}
					if status == "completed" || status == "error" {
						if item == nil {
							finishMessage()
							item = map[string]any{
								"itemId":         callID,
								"toolCallId":     callID,
								"toolName":       toolName,
								"nativeThreadId": sessionID,
								"nativeTurnId":   turnID,
							}
							if input := state["input"]; input != nil {
								item["input"] = input
							}
							emit("tool.started", cloneMap(item))
						}
						done := cloneMap(item)
						if status == "error" {
							done["status"] = "failed"
							if eMsg := str(state["error"]); eMsg != "" {
								done["error"] = eMsg
							}
						} else {
							done["status"] = "completed"
							if outVal := state["output"]; outVal != nil {
								done["result"] = outVal
							}
						}
						delete(activeTools, callID)
						emit("tool.completed", done)
					}
				case "step-finish":
					usage := map[string]any{}
					if tokens := obj(part["tokens"]); tokens != nil {
						usage["tokens"] = tokens
					}
					if cost, ok := part["cost"]; ok && cost != nil {
						usage["cost"] = cost
					}
					if len(usage) > 0 {
						emit("usage", usage)
					}
				}
			case "permission.asked":
				reqID := str(ev.props["id"])
				if reqID == "" {
					reqID = str(ev.props["requestID"])
				}
				if reqID == "" {
					continue
				}
				if mode == "full-access" {
					permPath := client.apiPath(
						"/permission/"+url.PathEscape(reqID)+"/reply",
						"/api/session/"+url.PathEscape(sessionID)+"/permission/"+url.PathEscape(reqID)+"/reply",
					)
					_, _, _ = client.do(ctx, http.MethodPost, permPath, cwd, map[string]any{"reply": "once"})
					continue
				}
				pending[reqID] = openCodePendingRequest{requestID: reqID}
				title := str(ev.props["permission"])
				if title == "" {
					title = "Permission request"
				}
				payload := cloneMap(ev.props)
				payload["requestId"] = reqID
				payload["toolName"] = title
				payload["title"] = title
				emit("approval.requested", payload)
			case "question.asked":
				reqID := str(ev.props["id"])
				if reqID == "" {
					reqID = str(ev.props["requestID"])
				}
				if reqID == "" {
					continue
				}
				pending[reqID] = openCodePendingRequest{requestID: reqID, isQuestion: true}
				payload := cloneMap(ev.props)
				payload["requestId"] = reqID
				emit("question.requested", payload)
			case "todo.updated":
				emit("provider.notification", map[string]any{"method": ev.typ, "params": ev.props})
			case "session.idle", "session.execution.completed":
				finishMessage()
				settleTools(activeTools, nil, emit)
				emit("turn.completed", map[string]any{"nativeTurnId": turnID, "nativeThreadId": sessionID})
				return nil
			case "session.status":
				statusObj := obj(ev.props["status"])
				if strings.EqualFold(str(statusObj["type"]), "idle") || strings.EqualFold(str(ev.props["status"]), "idle") {
					finishMessage()
					settleTools(activeTools, nil, emit)
					emit("turn.completed", map[string]any{"nativeTurnId": turnID, "nativeThreadId": sessionID})
					return nil
				}
			case "session.error", "session.execution.failed":
				msg := str(obj(ev.props["error"])["message"])
				if msg == "" {
					msg = str(ev.props["message"])
				}
				if msg == "" {
					msg = "opencode session error"
				}
				return errors.New(msg)
			}
		}
	}
}

func (m *Manager) probeOpenCodeSnapshot(ctx context.Context, _ string, cfg instanceConfig, modelCfg, snapshot map[string]any) {
	serverURL, password := openCodeServerConfig(cfg)
	if serverURL != "" {
		client := &openCodeClient{
			http:     &http.Client{Timeout: m.config.ProbeTimeout},
			baseURL:  serverURL,
			password: password,
		}
		probeCtx, cancel := context.WithTimeout(ctx, m.config.ProbeTimeout)
		ver, err := client.detectAPI(probeCtx)
		if err != nil {
			cancel()
			snapshot["status"] = "warning"
			snapshot["message"] = fmt.Sprintf("opencode server unavailable: %v", err)
			return
		}
		snapshot["installed"] = true
		snapshot["status"] = "ready"
		snapshot["auth"] = map[string]any{"status": "authenticated"}
		if ver != "" {
			snapshot["version"] = ver
		}
		models, cmds := fetchOpenCodeCatalog(probeCtx, client, m.config.BaseDir)
		cancel()
		merged := MergeModels(models, modelCfg["models"])
		snapshot["models"] = MergeModels(merged, modelCfg["customModels"])
		if len(cmds) > 0 {
			snapshot["slashCommands"] = cmds
		}
		return
	}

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
}

func fetchOpenCodeCatalog(ctx context.Context, client *openCodeClient, cwd string) ([]map[string]any, []any) {
	var models []map[string]any
	provPath := client.apiPath("/provider", "/api/provider")
	if code, raw, err := client.do(ctx, http.MethodGet, provPath, cwd, nil); err == nil && code >= 200 && code < 300 {
		var payload map[string]any
		if json.Unmarshal(raw, &payload) == nil {
			entries, _ := payload["all"].([]any)
			if len(entries) == 0 {
				entries, _ = payload["providers"].([]any)
			}
			for _, entry := range entries {
				prov := obj(entry)
				if prov == nil {
					continue
				}
				provID := str(prov["id"])
				modelsMap := obj(prov["models"])
				for mID, rawModel := range modelsMap {
					modelObj := obj(rawModel)
					slug := mID
					if provID != "" && !strings.Contains(slug, "/") {
						slug = provID + "/" + mID
					}
					name := str(modelObj["name"])
					if name == "" {
						name = slug
					}
					item := map[string]any{
						"slug":     slug,
						"name":     name,
						"isCustom": false,
					}
					if variants := obj(modelObj["variants"]); len(variants) > 0 {
						vals := make([]any, 0, len(variants))
						for vk := range variants {
							vals = append(vals, map[string]any{"value": vk, "label": vk})
						}
						item["capabilities"] = map[string]any{
							"optionDescriptors": []any{
								map[string]any{"id": "variant", "key": "variant", "label": "Variant", "values": vals},
							},
						}
					}
					models = append(models, item)
				}
			}
		}
	}
	var cmds []any
	cmdPath := client.apiPath("/command", "/api/command")
	if code, raw, err := client.do(ctx, http.MethodGet, cmdPath, cwd, nil); err == nil && code >= 200 && code < 300 {
		var list []any
		if json.Unmarshal(raw, &list) == nil {
			for _, entry := range list {
				if cm := obj(entry); cm != nil {
					if name := str(cm["name"]); name != "" {
						cmds = append(cmds, map[string]any{"name": name, "description": str(cm["description"])})
					}
				}
			}
		}
	}
	return models, cmds
}
