package provider

import "t3lite.local/server/internal/provider/drivers"

// ACP can continue a known session without a local transcript reader.
func supportsNativeHistory(driver string) bool {
	return driver == "codex" || driver == "claudeAgent" || driver == "pi"
}

// Capabilities describes this Go adapter, not everything its underlying CLI can
// do. A verified native head fork is an optimization, not arbitrary native history access.
// A fresh map is returned so a persisted session cannot mutate another instance.
func Capabilities(driver string) map[string]any {
	groups := map[string][]string{
		"sessions":      {"supportsMultipleProviderThreadsPerSession", "supportsModelSwitchInSession", "supportsProviderSwitchingViaHandoff", "supportsRuntimeModeSwitchInSession", "pendingRequestsSurviveRestart"},
		"threads":       {"canCreateEmptyThread", "canReadThreadSnapshot", "canRollbackThread", "canForkThread", "canForkFromTurn", "canForkWhileSourceRunning", "canForkFromSubagentThread", "exposesNativeThreadId"},
		"turns":         {"supportsNativeGoals", "exposesNativeTurnId", "emitsTurnStarted", "emitsTurnCompleted", "supportsInterrupt", "supportsNativeResume", "supportsActiveSteering", "activeSteeringInterruptsTools", "activeSteeringAcceptsAttachments", "activeSteeringDuringCompaction", "supportsSteeringByInterruptRestart", "supportsQueuedMessages"},
		"streaming":     {"streamsAssistantText", "streamsReasoning", "streamsToolOutput", "streamsPlanText", "emitsMessageCompleted"},
		"tools":         {"exposesToolItemIds", "emitsToolStarted", "emitsToolCompleted", "emitsToolOutput", "supportsMcpTools", "supportsDynamicToolCallbacks", "supportsBackgroundWait"},
		"approvals":     {"supportsCommandApproval", "supportsFileReadApproval", "supportsFileChangeApproval", "supportsApplyPatchApproval", "approvalsHaveNativeRequestIds", "approvalCallbacksAreLiveOnly", "approvalsCanOriginateFromSubagents"},
		"planning":      {"emitsPlanUpdated", "emitsTodoList", "emitsProposedPlan", "supportsStructuredQuestions", "planDeltasHaveItemIds"},
		"subagents":     {"supportsSubagents", "exposesSubagentThreadIds", "emitsSubagentLifecycle", "canWaitForSubagents", "canCloseSubagents", "canForkSubagentThread"},
		"context":       {"acceptsSystemContext", "acceptsDeveloperContext", "acceptsSyntheticUserContext", "canGenerateSummaries", "canConsumeHandoffSummaries", "supportsDeltaHandoff", "supportsFullThreadHandoff"},
		"checkpointing": {"appCanCheckpointFilesystem", "supportsNestedCheckpointScopes", "providerCanRollbackConversation", "providerRollbackReturnsSnapshot", "providerCanReadConversationSnapshot"},
	}
	caps := map[string]any{}
	for group, keys := range groups {
		values := map[string]any{}
		for _, key := range keys {
			values[key] = false
		}
		caps[group] = values
	}
	obj(caps["turns"])["terminalStatusQuality"] = "none"
	obj(caps["context"])["maxRecommendedHandoffChars"] = nil
	caps["identity"] = map[string]any{"nativeThreadIds": "none", "nativeTurnIds": "none", "nativeItemIds": "none", "nativeRequestIds": "none"}
	caps["runtimePolicy"] = map[string]any{"enforcement": "client-boundary"}
	if !supported(driver) {
		return caps
	}
	enable := func(group string, keys ...string) {
		for _, key := range keys {
			obj(caps[group])[key] = true
		}
	}
	if drivers.SupportsExecution(driver) {
		enable("sessions", "supportsProviderSwitchingViaHandoff")
	}
	enable("threads", "exposesNativeThreadId")
	enable("turns", "emitsTurnStarted", "emitsTurnCompleted", "supportsInterrupt", "supportsQueuedMessages")
	obj(caps["turns"])["terminalStatusQuality"] = "strong"
	enable("streaming", "streamsAssistantText", "streamsReasoning")
	enable("tools", "exposesToolItemIds", "emitsToolStarted", "emitsToolCompleted", "emitsToolOutput", "supportsMcpTools")
	enable("approvals", "supportsCommandApproval", "supportsFileChangeApproval", "approvalsHaveNativeRequestIds", "approvalCallbacksAreLiveOnly", "approvalsCanOriginateFromSubagents")
	enable("planning", "supportsStructuredQuestions")
	enable("context", "acceptsSyntheticUserContext", "supportsFullThreadHandoff")
	caps["identity"] = map[string]any{"nativeThreadIds": "strong", "nativeTurnIds": "none", "nativeItemIds": "strong", "nativeRequestIds": "strong"}
	caps["runtimePolicy"] = map[string]any{"enforcement": "native"}
	if driver == "codex" || driver == "claudeAgent" {
		enable("subagents", "supportsSubagents", "emitsSubagentLifecycle")
		if driver == "claudeAgent" {
			enable("subagents", "canCloseSubagents")
		}
		enable("turns", "supportsActiveSteering", "activeSteeringAcceptsAttachments")
	}
	switch driver {
	case "codex":
		enable("streaming", "streamsPlanText", "emitsMessageCompleted")
		enable("planning", "emitsPlanUpdated", "emitsTodoList", "emitsProposedPlan", "planDeltasHaveItemIds")
		enable("turns", "exposesNativeTurnId", "supportsSteeringByInterruptRestart")
		obj(caps["identity"])["nativeTurnIds"] = "strong"
		enable("streaming", "streamsToolOutput")
		enable("approvals", "supportsApplyPatchApproval")
		enable("context", "acceptsSystemContext", "acceptsDeveloperContext")
	case "pi":
		enable("sessions", "supportsModelSwitchInSession")
		enable("turns", "supportsActiveSteering", "activeSteeringAcceptsAttachments")
		enable("streaming", "streamsToolOutput", "emitsMessageCompleted")
		caps["runtimePolicy"] = map[string]any{"enforcement": "client-boundary"}
	case "antigravity":
		enable("streaming", "streamsToolOutput")
		enable("approvals", "supportsFileReadApproval")
	case "grok":
		enable("sessions", "supportsModelSwitchInSession")
		enable("turns", "supportsActiveSteering")
		enable("streaming", "streamsToolOutput", "emitsMessageCompleted")
		enable("approvals", "supportsFileReadApproval")
	case "kiro":
		enable("sessions", "supportsModelSwitchInSession")
		enable("turns", "supportsActiveSteering")
		enable("streaming", "streamsToolOutput", "emitsMessageCompleted")
		enable("approvals", "supportsFileReadApproval")
	case "fx", "acpRegistry":
		enable("sessions", "supportsModelSwitchInSession")
		enable("streaming", "streamsToolOutput", "emitsMessageCompleted")
		enable("approvals", "supportsFileReadApproval")
	case "opencode":
		enable("sessions", "supportsModelSwitchInSession")
		enable("turns", "supportsActiveSteering", "activeSteeringAcceptsAttachments")
		enable("streaming", "streamsToolOutput", "emitsMessageCompleted")
		enable("approvals", "supportsFileReadApproval")
		enable("planning", "emitsTodoList")
	case "muse":
		enable("sessions", "supportsModelSwitchInSession")
		enable("turns", "exposesNativeTurnId", "supportsActiveSteering")
		obj(caps["identity"])["nativeTurnIds"] = "strong"
		enable("streaming", "streamsToolOutput", "emitsMessageCompleted")
		enable("approvals", "supportsFileReadApproval")
	case "cursor":
		enable("sessions", "supportsModelSwitchInSession")
		enable("turns", "supportsActiveSteering")
		enable("streaming", "streamsToolOutput", "emitsMessageCompleted")
		enable("approvals", "supportsFileReadApproval")
	default:
		enable("approvals", "supportsFileReadApproval")
	}
	return caps
}
