package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

func fxEffortDescriptor() map[string]any {
	return map[string]any{
		"id":          "effort",
		"key":         "effort",
		"label":       "Effort",
		"description": "Controls fx reasoning effort.",
		"values": []any{
			map[string]any{"value": "auto", "label": "Auto"},
			map[string]any{"value": "low", "label": "Low"},
			map[string]any{"value": "medium", "label": "Medium", "isDefault": true},
			map[string]any{"value": "high", "label": "High"},
			map[string]any{"value": "xhigh", "label": "Extra High"},
			map[string]any{"value": "max", "label": "Max"},
		},
	}
}

func fxDefaultModel() map[string]any {
	return map[string]any{
		"slug":              "default",
		"name":              "fx Default",
		"isDefault":         true,
		"isCustom":          false,
		"supportsReasoning": true,
		"capabilities": map[string]any{
			"optionDescriptors": []any{fxEffortDescriptor()},
		},
	}
}

func fxACPFlavor() acpFlavor {
	return acpFlavor{
		driver:      "fx",
		displayName: "fx",
		startArgs: func(cfg instanceConfig) []string {
			return append([]string{"acp"}, cfg.args...)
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
		sessionMeta: map[string]any{
			"fx": map[string]any{"profileMcpServers": true},
		},
		supportsLoadSession:   true,
		supportsResumeSession: true,
		configureSession: func(s *acpSession, req Request, mode string) error {
			// fx enforces its saved default mode until explicitly set for the session.
			targetMode := "ask"
			if req.InteractionMode == "plan" {
				if hasString(s.setup.AvailableModes, "plan") {
					targetMode = "plan"
				}
			} else {
				switch mode {
				case "full-access":
					targetMode = "full-access"
				case "auto":
					if hasString(s.setup.AvailableModes, "auto") {
						targetMode = "auto"
					} else if hasString(s.setup.AvailableModes, "code") {
						targetMode = "code"
					} else {
						targetMode = "auto"
					}
				default:
					if hasString(s.setup.AvailableModes, "ask") {
						targetMode = "ask"
					} else if len(s.setup.AvailableModes) > 0 {
						targetMode = s.setup.AvailableModes[0]
					}
				}
			}
			if opt, ok := s.findConfigOption("mode"); ok {
				if err := s.setConfigOption(str(opt["id"]), targetMode); err != nil {
					return err
				}
				s.setup.CurrentModeID = targetMode
			} else if len(s.setup.AvailableModes) == 0 || hasString(s.setup.AvailableModes, targetMode) {
				if _, err := s.call("session/set_mode", map[string]any{
					"sessionId": s.sessionID,
					"modeId":    targetMode,
				}); err != nil {
					if !isACPMethodNotFoundError(err) {
						return err
					}
				} else {
					s.setup.CurrentModeID = targetMode
				}
			}

			if model := modelID(req.Model); model != "" {
				if backend, modelName, hasBackend := strings.Cut(model, ":"); hasBackend && backend != "" && modelName != "" {
					if opt, ok := s.findConfigOption("model"); ok && hasString(s.configOptionValues(opt), model) {
						if err := s.setConfigOption(str(opt["id"]), model); err != nil {
							return err
						}
						s.setup.CurrentModelID = model
					} else {
						if provOpt, ok := s.findConfigOption("provider"); ok {
							if err := s.setConfigOption(str(provOpt["id"]), backend); err != nil {
								return err
							}
						}
						if err := s.setModel(modelName); err != nil {
							return err
						}
					}
				} else if s.resumed || model != s.setup.CurrentModelID {
					if err := s.setModel(model); err != nil {
						return err
					}
				}
			}

			effort := strings.TrimSpace(str(req.Options["effort"]))
			if effort == "" {
				effort = strings.TrimSpace(str(req.Options["reasoningEffort"]))
			}
			if effort != "" {
				if opt, ok := s.findConfigOption("effort"); ok {
					vals := s.configOptionValues(opt)
					if len(vals) == 0 || hasString(vals, effort) {
						if err := s.setConfigOption(str(opt["id"]), effort); err != nil {
							return err
						}
					}
				}
			}
			return nil
		},
		autoApprove: func(runtimeMode string, _ map[string]any, options []acpOption) (string, bool) {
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
	}
}

func (m *Manager) runFx(ctx context.Context, req Request, cfg instanceConfig, run *activeRun, emit eventSink) error {
	return m.runACP(ctx, req, cfg, run, emit, fxACPFlavor())
}

func (m *Manager) probeFxSnapshot(ctx context.Context, _ string, cfg instanceConfig, modelCfg, snapshot map[string]any) {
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
	statusOut, statusErr := collect(probeCtx, cfg, m.config.BaseDir, []string{"status", "--json"})
	cancel()

	auth := map[string]any{"status": "unknown"}
	var statusObj map[string]any
	if json.Unmarshal([]byte(strings.TrimSpace(statusOut)), &statusObj) == nil {
		switch rawAuth := statusObj["auth"].(type) {
		case bool:
			if rawAuth {
				auth["status"] = "authenticated"
			} else {
				auth["status"] = "unauthenticated"
			}
		case string:
			lower := strings.ToLower(strings.TrimSpace(rawAuth))
			if lower == "authenticated" || lower == "ok" || lower == "logged_in" {
				auth["status"] = "authenticated"
			} else if lower == "unauthenticated" || lower == "none" || lower == "logged_out" {
				auth["status"] = "unauthenticated"
			} else if lower != "" {
				auth["status"] = "authenticated"
				auth["label"] = rawAuth
			}
		case map[string]any:
			if rawAuth["authenticated"] == true || rawAuth["loggedIn"] == true || strings.EqualFold(str(rawAuth["status"]), "authenticated") {
				auth["status"] = "authenticated"
			} else if rawAuth["authenticated"] == false || rawAuth["loggedIn"] == false || strings.EqualFold(str(rawAuth["status"]), "unauthenticated") {
				auth["status"] = "unauthenticated"
			}
			if label := str(rawAuth["label"]); label != "" {
				auth["label"] = label
			}
			if email := str(rawAuth["email"]); email != "" {
				auth["email"] = email
			}
			if typ := str(rawAuth["type"]); typ != "" {
				auth["type"] = typ
			}
		}
	} else if statusErr == nil && strings.TrimSpace(statusOut) != "" {
		lower := strings.ToLower(statusOut)
		if strings.Contains(lower, "not logged in") || strings.Contains(lower, "not authenticated") {
			auth["status"] = "unauthenticated"
		} else if strings.Contains(lower, "logged in") || strings.Contains(lower, "authenticated") {
			auth["status"] = "authenticated"
		}
	}
	snapshot["auth"] = auth

	baseModels := []map[string]any{fxDefaultModel()}
	probeCtx, cancel = context.WithTimeout(ctx, m.config.ProbeTimeout)
	modelsOut, modelsErr := collect(probeCtx, cfg, m.config.BaseDir, []string{"models", "--json"})
	cancel()
	if modelsErr == nil {
		var payload map[string]any
		if json.Unmarshal([]byte(strings.TrimSpace(modelsOut)), &payload) == nil {
			seen := map[string]bool{"default": true}
			addID := func(id, name string) {
				id = strings.TrimSpace(id)
				if id == "" || seen[id] {
					return
				}
				seen[id] = true
				if name == "" {
					name = id
				}
				baseModels = append(baseModels, map[string]any{
					"slug":              id,
					"name":              name,
					"isCustom":          false,
					"supportsReasoning": true,
					"capabilities": map[string]any{
						"optionDescriptors": []any{fxEffortDescriptor()},
					},
				})
			}
			if ids, ok := payload["ids"].([]any); ok {
				for _, entry := range ids {
					addID(str(entry), "")
				}
			}
			if models, ok := payload["models"].([]any); ok {
				for _, entry := range models {
					switch v := entry.(type) {
					case string:
						addID(v, "")
					case map[string]any:
						id := str(v["id"])
						if id == "" {
							id = str(v["slug"])
						}
						name := str(v["name"])
						if name == "" {
							name = str(v["displayName"])
						}
						addID(id, name)
					}
				}
			}
		}
	}
	baseModels = MergeModels(baseModels, modelCfg["models"])
	snapshot["models"] = MergeModels(baseModels, modelCfg["customModels"])

	if auth["status"] == "unauthenticated" {
		snapshot["status"] = "warning"
		snapshot["message"] = "provider is not authenticated"
	} else if statusErr != nil && auth["status"] == "unknown" {
		snapshot["status"] = "warning"
		snapshot["message"] = "local auth status unavailable"
	}
}
