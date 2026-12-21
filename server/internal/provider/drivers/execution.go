// Package drivers shares execution capabilities between selection and dispatch.
package drivers

func SupportsExecution(driver string) bool {
	return driver == "codex" || driver == "claudeAgent" || driver == "antigravity" || driver == "pi"
}
