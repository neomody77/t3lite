package provider

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

type terminalEnvironmentError struct{ cause error }

func (e *terminalEnvironmentError) Error() string {
	return "provider terminal configuration could not be resolved"
}
func (e *terminalEnvironmentError) Unwrap() error { return e.cause }

// TerminalEnvironment only resolves configuration. It never probes a binary,
// reads native histories, resolves secret references, or starts a provider.
// Configured variables override input, then the driver-specific home wins.
func (m *Manager) TerminalEnvironment(ctx context.Context, id string, instance map[string]any, input map[string]string) (map[string]string, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if len(instance) == 0 || instance["enabled"] == false || obj(instance["config"])["enabled"] == false {
		return nil, false, nil
	}
	prepared := cloneMap(instance)
	configured := map[string]string{}
	switch values := instance["environment"].(type) {
	case []any:
		entries := []any{}
		for _, v := range values {
			entry := obj(v)
			if entry["secret"] != nil || entry["valueRedacted"] == true {
				continue
			}
			value, ok := entry["value"].(string)
			if !ok {
				continue
			}
			name := str(entry["name"])
			configured[name] = value
			entries = append(entries, map[string]any{"name": name, "value": value})
		}
		prepared["environment"] = entries
	case map[string]any:
		for name, v := range values {
			value, ok := v.(string)
			if !ok {
				return nil, true, &terminalEnvironmentError{errors.New("provider environment has an unresolved value")}
			}
			configured[name] = value
		}
	case nil:
	default:
		return nil, true, &terminalEnvironmentError{errors.New("invalid provider environment shape")}
	}
	resolved, err := m.resolve(id, prepared)
	if err != nil {
		return nil, true, &terminalEnvironmentError{err}
	}
	env := map[string]string{}
	for k, v := range input {
		env[k] = v
	}
	resolvedEnv := map[string]string{}
	for _, entry := range resolved.env {
		if k, v, ok := strings.Cut(entry, "="); ok {
			resolvedEnv[k] = v
		}
	}
	for name := range configured {
		value := resolvedEnv[name]
		switch name {
		case "CODEX_HOME", "CLAUDE_CONFIG_DIR", "GROK_HOME", "PI_CODING_AGENT_DIR", "KIRO_HOME", "FX_HOME", "OPENCODE_CONFIG_DIR", "MUSE_HOME", "CURSOR_CONFIG_DIR":
			value = expandHome(value)
		}
		env[name] = value
	}
	if resolved.home != "" {
		switch resolved.driver {
		case "codex":
			env["CODEX_HOME"] = resolved.home
		case "claudeAgent":
			env["CLAUDE_CONFIG_DIR"] = resolved.home
		case "pi":
			env["PI_CODING_AGENT_DIR"] = resolved.home
		case "grok":
			env["GROK_HOME"] = resolved.home
		case "kiro":
			env["KIRO_HOME"] = resolved.home
		case "fx":
			env["FX_HOME"] = resolved.home
		case "opencode":
			env["OPENCODE_CONFIG_DIR"] = resolved.home
		case "muse":
			env["MUSE_HOME"] = resolved.home
		case "cursor":
			env["CURSOR_CONFIG_DIR"] = resolved.home
		}
	}
	if filepath.IsAbs(resolved.binary) {
		path := env["PATH"]
		if path == "" {
			path = os.Getenv("PATH")
		}
		directory := filepath.Dir(resolved.binary)
		if path == "" {
			env["PATH"] = directory
		} else {
			env["PATH"] = directory + string(os.PathListSeparator) + path
		}
	}
	return env, true, nil
}
