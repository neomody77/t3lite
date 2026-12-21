package provider

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
)

//go:embed cursor_sdk_bridge.mjs
var cursorSDKBridgeSource string

const cursorDefaultBackendURL = "https://api.cursor.com"

func cursorDefaultBinary() string {
	for _, candidate := range []string{"agent", "cursor-agent"} {
		if _, err := exec.LookPath(candidate); err == nil {
			return candidate
		}
	}
	return "agent"
}

func envValue(env []string, key string) string {
	for _, entry := range env {
		if k, v, ok := strings.Cut(entry, "="); ok && k == key {
			return v
		}
	}
	return ""
}

func cursorAPIKey(cfg instanceConfig) string {
	return strings.TrimSpace(envValue(cfg.env, "CURSOR_API_KEY"))
}

func cursorBackendURL(cfg instanceConfig) string {
	raw := strings.TrimRight(strings.TrimSpace(envValue(cfg.env, "CURSOR_BACKEND_URL")), "/")
	if raw == "" {
		return cursorDefaultBackendURL
	}
	return raw
}

func resolveCursorSDKPath(baseDir string, cfg instanceConfig) string {
	if explicit := strings.TrimSpace(envValue(cfg.env, "T3_CURSOR_SDK_PATH")); explicit != "" {
		if info, err := os.Stat(explicit); err == nil && info.IsDir() {
			return explicit
		}
		if info, err := os.Stat(explicit); err == nil && !info.IsDir() {
			return explicit
		}
	}
	candidates := []string{baseDir}
	if cwd, err := os.Getwd(); err == nil {
		candidates = append(candidates, cwd)
	}
	for _, start := range candidates {
		dir := start
		for i := 0; i < 6 && dir != "" && dir != filepath.Dir(dir); i++ {
			for _, rel := range []string{
				filepath.Join("node_modules", "@cursor", "sdk"),
				filepath.Join("packages", "providers", "provider-cursor", "node_modules", "@cursor", "sdk"),
			} {
				p := filepath.Join(dir, rel)
				if info, err := os.Stat(p); err == nil && info.IsDir() {
					return p
				}
			}
			dir = filepath.Dir(dir)
		}
	}
	return ""
}

func ensureCursorBridgeScript(baseDir string) (string, error) {
	dir := filepath.Join(baseDir, "userdata", "cache", "cursor")
	if err := privateDirectory(dir); err != nil {
		return "", err
	}
	target := filepath.Join(dir, "cursor_sdk_bridge.mjs")
	existing, err := os.ReadFile(target)
	if err == nil && string(existing) == cursorSDKBridgeSource {
		return target, nil
	}
	if err := os.WriteFile(target, []byte(cursorSDKBridgeSource), 0o600); err != nil {
		return "", err
	}
	return target, nil
}

func cursorHTTPGet(ctx context.Context, client *http.Client, url, apiKey string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	return resp.StatusCode, body, err
}

