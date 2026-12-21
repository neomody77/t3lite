// Package drivers shares execution capabilities between selection and dispatch.
package drivers

func SupportsExecution(driver string) bool {
	switch driver {
	case "codex", "claudeAgent", "antigravity", "pi", "grok", "kiro", "fx", "acpRegistry", "opencode", "muse", "cursor":
		return true
	default:
		return false
	}
}
