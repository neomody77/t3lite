package migrate

import (
	"fmt"
	"strings"
	"time"
)

// Node persists *Json codecs, whose top-level dates are strings, not epoch millis.
var requiredFields = map[string]string{
	"thread":           "id projectId title providerInstanceId modelSelection runtimeMode interactionMode branch worktreePath activeProviderThreadId lineage forkedFrom createdBy creationSource createdAt updatedAt archivedAt settledOverride settledAt lastVisitedAt deletedAt",
	"runs":             "id threadId ordinal providerInstanceId modelSelection providerThreadId userMessageId rootNodeId activeAttemptId status requestedAt startedAt completedAt checkpointId contextHandoffId",
	"attempts":         "id runId attemptOrdinal rootNodeId providerInstanceId providerThreadId providerTurnId reason status startedAt completedAt",
	"nodes":            "id threadId runId parentNodeId rootNodeId kind status countsForRun providerThreadId providerTurnId nativeItemRef runtimeRequestId checkpointScopeId startedAt completedAt",
	"subagents":        "id threadId runId parentNodeId origin createdBy driver providerInstanceId providerThreadId childThreadId nativeTaskRef prompt title model status result startedAt completedAt updatedAt",
	"providerSessions": "id driver providerInstanceId status cwd model capabilities createdAt updatedAt lastError extensionStatuses",
	"providerThreads":  "id driver providerInstanceId providerSessionId appThreadId ownerNodeId nativeThreadRef nativeConversationHeadRef status firstRunOrdinal lastRunOrdinal handoffIds forkedFrom createdAt updatedAt",
	"providerTurns":    "id providerThreadId nodeId runAttemptId nativeTurnRef ordinal status startedAt completedAt",
	"runtimeRequests":  "id nodeId providerTurnId nativeRequestRef kind status responseCapability createdAt resolvedAt",
	"messages":         "id threadId runId nodeId createdBy creationSource role text attachments streaming createdAt updatedAt",
	"plans":            "id threadId runId nodeId kind status",
	"turnItems":        "id threadId runId nodeId providerThreadId providerTurnId nativeItemRef parentItemId ordinal status title startedAt completedAt updatedAt type",
	"checkpointScopes": "id threadId runId nodeId parentScopeId providerThreadId kind ordinalWithinParent advancesAppRunCount cwd createdAt",
	"checkpoints":      "id threadId scopeId runId nodeId parentCheckpointId ordinalWithinScope appRunOrdinal ref status files capturedAt",
	"contextHandoffs":  "id threadId targetRunId fromProviderThreadIds toProviderThreadId coveredRunOrdinals strategy status summaryMessageId summaryText createdByProviderInstanceId createdAt updatedAt",
	"contextTransfers": "id type sourceThreadId targetThreadId sourcePoint basePoint sourceProviderInstanceId targetProviderInstanceId targetRunId status resolution createdBy error createdAt updatedAt consumedAt",
}

var dateFields = map[string]string{
	"thread":           "createdAt updatedAt archivedAt settledAt unsettledAt snoozedUntil snoozedAt lastSnoozeWakeAt pinnedAt autoSettleDisabledAt lastVisitedAt deletedAt",
	"runs":             "requestedAt startedAt completedAt workStartedAt",
	"attempts":         "startedAt completedAt",
	"nodes":            "startedAt completedAt",
	"subagents":        "startedAt completedAt updatedAt",
	"providerSessions": "createdAt updatedAt",
	"providerThreads":  "createdAt updatedAt",
	"providerTurns":    "startedAt completedAt",
	"runtimeRequests":  "createdAt resolvedAt",
	"messages":         "createdAt updatedAt",
	"turnItems":        "startedAt completedAt updatedAt unresponsiveAt",
	"checkpointScopes": "createdAt",
	"checkpoints":      "capturedAt",
	"contextHandoffs":  "createdAt updatedAt",
	"contextTransfers": "createdAt updatedAt consumedAt",
}