func (m *Manager) probeCursorSnapshot(ctx context.Context, _ string, cfg instanceConfig, modelCfg, snapshot map[string]any) {
	probeCtx, cancel := context.WithTimeout(ctx, m.config.ProbeTimeout)
	verOut, verErr := collect(probeCtx, cfg, m.config.BaseDir, []string{"--version"})
	cancel()
	hasCLI := verErr == nil
	if hasCLI {
		if parsed := versionPattern.FindString(verOut); parsed != "" {
			snapshot["version"] = parsed
		}
	}

	sdkPath := resolveCursorSDKPath(m.config.BaseDir, cfg)
	_, hasNode := exec.LookPath("node")
	hasSDK := sdkPath != "" && hasNode == nil
	apiKey := cursorAPIKey(cfg)

	if !hasCLI && !hasSDK && apiKey == "" {
		snapshot["installed"] = false
		snapshot["status"] = "warning"
		snapshot["message"] = "Cursor CLI or @cursor/sdk not found; set CURSOR_API_KEY or install agent CLI"
		return
	}
	snapshot["installed"] = true
	if apiKey == "" {
		snapshot["status"] = "warning"
		snapshot["auth"] = map[string]any{"status": "unauthenticated"}
		snapshot["message"] = "CURSOR_API_KEY is not configured"
		return
	}

	baseURL := cursorBackendURL(cfg)
	timeout := m.config.ProbeTimeout
	if timeout < 10*time.Second {
		timeout = 10 * time.Second
	}
	client := &http.Client{Timeout: timeout}
	reqCtx, reqCancel := context.WithTimeout(ctx, timeout)
	defer reqCancel()

	meCode, meBody, meErr := cursorHTTPGet(reqCtx, client, baseURL+"/v1/me", apiKey)
	if meErr != nil {
		snapshot["status"] = "warning"
		snapshot["auth"] = map[string]any{"status": "unknown", "type": "api-key"}
		snapshot["message"] = fmt.Sprintf("Cursor API probe failed: %v", meErr)
		return
	}
	if meCode == http.StatusUnauthorized || meCode == http.StatusForbidden {
		snapshot["status"] = "warning"
		snapshot["auth"] = map[string]any{"status": "unauthenticated", "type": "api-key"}
		snapshot["message"] = "Cursor API key was rejected"
		return
	}
	auth := map[string]any{"status": "authenticated", "type": "api-key"}
	if meCode >= 200 && meCode < 300 {
		var me map[string]any
		if json.Unmarshal(meBody, &me) == nil {
			if email := strings.TrimSpace(str(me["email"])); email != "" {
				auth["email"] = email
			}
			if name := strings.TrimSpace(str(me["name"])); name != "" {
				auth["label"] = name
			}
		}
	}
	snapshot["auth"] = auth
	snapshot["status"] = "ready"

	modelsCode, modelsBody, modelsErr := cursorHTTPGet(reqCtx, client, baseURL+"/v1/models", apiKey)
	if modelsErr == nil && modelsCode >= 200 && modelsCode < 300 {
		models := parseCursorCatalogModels(modelsBody)
		merged := MergeModels(models, modelCfg["models"])
		snapshot["models"] = MergeModels(merged, modelCfg["customModels"])
	}
}

func parseCursorCatalogModels(raw []byte) []map[string]any {
	var entries []any
	var objPayload map[string]any
	if json.Unmarshal(raw, &objPayload) == nil {
		if list, ok := objPayload["models"].([]any); ok {
			entries = list
		} else if list, ok := objPayload["data"].([]any); ok {
			entries = list
		}
	} else {
		_ = json.Unmarshal(raw, &entries)
	}
	var out []map[string]any
	seen := map[string]bool{}
	for _, entry := range entries {
		switch v := entry.(type) {
		case string:
			slug := strings.TrimSpace(v)
			if slug == "" || seen[slug] {
				continue
			}
			seen[slug] = true
			out = append(out, map[string]any{"slug": slug, "name": slug, "isCustom": false})
		case map[string]any:
			slug := strings.TrimSpace(str(v["id"]))
			if slug == "" {
				slug = strings.TrimSpace(str(v["slug"]))
			}
			if slug == "" || seen[slug] {
				continue
			}
			seen[slug] = true
			name := strings.TrimSpace(str(v["displayName"]))
			if name == "" {
				name = strings.TrimSpace(str(v["name"]))
			}
			if name == "" {
				name = slug
			}
			item := map[string]any{
				"slug":     slug,
				"name":     name,
				"isCustom": false,
			}
			if desc := strings.TrimSpace(str(v["description"])); desc != "" {
				item["description"] = desc
			}
			if v["isDefault"] == true {
				item["isDefault"] = true
			}
			if variants, ok := v["variants"].([]any); ok && len(variants) > 0 {
				vals := make([]any, 0, len(variants))
				for _, variant := range variants {
					if vs := str(variant); vs != "" {
						vals = append(vals, map[string]any{"value": vs, "label": vs})
					} else if vm := obj(variant); vm != nil {
						if vs := str(vm["id"]); vs != "" {
							label := str(vm["label"])
							if label == "" {
								label = vs
							}
							vals = append(vals, map[string]any{"value": vs, "label": label})
						}
					}
				}
				if len(vals) > 0 {
					item["capabilities"] = map[string]any{
						"optionDescriptors": []any{
							map[string]any{"id": "variant", "key": "variant", "label": "Variant", "values": vals},
						},
					}
				}
			}
			out = append(out, item)
		}
	}
	return out
}

