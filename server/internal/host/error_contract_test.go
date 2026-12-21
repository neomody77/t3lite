package host

import (
	"errors"
	"testing"
)

type wireFailure struct{ value Object }

func (e wireFailure) Error() string        { return "fixture failure" }
func (e wireFailure) Wire() map[string]any { return e.value }

func TestHostFailuresUseDeclaredErrorTags(t *testing.T) {
	s := &Server{Config: Config{BaseDir: "/isolated-test"}}
	cases := map[string]string{
		"orchestration.getThreadProjection":      "OrchestrationV2GetThreadProjectionError",
		"orchestration.getTurnItem":              "OrchestrationV2GetThreadProjectionError",
		"orchestration.subscribeThread":          "OrchestrationV2GetThreadProjectionError",
		"orchestration.getArchivedShellSnapshot": "OrchestrationV2GetShellSnapshotError",
		"orchestration.getThreadFamily":          "OrchestrationV2GetShellSnapshotError",
		"orchestration.getWorktreeThreadIds":     "OrchestrationV2GetShellSnapshotError",
		"orchestration.getOlderSettledThreads":   "OrchestrationV2GetShellSnapshotError",
		"orchestration.getThreadTitles":          "OrchestrationV2GetShellSnapshotError",
		"orchestration.subscribeShell":           "OrchestrationV2GetShellSnapshotError",
		"subscribeAuthAccess":                    "AuthAccessStreamError",
	}
	for method, tag := range cases {
		value := s.rpcError(method, Object{"threadId": "missing"}, errors.New("missing fixture"))
		if value["_tag"] != tag || value["message"] != "missing fixture" {
			t.Fatalf("%s: %v", method, value)
		}
	}
	for _, method := range []string{"orchestration.searchThread", "orchestration.searchThreadStream"} {
		value := s.rpcError(method, Object{"threadId": "missing"}, errors.New("search fixture"))
		cause, ok := value["cause"].(map[string]any)
		if value["_tag"] != "OrchestrationV2SearchThreadError" || !ok || cause["message"] != "search fixture" {
			t.Fatalf("%s omitted its required defect cause: %v", method, value)
		}
	}
	for _, method := range []string{"server.updateSettings", "server.getSettings", "server.getConfig", "subscribeServerConfig", "server.runStorageCleanup"} {
		value := s.rpcError(method, Object{}, errors.New("fixture"))
		if value["_tag"] != "ServerSettingsError" || !validSettingsErrorOperation(value["operation"]) {
			t.Fatalf("%s: %v", method, value)
		}
	}
}

func TestUnexpectedErrorsDoNotInventBusinessTags(t *testing.T) {
	s := &Server{}
	for _, method := range []string{"attachments.delete", "server.getDatabaseStorage", "subscribeTerminalMetadata", "server.probe", "server.refreshProviders"} {
		if value := s.rpcError(method, Object{}, errors.New("unexpected failure")); value != nil {
			t.Fatalf("%s invented a business error: %v", method, value)
		}
	}
	if value := s.rpcError("attachments.delete", Object{}, wireFailure{Object{"_tag": "ServerSettingsError", "operation": "cleanup"}}); value != nil {
		t.Fatalf("infallible delete leaked an undeclared error: %v", value)
	}
	if value := s.rpcError("subscribeTerminalMetadata", Object{}, wireFailure{Object{"_tag": "TerminalNotRunningError", "category": "manager_closed"}}); value != nil {
		t.Fatalf("metadata subscription leaked an undeclared terminal error: %v", value)
	}
}

func TestSettingsWireOperationCorrectionPreservesValidDetails(t *testing.T) {
	s := &Server{}
	original := Object{"_tag": "ServerSettingsError", "operation": "cleanup", "settingsPath": "/fixture"}
	corrected := s.rpcError("server.runStorageCleanup", Object{}, wireFailure{original})
	if corrected["operation"] != "write-file" || original["operation"] != "cleanup" {
		t.Fatalf("invalid operation or mutated original: %v / %v", corrected, original)
	}
	valid := Object{"_tag": "ServerSettingsError", "operation": "read-provider-history", "settingsPath": "/fixture"}
	if value := s.rpcError("server.updateSettings", Object{}, wireFailure{valid}); value["operation"] != "read-provider-history" {
		t.Fatalf("lost specific valid operation: %v", value)
	}
}
