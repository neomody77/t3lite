package host

import (
	"errors"
	"fmt"
)

var errGitDisabled = errors.New("Git integration is disabled; run Git through the agent CLI or terminal")

type UnsupportedRPCError struct{ Method string }

func (e *UnsupportedRPCError) Error() string {
	return fmt.Sprintf("RPC %s is not implemented by this Go server", e.Method)
}

func settingsErrorOperation(method string) string {
	if method == "server.updateSettings" || method == "server.renameThreadLabel" || method == "server.runStorageCleanup" {
		return "write-file"
	}
	return "read-file"
}

func validSettingsErrorOperation(value any) bool {
	switch value {
	case "normalize", "check-exists", "create-provider-instance", "read-file", "read-provider-history", "read-project-settings", "read-secret", "remove-secret", "remove-stale-secret", "write-secret", "write-secret-provider", "write-file", "prepare-directory", "write-managed-setting", "use-disallowed-provider":
		return true
	default:
		return false
	}
}