func (m *Manager) runCursor(ctx context.Context, req Request, cfg instanceConfig, run *activeRun, emit eventSink) error {
	mode, err := runtimeMode(req.RuntimeMode)
	if err != nil {
		return err
	}
	cwd := req.Cwd
	if cwd == "" {
		cwd = m.config.BaseDir
	}
	promptVal, err := m.promptWithAttachments(req)
	if err != nil {
		return err
	}
	explicitBinary := strings.TrimSpace(str(cfg.raw["binaryPath"])) != ""
	sdkPath := resolveCursorSDKPath(m.config.BaseDir, cfg)
	if !explicitBinary && sdkPath != "" {
		if nodePath, lookErr := exec.LookPath("node"); lookErr == nil {
			return m.runCursorSDKBridge(ctx, nodePath, sdkPath, cwd, promptVal, mode, req, cfg, run, emit)
		}
	}
	return m.runCursorCLI(ctx, cwd, promptVal, mode, req, cfg, run, emit)
}

func (m *Manager) runCursorSDKBridge(ctx context.Context, nodePath, sdkPath, cwd, promptVal, mode string, req Request, cfg instanceConfig, run *activeRun, emit eventSink) (err error) {
	bridgePath, err := ensureCursorBridgeScript(m.config.BaseDir)
	if err != nil {
		return err
	}
	bridgeCfg := cfg
	bridgeCfg.binary = nodePath
	bridgeCfg.env = mergeEnvSlice(cfg.env, map[string]any{"CURSOR_SDK_PATH": sdkPath})
	p, err := startProcess(ctx, bridgeCfg, cwd, []string{bridgePath})
	if err != nil {
		return err
	}
	defer p.close()
	defer func() {
		if ctx.Err() != nil {
			p.cancelProcess()
		}
	}()
	p.setInterrupt(map[string]any{"type": "cancel"})

	openMsg := map[string]any{
		"type":        "open",
		"sessionId":   req.ResumeID,
		"cwd":         cwd,
		"model":       modelID(req.Model),
		"mode":        req.InteractionMode,
		"runtimeMode": mode,
		"prompt":      promptVal,
	}
	if err := p.write(openMsg); err != nil {
		return err
	}

	sessionID := req.ResumeID
	turnID := req.RunID
	if turnID == "" {
		turnID = "turn-1"
	}
	var messageID string
	activeTools := map[string]map[string]any{}
	finishMessage := func() {
		if messageID == "" {
			return
		}
		id := messageID
		messageID = ""
		emit("text.completed", map[string]any{"messageId": id})
	}
	defer func() {
		finishMessage()
		settleTools(activeTools, err, emit)
	}()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-run.steering.cancelled:
			run.steering.pruneCancelled()
		case r := <-run.steering.inbox():
			text := extractSteerText(r.input)
			run.steering.send(p, r, map[string]any{"type": "steer", "id": r.id, "text": text})
		case wErr := <-run.steering.written:
			run.steering.wrote(wErr)
		case frame, ok := <-p.frames:
			if !ok {
				return p.exitError(ctx)
			}
			if frame.err != nil {
				return fmt.Errorf("invalid Cursor bridge JSON stream: %w", frame.err)
			}
			msg := frame.data
			switch str(msg["type"]) {
			case "session":
				sessionID = str(msg["sessionId"])
				emit("session.started", map[string]any{
					"resumeId":       sessionID,
					"nativeThreadId": sessionID,
				})
			case "turn.started":
				if tid := str(msg["turnId"]); tid != "" {
					turnID = tid
				}
				emit("turn.started", map[string]any{
					"nativeTurnId":   turnID,
					"nativeThreadId": sessionID,
				})
			case "text.delta":
				if delta := str(msg["delta"]); delta != "" {
					if messageID == "" {
						messageID = "msg:cursor:" + uuid.NewString()
					}
					emit("text.delta", map[string]any{"messageId": messageID, "delta": delta})
				}
			case "reasoning.delta":
				if delta := str(msg["delta"]); delta != "" {
					finishMessage()
					emit("reasoning.delta", map[string]any{"delta": delta})
				}
			case "tool.started":
				finishMessage()
				id := str(msg["itemId"])
				if id == "" {
					id = "tool:" + uuid.NewString()
				}
				name := str(msg["toolName"])
				if name == "" {
					name = "tool"
				}
				item := map[string]any{
					"itemId":         id,
					"toolCallId":     id,
					"toolName":       name,
					"nativeThreadId": sessionID,
					"nativeTurnId":   turnID,
				}
				if input := msg["input"]; input != nil {
					item["input"] = input
				}
				activeTools[id] = item
				emit("tool.started", cloneMap(item))
			case "tool.delta":
				if id, delta := str(msg["itemId"]), str(msg["delta"]); id != "" && delta != "" {
					emit("tool.delta", map[string]any{"itemId": id, "delta": delta})
				}
			case "tool.completed":
				id := str(msg["itemId"])
				item := activeTools[id]
				if item == nil {
					item = map[string]any{
						"itemId":         id,
						"toolCallId":     id,
						"toolName":       str(msg["toolName"]),
						"nativeThreadId": sessionID,
						"nativeTurnId":   turnID,
					}
				}
				done := cloneMap(item)
				status := str(msg["status"])
				if status == "" {
					status = "completed"
				}
				done["status"] = status
				if res := msg["result"]; res != nil {
					done["result"] = res
				}
				delete(activeTools, id)
				emit("tool.completed", done)
			case "steer.ack":
				id := str(msg["id"])
				if msg["ok"] == true {
					run.steering.finish(id, nil)
				} else {
					errMsg := str(msg["error"])
					if errMsg == "" {
						errMsg = "cursor steer rejected"
					}
					run.steering.finish(id, errors.New(errMsg))
				}
			case "done":
				finishMessage()
				settleTools(activeTools, nil, emit)
				if str(msg["stopReason"]) == "cancelled" {
					return context.Canceled
				}
				completed := map[string]any{
					"nativeTurnId":   turnID,
					"nativeThreadId": sessionID,
				}
				if sr := str(msg["stopReason"]); sr != "" {
					completed["stopReason"] = sr
				}
				emit("turn.completed", completed)
				return nil
			case "error":
				errMsg := str(msg["message"])
				if errMsg == "" {
					errMsg = "cursor bridge error"
				}
				return errors.New(errMsg)
			}
		}
	}
}

