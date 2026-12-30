package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

var grokModelIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{1,127}$`)

func grokDefaultModel() map[string]any {
	return map[string]any{
		"slug":              "grok-build",
		"name":              "Grok Build",
		"isDefault":         true,
		"isCustom":          false,
		"supportsReasoning": true,
		"capabilities": map[string]any{
			"optionDescriptors": []any{
				map[string]any{
					"id":          "reasoningEffort",
					"key":         "reasoningEffort",
					"label":       "Reasoning Effort",
					"description": "Controls how much reasoning effort Grok spends.",
					"values": []any{
						map[string]any{"value": "low", "label": "Low"},
						map[string]any{"value": "medium", "label": "Medium", "isDefault": true},
						map[string]any{"value": "high", "label": "High"},
						map[string]any{"value": "xhigh", "label": "Extra High"},
					},
				},
			},
		},
	}
}

func grokHasAPIKey(cfg instanceConfig) bool {
	for _, entry := range cfg.env {
		if k, v, ok := strings.Cut(entry, "="); ok && k == "XAI_API_KEY" && strings.TrimSpace(v) != "" {
			return true
		}
	}
	return false
}

func grokACPFlavor(cfg instanceConfig) acpFlavor {
	return acpFlavor{
		driver:      "grok",
		displayName: "Grok",
		startArgsForMode: func(c instanceConfig, mode string) []string {
			var args []string
			switch mode {
			case "full-access":
				args = []string{"agent", "--always-approve", "stdio"}
			case "auto":
				args = []string{"--permission-mode", "auto", "agent", "stdio"}
			default:
				args = []string{"--permission-mode", "default", "agent", "stdio"}
			}
			return append(args, c.args...)
		},
		clientCapabilities: map[string]any{
			"fs":       map[string]any{"readTextFile": false, "writeTextFile": false},
			"terminal": false,
		},
		clientInfo: map[string]any{
			"name":    "t3lite",
			"title":   "T3lite",
			"version": "0.1.0",
		},
		initializeMeta:        map[string]any{"clientType": "extension"},
		cancelMeta:            map[string]any{"cancelTrigger": "ctrl_c"},
		supportsLoadSession:   true,
		supportsResumeSession: true,
		preferAuthMethod: func(c instanceConfig, available []string) string {
			if grokHasAPIKey(c) && hasString(available, "xai.api_key") {
				return "xai.api_key"
			}
			if hasString(available, "cached_token") {
				return "cached_token"
			}
			if len(available) > 0 {
				return available[0]
			}
			return ""
		},
		configureSession: func(s *acpSession, req Request, mode string) error {
			model := modelID(req.Model)
			if model == "grok-build" {
				model = ""
			}
			effort := strings.TrimSpace(str(req.Options["reasoningEffort"]))
			if effort == "" {
				effort = strings.TrimSpace(str(req.Options["effort"]))
			}
			if model != "" && (s.resumed || model != s.setup.CurrentModelID) {
				var meta map[string]any
				if effort != "" && s.setup.ProtocolVersion < 2 {
					meta = map[string]any{"reasoningEffort": effort}
				}
				if err := s.setModelWithMeta(model, meta); err != nil {
					return err
				}
			} else if effort != "" && s.setup.ProtocolVersion < 2 && s.setup.CurrentModelID != "" {
				if err := s.setModelWithMeta(s.setup.CurrentModelID, map[string]any{"reasoningEffort": effort}); err != nil {
					if !isACPMethodNotFoundError(err) {
						return err
					}
				}
			}
			if effort != "" && s.setup.ProtocolVersion >= 2 {
				if opt, ok := s.findConfigOption("thought_level", "reasoningEffort"); ok {
					if err := s.setConfigOption(str(opt["id"]), effort); err != nil {
						return err
					}
				}
			}
			targetMode := ""
			if req.InteractionMode == "plan" && hasString(s.setup.AvailableModes, "plan") {
				targetMode = "plan"
			} else if hasString(s.setup.AvailableModes, "build") {
				targetMode = "build"
			} else if hasString(s.setup.AvailableModes, "default") {
				targetMode = "default"
			}
			if targetMode != "" && targetMode != s.setup.CurrentModeID {
				if _, err := s.call("session/set_mode", map[string]any{
					"sessionId": s.sessionID,
					"modeId":    targetMode,
				}); err != nil {
					return err
				}
				s.setup.CurrentModeID = targetMode
			}
			return nil
		},
		autoApprove: func(runtimeMode string, toolCall map[string]any, options []acpOption) (string, bool) {
			if runtimeMode != "full-access" {
				return "", false
			}
			if id, ok := pickACPOptionByKinds(options, "allow_once", "allow_always"); ok {
				return id, true
			}
			for _, opt := range options {
				if !strings.HasPrefix(opt.Kind, "reject") {
					return opt.OptionID, true
				}
			}
			return "", false
		},
		steerSupported: func(_ string, _ map[string]any) bool { return true },
		steerMethod:    "_x.ai/interject",
		steerBuildParams: func(s *acpSession, raw json.RawMessage) map[string]any {
			return map[string]any{
				"sessionId": s.sessionID,
				"text":      extractSteerText(raw),
			}
		},
		steerResponseOK: func(res map[string]any) bool {
			status := strings.ToLower(strings.TrimSpace(str(res["status"])))
			return status == "" || status == "queued" || status == "accepted" || status == "ok"
		},
		handleExtRequest: func(s *acpSession, id any, method string, params map[string]any) (bool, error) {
			switch method {
			case "x.ai/ask_user_question", "_x.ai/ask_user_question":
				if s.run == nil || s.emit == nil {
					return true, s.p.write(map[string]any{
						"jsonrpc": "2.0",
						"id":      id,
						"result":  map[string]any{"answers": map[string]any{}},
					})
				}
				reqID := nativeRequestID(id)
				payload := cloneMap(params)
				payload["requestId"] = reqID
				payload["method"] = method
				if payload["questions"] == nil && params["question"] != nil {
					payload["questions"] = []any{params["question"]}
				}
				s.requests[reqID] = acpPendingRequest{
					rawID:      id,
					isQuestion: true,
					customReply: func(result map[string]any) map[string]any {
						if answers := obj(result["answers"]); answers != nil {
							return map[string]any{"answers": answers}
						}
						return map[string]any{"answers": result}
					},
				}
				s.emit("question.requested", payload)
				return true, nil
			case "x.ai/exit_plan_mode", "_x.ai/exit_plan_mode":
				if s.runtimeMode == "full-access" {
					return true, s.p.write(map[string]any{
						"jsonrpc": "2.0",
						"id":      id,
						"result":  map[string]any{"approved": true},
					})
				}
				if s.run == nil || s.emit == nil {
					return true, s.p.write(map[string]any{
						"jsonrpc": "2.0",
						"id":      id,
						"result":  map[string]any{"approved": false},
					})
				}
				reqID := nativeRequestID(id)
				title := str(params["title"])
				if title == "" {
					title = "Exit plan mode"
				}
				payload := cloneMap(params)
				payload["requestId"] = reqID
				payload["method"] = method
				payload["toolName"] = title
				payload["title"] = title
				s.requests[reqID] = acpPendingRequest{
					rawID: id,
					customReply: func(result map[string]any) map[string]any {
						if approved, ok := result["approved"].(bool); ok {
							return map[string]any{"approved": approved}
						}
						decision := strings.ToLower(strings.TrimSpace(str(result["decision"])))
						behavior := strings.ToLower(strings.TrimSpace(str(result["behavior"])))
						ok := decision == "accept" || decision == "allow" || decision == "acceptforsession" || decision == "acceptalways" || decision == "allow_always" || behavior == "allow"
						return map[string]any{"approved": ok}
					},
				}
				s.emit("approval.requested", payload)
				return true, nil
			default:
				return false, nil
			}
		},
	}
}

func (m *Manager) runGrok(ctx context.Context, req Request, cfg instanceConfig, run *activeRun, emit eventSink) error {
	return m.runACP(ctx, req, cfg, run, emit, grokACPFlavor(cfg))
}

func (m *Manager) probeGrokSnapshot(ctx context.Context, _ string, cfg instanceConfig, modelCfg, snapshot map[string]any) {
	probeCtx, cancel := context.WithTimeout(ctx, m.config.ProbeTimeout)
	version, probeErr := collect(probeCtx, cfg, m.config.BaseDir, []string{"--version"})
	cancel()
	if probeErr != nil {
		snapshot["message"] = fmt.Sprintf("provider version probe failed: %v", probeErr)
		return
	}
	snapshot["installed"] = true
	snapshot["status"] = "ready"
	if parsed := versionPattern.FindString(version); parsed != "" {
		snapshot["version"] = parsed
	}

	probeCtx, cancel = context.WithTimeout(ctx, m.config.ProbeTimeout)
	modelsOut, modelsErr := collect(probeCtx, cfg, m.config.BaseDir, []string{"models"})
	cancel()

	auth := map[string]any{"status": "unknown"}
	if grokHasAPIKey(cfg) {
		auth["status"] = "authenticated"
		auth["type"] = "api-key"
	}
	lower := strings.ToLower(modelsOut)
	switch {
	case strings.Contains(lower, "not authenticated") || strings.Contains(lower, "not logged in") || strings.Contains(lower, "unauthorized"):
		if !grokHasAPIKey(cfg) {
			auth["status"] = "unauthenticated"
		}
	case strings.Contains(lower, "you are logged in"):
		auth["status"] = "authenticated"
	case modelsErr == nil && strings.TrimSpace(modelsOut) != "":
		if auth["status"] == "unknown" {
			auth["status"] = "authenticated"
		}
	}
	snapshot["auth"] = auth

	baseModels := []map[string]any{grokDefaultModel()}
	for _, parsed := range parseGrokModelsOutput(modelsOut) {
		if str(parsed["slug"]) == "grok-build" {
			continue
		}
		baseModels = append(baseModels, parsed)
	}
	baseModels = MergeModels(baseModels, modelCfg["models"])
	snapshot["models"] = MergeModels(baseModels, modelCfg["customModels"])

	if auth["status"] == "unauthenticated" {
		snapshot["status"] = "warning"
		snapshot["message"] = "provider is not authenticated"
	} else if modelsErr != nil && auth["status"] == "unknown" {
		snapshot["status"] = "warning"
		snapshot["message"] = "local auth status unavailable"
	}
}

func parseGrokModelsOutput(output string) []map[string]any {
	trimmed := strings.TrimSpace(output)
	if trimmed == "" {
		return nil
	}
	var jsonPayload any
	if json.Unmarshal([]byte(trimmed), &jsonPayload) == nil {
		var entries []any
		switch v := jsonPayload.(type) {
		case []any:
			entries = v
		case map[string]any:
			if list, ok := v["models"].([]any); ok {
				entries = list
			}
		}
		var out []map[string]any
		seen := map[string]bool{}
		for _, entry := range entries {
			switch item := entry.(type) {
			case string:
				slug := strings.TrimSpace(item)
				if slug != "" && !seen[slug] && grokModelIDPattern.MatchString(slug) {
					seen[slug] = true
					out = append(out, map[string]any{"slug": slug, "name": slug, "isCustom": false, "supportsReasoning": true})
				}
			case map[string]any:
				slug := strings.TrimSpace(str(item["id"]))
				if slug == "" {
					slug = strings.TrimSpace(str(item["slug"]))
				}
				if slug == "" || seen[slug] {
					continue
				}
				seen[slug] = true
				name := strings.TrimSpace(str(item["name"]))
				if name == "" {
					name = strings.TrimSpace(str(item["displayName"]))
				}
				if name == "" {
					name = slug
				}
				m := map[string]any{"slug": slug, "name": name, "isCustom": false, "supportsReasoning": true}
				if desc := strings.TrimSpace(str(item["description"])); desc != "" {
					m["description"] = desc
				}
				out = append(out, m)
			}
		}
		sort.SliceStable(out, func(i, j int) bool { return str(out[i]["slug"]) < str(out[j]["slug"]) })
		return out
	}

	var out []map[string]any
	seen := map[string]bool{}
	for _, line := range strings.Split(trimmed, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		lower := strings.ToLower(line)
		if strings.Contains(lower, "logged in") || strings.Contains(lower, "not authenticated") || strings.Contains(lower, "available models") || strings.HasPrefix(lower, "usage:") || strings.HasPrefix(lower, "error:") {
			continue
		}
		line = strings.TrimLeft(line, "*-• ")
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		slug := strings.TrimSuffix(fields[0], ":")
		if !strings.Contains(slug, "grok") && !strings.Contains(slug, "/") {
			continue
		}
		if !grokModelIDPattern.MatchString(slug) || seen[slug] {
			continue
		}
		seen[slug] = true
		out = append(out, map[string]any{
			"slug":              slug,
			"name":              slug,
			"isCustom":          false,
			"supportsReasoning": true,
		})
	}
	return out
}

func extractSteerText(raw json.RawMessage) string {
	var m map[string]any
	if json.Unmarshal(raw, &m) == nil {
		if text := str(m["text"]); text != "" {
			return text
		}
		if text := str(m["prompt"]); text != "" {
			return text
		}
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return string(raw)
}