var nullableFields = map[string]string{
	"thread":           "branch worktreePath activeProviderThreadId forkedFrom archivedAt settledOverride settledAt lastVisitedAt deletedAt",
	"runs":             "providerThreadId rootNodeId activeAttemptId startedAt completedAt checkpointId contextHandoffId",
	"attempts":         "providerTurnId startedAt completedAt",
	"nodes":            "runId parentNodeId providerThreadId providerTurnId nativeItemRef runtimeRequestId checkpointScopeId startedAt completedAt",
	"subagents":        "runId providerThreadId childThreadId nativeTaskRef title model result startedAt completedAt",
	"providerSessions": "model lastError",
	"providerThreads":  "providerSessionId appThreadId ownerNodeId nativeThreadRef nativeConversationHeadRef firstRunOrdinal lastRunOrdinal forkedFrom",
	"providerTurns":    "runAttemptId nativeTurnRef startedAt completedAt",
	"runtimeRequests":  "providerTurnId nativeRequestRef resolvedAt",
	"messages":         "runId nodeId",
	"plans":            "runId",
	"turnItems":        "runId nodeId providerThreadId providerTurnId nativeItemRef parentItemId title startedAt completedAt",
	"checkpointScopes": "runId parentScopeId providerThreadId",
	"checkpoints":      "runId parentCheckpointId appRunOrdinal",
	"contextHandoffs":  "summaryMessageId createdByProviderInstanceId",
	"contextTransfers": "basePoint sourceProviderInstanceId targetProviderInstanceId targetRunId resolution error consumedAt",
}
var statuses = map[string]string{
	"runs":             "preparing queued starting running waiting completed interrupted failed cancelled rolled_back",
	"attempts":         "pending running completed interrupted failed cancelled superseded",
	"nodes":            "idle pending running waiting completed interrupted failed cancelled rolled_back",
	"subagents":        "idle pending running waiting completed failed cancelled interrupted",
	"providerSessions": "starting ready running waiting stopped error",
	"providerThreads":  "not_loaded idle active archived closed error",
	"providerTurns":    "pending running completed interrupted failed cancelled",
	"runtimeRequests":  "pending resolved expired cancelled",
	"plans":            "draft active completed superseded",
	"turnItems":        "idle pending running waiting completed failed cancelled interrupted",
	"checkpoints":      "ready missing error stale",
	"contextHandoffs":  "pending ready failed superseded",
	"contextTransfers": "pending resolved_native resolved_portable failed consumed superseded",
}

func containsWord(words, word string) bool { return strings.Contains(" "+words+" ", " "+word+" ") }

func validatePayload(field string, p object) error {
	for _, key := range strings.Fields(requiredFields[field]) {
		v, ok := p[key]
		if !ok {
			return fmt.Errorf("missing required field in %s: %s", field, key)
		}
		if v == nil && !containsWord(nullableFields[field], key) {
			return fmt.Errorf("null required field in %s: %s", field, key)
		}
	}
	if allowed := statuses[field]; allowed != "" && !containsWord(allowed, text(p["status"])) {
		return fmt.Errorf("invalid status in %s", field)
	}
	for _, key := range strings.Fields(dateFields[field]) {
		v, exists := p[key]
		if !exists {
			continue
		}
		if v == nil {
			switch key {
			case "createdAt", "updatedAt", "requestedAt", "capturedAt", "workStartedAt", "unresponsiveAt":
				return fmt.Errorf("null date in %s: %s", field, key)
			}
			continue
		}
		if _, err := time.Parse(time.RFC3339Nano, text(v)); err != nil {
			return fmt.Errorf("invalid date in %s: %s", field, key)
		}
	}
	for _, key := range []string{"attachments", "files", "fromProviderThreadIds", "handoffIds", "extensionStatuses", "pendingBackgroundTasks"} {
		if v, ok := p[key]; ok {
			if _, ok = v.([]any); !ok {
				return fmt.Errorf("invalid array in %s: %s", field, key)
			}
		}
	}
	for _, key := range []string{"modelSelection", "modelSelectionOverride"} {
		if p[key] != nil {
			if err := normalizeSelection(p[key]); err != nil {
				return fmt.Errorf("invalid model selection in %s", field)
			}
		}
	}
	return nil
}

func normalizeSelection(v any) error {
	m := obj(v)
	if m == nil {
		return fmt.Errorf("invalid model selection")
	}
	if _, ok := m["instanceId"]; !ok {
		m["instanceId"] = m["provider"]
	}
	if text(m["instanceId"]) == "" || text(m["model"]) == "" {
		return fmt.Errorf("invalid model selection")
	}
	if m["options"] == nil {
		delete(m, "options")
	}
	return nil
}