func (m *Manager) runCursorCLI(ctx context.Context, cwd, promptVal, mode string, req Request, cfg instanceConfig, _ *activeRun, emit eventSink) (err error) {
	args := []string{"--print", "--output-format", "stream-json", "--stream-partial-output"}
	if req.ResumeID != "" {
		args = append(args, "--resume", req.ResumeID)
	}
	if model := modelID(req.Model); model != "" {
		args = append(args, "--model", model)
	}
	if req.InteractionMode == "plan" {
		args = append(args, "--mode", "plan")
	}
	if mode == "full-access" {
		args = append(args, "--force")
	}
	args = append(args, cfg.args...)
	args = append(args, "--", promptVal)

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

	sessionID := req.ResumeID
	turnID := req.RunID
	if turnID == "" {
		turnID = "turn-1"
	}
	started := false
	var messageID string
	assistantText := ""
	activeTools := map[string]map[string]any{}
	finishMessage := func() {
		if messageID == "" {
			return
		}
		id := messageID
		messageID = ""
		emit("text.completed", map[string]any{"messageId": id})
	}
	defer func() {
		finishMessage()
		settleTools(activeTools, err, emit)
	}()

	ensureStarted := func() {
		if started {
			return
		}
		started = true
		emit("session.started", map[string]any{
			"resumeId":       sessionID,
			"nativeThreadId": sessionID,
		})
		emit("turn.started", map[string]any{
			"nativeTurnId":   turnID,
			"nativeThreadId": sessionID,
		})
	}

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case frame, ok := <-p.frames:
			if !ok {
				return p.exitError(ctx)
			}
			if frame.err != nil {
				return fmt.Errorf("invalid Cursor CLI JSON stream: %w", frame.err)
			}
			msg := frame.data
			switch str(msg["type"]) {
			case "system":
				if sid := str(msg["session_id"]); sid != "" {
					sessionID = sid
				}
				if str(msg["subtype"]) == "init" || !started {
					ensureStarted()
				}
			case "thinking":
				ensureStarted()
				if delta := str(msg["text"]); delta != "" {
					finishMessage()
					emit("reasoning.delta", map[string]any{"delta": delta})
				}
			case "assistant":
				ensureStarted()
				var combined strings.Builder
				if message := obj(msg["message"]); message != nil {
					if content, ok := message["content"].([]any); ok {
						for _, block := range content {
							if b := obj(block); b != nil && (str(b["type"]) == "text" || b["type"] == nil) {
								combined.WriteString(str(b["text"]))
							}
						}
					}
				}
				full := combined.String()
				if full == "" {
					full = str(msg["text"])
				}
				if full == "" {
					continue
				}
				delta := full
				if strings.HasPrefix(full, assistantText) {
					delta = full[len(assistantText):]
					assistantText = full
				} else {
					assistantText += full
				}
				if delta != "" {
					if messageID == "" {
						messageID = "msg:cursor:" + uuid.NewString()
					}
					emit("text.delta", map[string]any{"messageId": messageID, "delta": delta})
				}
			case "tool_call":
				ensureStarted()
				callID := str(msg["call_id"])
				if callID == "" {
					callID = str(msg["id"])
				}
				if callID == "" {
					callID = "tool:" + uuid.NewString()
				}
				toolCall := obj(msg["tool_call"])
				name := "tool"
				for k := range toolCall {
					name = strings.TrimSuffix(k, "ToolCall")
					break
				}
				subtype := strings.ToLower(str(msg["subtype"]))
				if subtype == "started" || (subtype == "" && activeTools[callID] == nil) {
					finishMessage()
					assistantText = ""
					item := map[string]any{
						"itemId":         callID,
						"toolCallId":     callID,
						"toolName":       name,
						"nativeThreadId": sessionID,
						"nativeTurnId":   turnID,
					}
					if tcObj := obj(toolCall[name+"ToolCall"]); tcObj != nil {
						if args := tcObj["args"]; args != nil {
							item["input"] = args
						}
					}
					activeTools[callID] = item
					emit("tool.started", cloneMap(item))
				} else if subtype == "completed" {
					item := activeTools[callID]
					if item == nil {
						item = map[string]any{
							"itemId":         callID,
							"toolCallId":     callID,
							"toolName":       name,
							"nativeThreadId": sessionID,
							"nativeTurnId":   turnID,
						}
					}
					done := cloneMap(item)
					done["status"] = "completed"
					if tcObj := obj(toolCall[name+"ToolCall"]); tcObj != nil {
						if res := tcObj["result"]; res != nil {
							done["result"] = res
						}
					}
					delete(activeTools, callID)
					emit("tool.completed", done)
				}
			case "result":
				ensureStarted()
				if usage := obj(msg["usage"]); usage != nil {
					emit("usage", usage)
				}
				if msg["is_error"] == true {
					errMsg := str(msg["result"])
					if errMsg == "" {
						errMsg = "cursor CLI failed"
					}
					return errors.New(errMsg)
				}
				finishMessage()
				settleTools(activeTools, nil, emit)
				emit("turn.completed", map[string]any{
					"nativeTurnId":   turnID,
					"nativeThreadId": sessionID,
				})
				return nil
			}
		}
	}
}
