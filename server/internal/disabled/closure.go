package disabled

import (
	"crypto/rand"
	"fmt"
	"runtime"
	"time"
)

const (
	browserDetail    = "Browser automation and remote browser sessions are not supported by this server."
	repositoryDetail = "Source control repository operations are not supported by this server."
	relayDetail      = "T3 Connect relay installation is disabled by this server."
	// This is the target version from shared/relayClient.ts, not an installed binary.
	relayTargetVersion = "2026.10.4"
)

// RequestDefect represents an unavailable operation whose RPC error union has no
// honest business failure. The host must encode RPCDefect as this request's
// Cause.Die, before ordinary typed-error mapping; it must not end the socket.
type RequestDefect struct {
	Method  string
	Message string
}

func (e *RequestDefect) Error() string { return e.Message }
func (e *RequestDefect) RPCDefect() map[string]any {
	return map[string]any{"name": "FeatureUnavailable", "message": e.Message}
}

type closureBehavior uint8

const (
	relayStatus closureBehavior = iota
	repositoryClone
	repositoryPublish
	projectCloneStart
	inactiveClone
	mcpApp
	workflowScript
	stopWorkflow
	previewOpen
	previewSession
	previewClose
	previewList
	previewStopServer
)

// These are product-disabled services. The remaining core, connection, content
// preview, guest and local Git methods deliberately fall through.
var closureUnaryMethods = map[string]closureBehavior{
	"cloud.getRelayClientStatus":      relayStatus,
	"sourceControl.cloneRepository":   repositoryClone,
	"sourceControl.publishRepository": repositoryPublish,
	"projectClone.start":              projectCloneStart,
	"projectClone.cancel":             inactiveClone,
	"projectClone.retry":              inactiveClone,
	"mcpApps.callTool":                mcpApp,
	"mcpApps.toolInfo":                mcpApp,
	"mcpApps.readResource":            mcpApp,
	"mcpApps.updateModelContext":      mcpApp,
	"orchestration.getWorkflowScript": workflowScript,
	"orchestration.stopWorkflow":      stopWorkflow,
	"preview.open":                    previewOpen,
	"preview.resize":                  previewSession,
	"preview.adjust":                  previewSession,
	"preview.close":                   previewClose,
	"preview.list":                    previewList,
	"preview.reportStatus":            previewSession,
	"preview.stopLocalServer":         previewStopServer,
}
var closureStreamMethods = []string{
	"cloud.installRelayClient",
	"subscribeProjectClones",
	"subscribePreviewEvents",
	"subscribeDiscoveredLocalServers",
}

// An empty manager still has a process epoch, shared by every list response.
var previewServerEpoch = rand.Text()

func closureUnary(method string, payload map[string]any) (any, bool, error) {
	kind, ok := closureUnaryMethods[method]
	if !ok {
		return nil, false, nil
	}
	switch kind {
	case relayStatus:
		platform, arch := runtime.GOOS, runtime.GOARCH
		if platform == "windows" {
			platform = "win32"
		}
		if arch == "amd64" {
			arch = "x64"
		}
		if arch == "386" {
			arch = "ia32"
		}
		return map[string]any{"status": "unsupported", "platform": platform, "arch": arch, "version": relayTargetVersion}, true, nil
	case repositoryClone, repositoryPublish, projectCloneStart:
		provider, ok := payload["provider"].(string)
		if !ok || provider == "" {
			provider = "unknown"
		}
		operation := "cloneRepository"
		if kind == repositoryPublish {
			operation = "publishRepository"
		}
		return failure("SourceControlRepositoryError", fmt.Sprintf("Source control repository operation %s failed for %s: %s", operation, provider, repositoryDetail), map[string]any{"provider": provider, "operation": operation, "detail": repositoryDetail})
	case inactiveClone:
		return map[string]any{"applied": false}, true, nil
	case mcpApp:
		return failure("McpAppRequestError", "This thread's provider cannot run MCP app requests.", map[string]any{"threadId": payload["threadId"], "reason": "provider-unsupported"})
	case workflowScript:
		return failure("OrchestrationGetWorkflowScriptError", "Script root unavailable.", map[string]any{"reason": "root-unavailable", "scriptPath": payload["scriptPath"]})
	case stopWorkflow:
		return failure("OrchestrationV2StopWorkflowError", "This workflow has no live provider task.", map[string]any{"threadId": payload["threadId"], "subagentId": payload["subagentId"], "reason": "unavailable"})
	case previewOpen:
		return nil, true, &RequestDefect{Method: method, Message: browserDetail}
	case previewSession:
		return failure("PreviewSessionLookupError", fmt.Sprintf("Unknown preview session: thread=%v, tab=%v", payload["threadId"], payload["tabId"]), map[string]any{"threadId": payload["threadId"], "tabId": payload["tabId"]})
	case previewClose:
		// Closing an empty manager is a real idempotent no-op in the Node service.
		return nil, true, nil
	case previewList:
		return map[string]any{"sessions": []any{}, "serverEpoch": previewServerEpoch, "revision": 0}, true, nil
	case previewStopServer:
		return failure("PreviewStopLocalServerError", "Stopping servers is not supported on this environment's platform.", map[string]any{"reason": "unsupported"})
	default:
		panic("unhandled disabled behavior")
	}
}

func closureStream(method string, _ map[string]any) ([]any, bool, error) {
	switch method {
	case "cloud.installRelayClient":
		_, _, err := failure("RelayClientInstallFailedError", relayDetail, map[string]any{"reason": "managed_by_policy", "message": relayDetail})
		return nil, true, err
	case "subscribeProjectClones":
		// A chunk contains one clone-list value, and that value is an empty array.
		return []any{[]any{}}, true, nil
	case "subscribePreviewEvents":
		return nil, true, nil
	case "subscribeDiscoveredLocalServers":
		// No scanner/proxy is mounted and no URL probing is advertised.
		return []any{map[string]any{"servers": []any{}, "scannedAt": time.Now().UTC().Format(time.RFC3339Nano)}}, true, nil
	default:
		return nil, false, nil
	}
}
