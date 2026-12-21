package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

type acpRegistryReceipt struct {
	AgentID        string `json:"agentId"`
	Version        string `json:"version"`
	Command        string `json:"command"`
	ExecutablePath string `json:"executablePath"`
}

func stringSliceFromAny(raw any) []string {
	switch v := raw.(type) {
	case []string:
		return append([]string(nil), v...)
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

func acpRegistryPlatformKey() string {
	osName := map[string]string{"darwin": "darwin", "linux": "linux", "windows": "windows"}[runtime.GOOS]
	archName := map[string]string{"arm64": "aarch64", "amd64": "x86_64"}[runtime.GOARCH]
	if osName == "" || archName == "" {
		return runtime.GOOS + "-" + runtime.GOARCH
	}
	return osName + "-" + archName
}

func readACPRegistryAgent(baseDir, agentID string) map[string]any {
	raw, err := os.ReadFile(filepath.Join(baseDir, "userdata", "cache", "acp-registry", "registry.json"))
	if err != nil {
		return nil
	}
	var index map[string]any
	if json.Unmarshal(raw, &index) != nil {
		return nil
	}
	agents, ok := index["agents"].([]any)
	if !ok {
		return nil
	}
	for _, entry := range agents {
		m := obj(entry)
		if m != nil && str(m["id"]) == agentID {
			return m
		}
	}
	return nil
}

func mergeEnvSlice(base []string, extra map[string]any) []string {
	if len(extra) == 0 {
		return base
	}
	envMap := make(map[string]string, len(base)+len(extra))
	order := make([]string, 0, len(base)+len(extra))
	for _, entry := range base {
		if k, v, ok := strings.Cut(entry, "="); ok {
			if _, exists := envMap[k]; !exists {
				order = append(order, k)
			}
			envMap[k] = v
		}
	}
	for k, v := range extra {
		if s, ok := v.(string); ok && k != "" {
			if _, exists := envMap[k]; !exists {
				order = append(order, k)
			}
			envMap[k] = s
		}
	}
	out := make([]string, 0, len(order))
	for _, k := range order {
		out = append(out, k+"="+envMap[k])
	}
	return out
}

func (m *Manager) resolveACPRegistryLaunch(cfg instanceConfig) (binary string, args []string, env []string, version string, err error) {
	source := strings.TrimSpace(str(cfg.raw["source"]))
	agentID := strings.TrimSpace(str(cfg.raw["agentId"]))
	commandPath := strings.TrimSpace(str(cfg.raw["commandPath"]))
	commandArgs := stringSliceFromAny(cfg.raw["commandArgs"])
	distribution := strings.ToLower(strings.TrimSpace(str(cfg.raw["distribution"])))
	if distribution == "" {
		distribution = "auto"
	}
	env = append([]string(nil), cfg.env...)

	if commandPath != "" || source == "local" {
		target := commandPath
		if target == "" {
			target = cfg.binary
		}
		if target == "" {
			return "", nil, nil, "", fmt.Errorf("ACP registry local agent requires commandPath")
		}
		if strings.ContainsAny(target, "/\\") || strings.HasPrefix(target, "~") {
			target = m.path(target)
		}
		args = append(args, commandArgs...)
		args = append(args, cfg.args...)
		return target, args, env, "", nil
	}

	if agentID == "" {
		return "", nil, nil, "", fmt.Errorf("ACP registry agent requires agentId or commandPath")
	}

	agentEntry := readACPRegistryAgent(m.config.BaseDir, agentID)
	distObj := obj(agentEntry["distribution"])
	if ver := str(agentEntry["version"]); ver != "" {
		version = ver
	}

	receiptPath := filepath.Join(m.config.BaseDir, "userdata", "cache", "acp-registry", "go-binary-installs", agentID+".json")
	if (distribution == "auto" || distribution == "binary") {
		if raw, readErr := os.ReadFile(receiptPath); readErr == nil {
			var receipt acpRegistryReceipt
			if json.Unmarshal(raw, &receipt) == nil && receipt.ExecutablePath != "" {
				if info, statErr := os.Stat(receipt.ExecutablePath); statErr == nil && !info.IsDir() {
					if receipt.Version != "" {
						version = receipt.Version
					}
					binDist := obj(distObj["binary"])
					platDist := obj(binDist[acpRegistryPlatformKey()])
					args = append(args, stringSliceFromAny(platDist["args"])...)
					args = append(args, commandArgs...)
					args = append(args, cfg.args...)
					env = mergeEnvSlice(env, obj(platDist["env"]))
					return receipt.ExecutablePath, args, env, version, nil
				}
			}
		}
	}

	if distribution == "auto" || distribution == "npx" {
		if npxDist := obj(distObj["npx"]); npxDist != nil {
			if pkg := strings.TrimSpace(str(npxDist["package"])); pkg != "" {
				args = append(args, "-y", pkg)
				args = append(args, stringSliceFromAny(npxDist["args"])...)
				args = append(args, commandArgs...)
				args = append(args, cfg.args...)
				env = mergeEnvSlice(env, obj(npxDist["env"]))
				return "npx", args, env, version, nil
			}
		}
	}

	if distribution == "auto" || distribution == "uvx" {
		if uvxDist := obj(distObj["uvx"]); uvxDist != nil {
			if pkg := strings.TrimSpace(str(uvxDist["package"])); pkg != "" {
				args = append(args, pkg)
				args = append(args, stringSliceFromAny(uvxDist["args"])...)
				args = append(args, commandArgs...)
				args = append(args, cfg.args...)
				env = mergeEnvSlice(env, obj(uvxDist["env"]))
				return "uvx", args, env, version, nil
			}
		}
	}

	return "", nil, nil, "", fmt.Errorf("ACP registry agent %q is not installed; install it from the ACP Registry or set commandPath", agentID)
}

func acpRegistryFlavor(cfg instanceConfig, prefixArgs []string) acpFlavor {
	preferredAuthID := strings.TrimSpace(str(cfg.raw["authMethodId"]))
	return acpFlavor{
		driver:      "acpRegistry",
		displayName: "ACP Registry",
		startArgs: func(_ instanceConfig) []string {
			return append([]string(nil), prefixArgs...)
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
		preferAuthMethod: func(_ instanceConfig, available []string) string {
			if preferredAuthID != "" && hasString(available, preferredAuthID) {
				return preferredAuthID
			}
			if len(available) > 0 {
				return available[0]
			}
			return ""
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

func (m *Manager) runACPRegistry(ctx context.Context, req Request, cfg instanceConfig, run *activeRun, emit eventSink) error {
	binary, prefixArgs, env, _, err := m.resolveACPRegistryLaunch(cfg)
	if err != nil {
		return err
	}
	resolvedCfg := cfg
	resolvedCfg.binary = binary
	resolvedCfg.env = env
	return m.runACP(ctx, req, resolvedCfg, run, emit, acpRegistryFlavor(cfg, prefixArgs))
}

func (m *Manager) probeACPRegistrySnapshot(ctx context.Context, _ string, cfg instanceConfig, modelCfg, snapshot map[string]any) {
	binary, _, env, version, err := m.resolveACPRegistryLaunch(cfg)
	if err != nil {
		snapshot["installed"] = false
		snapshot["status"] = "warning"
		snapshot["message"] = err.Error()
		return
	}
	resolvedPath := binary
	if filepath.IsAbs(binary) {
		info, statErr := os.Stat(binary)
		if statErr != nil || info.IsDir() {
			snapshot["installed"] = false
			snapshot["status"] = "warning"
			snapshot["message"] = fmt.Sprintf("ACP executable not found: %s", binary)
			return
		}
	} else {
		looked, lookErr := exec.LookPath(binary)
		if lookErr != nil {
			snapshot["installed"] = false
			snapshot["status"] = "warning"
			snapshot["message"] = fmt.Sprintf("ACP executable not found on PATH: %s", binary)
			return
		}
		resolvedPath = looked
	}
	snapshot["installed"] = true
	snapshot["status"] = "ready"
	snapshot["auth"] = map[string]any{"status": "authenticated"}
	if version != "" {
		snapshot["version"] = version
	} else {
		probeCfg := cfg
		probeCfg.binary = resolvedPath
		probeCfg.env = env
		probeCtx, cancel := context.WithTimeout(ctx, m.config.ProbeTimeout)
		verOut, verErr := collect(probeCtx, probeCfg, m.config.BaseDir, []string{"--version"})
		cancel()
		if verErr == nil {
			if parsed := versionPattern.FindString(verOut); parsed != "" {
				snapshot["version"] = parsed
			}
		}
	}
	baseModels := MergeModels(nil, modelCfg["models"])
	snapshot["models"] = MergeModels(baseModels, modelCfg["customModels"])
}
