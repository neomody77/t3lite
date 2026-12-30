package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

func kiroDefaultModel() map[string]any {
	return map[string]any{
		"slug":      "default",
		"name":      "Kiro Default",
		"isDefault": true,
		"isCustom":  false,
	}
}

func kiroHasExtensionMethod(initRes map[string]any, method string) bool {
	caps := obj(initRes["agentCapabilities"])
	meta := obj(caps["_meta"])
	kiro := obj(meta["kiro"])
	rawList, ok := kiro["extensionMethods"].([]any)
	if !ok {
		return false
	}
	for _, entry := range rawList {
		if str(entry) == method {
			return true
		}
	}
	return false
}

func kiroACPFlavor() acpFlavor {
	return acpFlavor{
		driver:      "kiro",
		displayName: "Kiro",
		startArgs: func(cfg instanceConfig) []string {
			args := []string{"acp", "--agent-engine=v3", "--auth-method=cli"}
			return append(args, cfg.args...)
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
		supportsLoadSession:   true,
		supportsResumeSession: true,
		configureSession: func(s *acpSession, req Request, mode string) error {
			if opt, ok := s.findConfigOption("autopilot"); ok {
				want := "off"
				if mode == "full-access" {
					want = "on"
				}
				if str(opt["currentValue"]) != want {
					if err := s.setConfigOption(str(opt["id"]), want); err != nil {
						return err
					}
				}
			}
			if agentMode := strings.TrimSpace(str(req.Options["mode"])); agentMode != "" {
				if opt, ok := s.findConfigOption("mode"); ok {
					vals := s.configOptionValues(opt)
					if len(vals) == 0 || hasString(vals, agentMode) {
						if err := s.setConfigOption(str(opt["id"]), agentMode); err != nil {
							return err
						}
					}
				}
			}
			if model := modelID(req.Model); model != "" && (s.resumed || model != s.setup.CurrentModelID) {
				if err := s.setModel(model); err != nil {
					return err
				}
			}
			effort := strings.TrimSpace(str(req.Options["reasoningEffort"]))
			if effort == "" {
				effort = strings.TrimSpace(str(req.Options["effort"]))
			}
			if effort != "" {
				if opt, ok := s.findConfigOption("effortLevel", "effort", "thought_level"); ok {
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
		// Kiro's allow_always persists global consent on disk, so only auto-approve allow_once.
		autoApprove: func(runtimeMode string, _ map[string]any, options []acpOption) (string, bool) {
			if runtimeMode != "full-access" {
				return "", false
			}
			if id, ok := pickACPOptionByKinds(options, "allow_once"); ok {
				return id, true
			}
			return "", false
		},
		steerSupported: func(_ string, _ map[string]any) bool { return true },
		steerMethod:    "_session/steer",
		steerBuildParams: func(s *acpSession, raw json.RawMessage) map[string]any {
			return map[string]any{
				"sessionId": s.sessionID,
				"message":   extractSteerText(raw),
			}
		},
		steerResponseOK: func(_ map[string]any) bool { return true },
		handleCustomPrompt: func(s *acpSession, req Request) (bool, error) {
			if strings.TrimSpace(req.Prompt) != "/compact" {
				return false, nil
			}
			if !kiroHasExtensionMethod(s.initResult, "_kiro/session/compact") {
				return false, nil
			}
			_, err := s.call("_kiro/session/compact", map[string]any{"sessionId": s.sessionID})
			return true, err
		},
	}
}

func (m *Manager) runKiro(ctx context.Context, req Request, cfg instanceConfig, run *activeRun, emit eventSink) error {
	return m.runACP(ctx, req, cfg, run, emit, kiroACPFlavor())
}

func firstJSONObjectLine(output string) map[string]any {
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) == nil {
			return m
		}
	}
	return nil
}

func (m *Manager) probeKiroSnapshot(ctx context.Context, _ string, cfg instanceConfig, modelCfg, snapshot map[string]any) {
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
	whoOut, whoErr := collect(probeCtx, cfg, m.config.BaseDir, []string{"whoami", "--format", "json"})
	cancel()

	auth := map[string]any{"status": "unknown"}
	if info := firstJSONObjectLine(whoOut); info != nil {
		accountType := strings.TrimSpace(str(info["accountType"]))
		email := strings.TrimSpace(str(info["email"]))
		if email != "" {
			auth["email"] = email
		}
		if accountType != "" {
			auth["type"] = accountType
		}
		switch {
		case whoErr == nil && (accountType != "" || email != "" || info["account"] != nil):
			auth["status"] = "authenticated"
		case info["account"] == nil && accountType == "" && email == "":
			auth["status"] = "unauthenticated"
		}
	} else {
		lower := strings.ToLower(whoOut)
		if strings.Contains(lower, "not logged in") || strings.Contains(lower, "not authenticated") || strings.Contains(lower, `"account":null`) {
			auth["status"] = "unauthenticated"
		} else if whoErr == nil && strings.Contains(lower, "logged in") {
			auth["status"] = "authenticated"
		}
	}
	snapshot["auth"] = auth

	baseModels := []map[string]any{kiroDefaultModel()}
	if auth["status"] != "unauthenticated" {
		probeCtx, cancel = context.WithTimeout(ctx, m.config.ProbeTimeout)
		modelsOut, modelsErr := collect(probeCtx, cfg, m.config.BaseDir, []string{"chat", "--list-models", "--format", "json"})
		cancel()
		if modelsErr == nil {
			if payload := firstJSONObjectLine(modelsOut); payload != nil {
				defaultModel := strings.TrimSpace(str(payload["default_model"]))
				if list, ok := payload["models"].([]any); ok {
					for _, entry := range list {
						item := obj(entry)
						if item == nil {
							continue
						}
						slug := strings.TrimSpace(str(item["model_id"]))
						if slug == "" {
							slug = strings.TrimSpace(str(item["id"]))
						}
						if slug == "" {
							continue
						}
						name := strings.TrimSpace(str(item["model_name"]))
						if name == "" {
							name = strings.TrimSpace(str(item["name"]))
						}
						if name == "" {
							name = slug
						}
						m := map[string]any{
							"slug":     slug,
							"name":     name,
							"isCustom": false,
						}
						if desc := strings.TrimSpace(str(item["description"])); desc != "" {
							m["description"] = desc
						}
						if defaultModel != "" && slug == defaultModel {
							m["isDefault"] = true
						}
						baseModels = append(baseModels, m)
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
	} else if whoErr != nil && auth["status"] == "unknown" {
		snapshot["status"] = "warning"
		snapshot["message"] = "local auth status unavailable"
	}
}
