package provider

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	claudeRotateMaxSessionBytes int64 = 24 * 1024 * 1024
	claudeRotateMaxSubagents          = 200
)

// ShouldRotateSession reports whether an upstream provider session has grown too
// large to resume cheaply and should be rotated into a fresh session via handoff.
func ShouldRotateSession(instance map[string]any, resumeID string) (bool, string) {
	if str(instance["driver"]) != "claudeAgent" {
		return false, ""
	}
	configDir := ""
	if env := obj(obj(instance["config"])["env"]); env != nil {
		configDir = strings.TrimSpace(str(env["CLAUDE_CONFIG_DIR"]))
	}
	if configDir == "" {
		configDir = strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR"))
	}
	if configDir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return false, ""
		}
		configDir = filepath.Join(home, ".claude")
	}
	return claudeShouldRotateSession(configDir, resumeID)
}

func claudeShouldRotateSession(configDir, resumeID string) (bool, string) {
	id := strings.TrimSpace(resumeID)
	if id == "" || !claudeChildID.MatchString(id) || configDir == "" {
		return false, ""
	}
	matches, err := filepath.Glob(filepath.Join(configDir, "projects", "*", id+".jsonl"))
	if err != nil || len(matches) == 0 {
		return false, ""
	}
	var maxBytes int64
	var maxSubagents int
	for _, jsonlPath := range matches {
		if info, err := os.Stat(jsonlPath); err == nil && info.Size() > maxBytes {
			maxBytes = info.Size()
		}
		subDir := filepath.Join(strings.TrimSuffix(jsonlPath, ".jsonl"), "subagents")
		if entries, err := os.ReadDir(subDir); err == nil && len(entries) > maxSubagents {
			maxSubagents = len(entries)
		}
	}
	if maxBytes > claudeRotateMaxSessionBytes || maxSubagents > claudeRotateMaxSubagents {
		return true, fmt.Sprintf("%.1f MB, %d subagents", float64(maxBytes)/(1024*1024), maxSubagents)
	}
	return false, ""
}
