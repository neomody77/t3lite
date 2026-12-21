package migrate

func fixturePayloads() map[string][]object {
	selection := object{"instanceId": "codex", "model": "test-model", "options": object{"effort": "low"}}
	thread := object{
		"id": "thread", "projectId": "project", "title": "Synthetic thread", "providerInstanceId": "codex", "modelSelection": selection,
		"createdBy": "user", "creationSource": "web", "runtimeMode": "full-access", "interactionMode": "default",
		"branch": "fixture-branch", "worktreePath": nil, "activeProviderThreadId": "provider-thread",
		"lineage": object{"parentThreadId": nil, "relationshipToParent": nil, "rootThreadId": "thread"}, "forkedFrom": nil,
		"createdAt": stamp, "updatedAt": stamp, "archivedAt": nil, "deletedAt": nil,
	}
	fork := clone(thread)
	fork["id"] = "fork"
	fork["title"] = "Synthetic fork"
	fork["createdAt"] = "2026-01-03T00:00:00Z"
	fork["lineage"] = object{"parentThreadId": "thread", "relationshipToParent": "fork", "rootThreadId": "thread"}
	fork["forkedFrom"] = object{"type": "run", "threadId": "thread", "runId": "run-done"}
	run := object{
		"id": "run-done", "threadId": "thread", "ordinal": 1, "providerInstanceId": "codex", "modelSelection": selection,
		"providerThreadId": "provider-thread", "userMessageId": "message", "rootNodeId": "node", "activeAttemptId": "attempt",
		"status": "completed", "requestedAt": stamp, "startedAt": stamp, "completedAt": stamp, "checkpointId": "checkpoint", "contextHandoffId": "handoff",
	}
	active := clone(run)
	active["id"] = "run-active"
	active["ordinal"] = 3
	active["status"] = "running"
	active["completedAt"] = nil
	rolled := clone(run)
	rolled["id"] = "run-rolled"
	rolled["ordinal"] = 2
	rolled["status"] = "rolled_back"
	queued := clone(run)
	queued["id"] = "run-queued"
	queued["ordinal"] = 4
	queued["status"] = "queued"
	queued["startedAt"] = nil
	queued["completedAt"] = nil
	attempt := object{
		"id": "attempt", "runId": "run-active", "attemptOrdinal": 1, "rootNodeId": "node", "providerInstanceId": "codex",
		"providerThreadId": "provider-thread", "providerTurnId": "provider-turn", "reason": "initial", "status": "running", "startedAt": stamp, "completedAt": nil,
	}
	oldAttempt := clone(attempt)
	oldAttempt["id"] = "attempt-superseded"
	oldAttempt["attemptOrdinal"] = 2
	oldAttempt["status"] = "superseded"
	node := object{
		"id": "node", "threadId": "thread", "runId": "run-active", "parentNodeId": nil, "rootNodeId": "node", "kind": "root_turn",
		"status": "running", "countsForRun": true, "providerThreadId": "provider-thread", "providerTurnId": "provider-turn",
		"nativeItemRef": nil, "runtimeRequestId": "request", "checkpointScopeId": "scope", "startedAt": stamp, "completedAt": nil,
	}
	subagent := object{
		"id": "subagent", "threadId": "thread", "runId": "run-active", "parentNodeId": "node", "origin": "provider_native", "createdBy": "agent",
		"driver": "codex", "providerInstanceId": "codex", "providerThreadId": "provider-thread", "childThreadId": "fork", "nativeTaskRef": nil,
		"prompt": "synthetic delegated prompt", "title": "Synthetic work", "model": nil, "status": "running", "result": nil, "startedAt": stamp, "completedAt": nil, "updatedAt": stamp,
	}
	session := object{
		"id": "session", "driver": "codex", "providerInstanceId": "codex", "status": "running", "cwd": "/offline/workspace", "model": "test-model",
		"capabilities": fixtureCapabilities(), "createdAt": stamp, "updatedAt": stamp, "lastError": nil,
	}
	providerThread := object{
		"id": "provider-thread", "driver": "codex", "providerInstanceId": "codex", "providerSessionId": "session", "appThreadId": "thread", "ownerNodeId": "node",
		"nativeThreadRef": object{"driver": "codex", "nativeId": "synthetic-native-thread", "strength": "strong"}, "nativeConversationHeadRef": nil, "status": "active",
		"firstRunOrdinal": 1, "lastRunOrdinal": 3, "handoffIds": []any{"handoff"}, "forkedFrom": nil, "createdAt": stamp, "updatedAt": stamp,
	}
	turn := object{
		"id": "provider-turn", "providerThreadId": "provider-thread", "nodeId": "node", "runAttemptId": "attempt", "nativeTurnRef": nil,
		"ordinal": 1, "status": "running", "startedAt": stamp, "completedAt": nil,
	}
	request := object{
		"id": "request", "nodeId": "node", "providerTurnId": "provider-turn", "nativeRequestRef": nil, "kind": "user_input", "status": "pending",
		"responseCapability": object{"type": "live", "providerSessionId": "session"}, "createdAt": stamp, "resolvedAt": nil,
	}
	message := object{
		"id": "message", "threadId": "thread", "runId": "run-done", "nodeId": "node", "createdBy": "user", "creationSource": "web", "role": "user",
		"text": "synthetic historical message", "attachments": []any{}, "streaming": false, "createdAt": "2026-01-02T03:04:06Z", "updatedAt": stamp,
	}
	answer := clone(message)
	answer["id"] = "answer"
	answer["runId"] = "run-active"
	answer["role"] = "assistant"
	answer["text"] = "synthetic streaming answer"
	answer["streaming"] = true
	answer["createdAt"] = stamp
	plan := object{"id": "plan", "threadId": "thread", "runId": "run-done", "nodeId": "node", "status": "completed", "kind": "proposed_plan", "markdown": "Synthetic plan body"}
	user := fixtureItem("user-item", "user_message", 1)
	user["createdBy"] = "user"
	user["creationSource"] = "web"
	user["messageId"] = "message"
	user["inputIntent"] = "turn_start"
	user["text"] = "synthetic historical message"
	user["attachments"] = []any{}
	command := fixtureItem("command-item", "command_execution", 2)
	command["input"] = "printf fixture"
	command["output"] = "synthetic tool output preserved"
	command["exitCode"] = 0
	rolledItem := clone(user)
	rolledItem["id"] = "rolled-item"
	rolledItem["runId"] = "run-rolled"
	rolledItem["ordinal"] = 3
	assistant := fixtureItem("answer-item", "assistant_message", 4)
	assistant["runId"] = "run-active"
	assistant["messageId"] = "answer"
	assistant["text"] = "synthetic streaming answer"
	assistant["streaming"] = true
	assistant["status"] = "running"
	queuedItem := clone(user)
	queuedItem["id"] = "queued-item"
	queuedItem["runId"] = "run-queued"
	queuedItem["inputIntent"] = "queued_turn"
	queuedItem["ordinal"] = 5
	interrupt := fixtureItem("superseded-interrupt", "run_interrupt_result", 6)
	interrupt["runId"] = "run-active"
	interrupt["requestedRunId"] = "run-active"
	interrupt["message"] = "Synthetic interrupted attempt"
	scope := object{
		"id": "scope", "threadId": "thread", "runId": "run-done", "nodeId": "node", "parentScopeId": nil, "providerThreadId": "provider-thread", "kind": "root_run",
		"ordinalWithinParent": 0, "advancesAppRunCount": true, "cwd": "/offline/workspace", "createdAt": stamp,
	}
	checkpoint := object{
		"id": "checkpoint", "threadId": "thread", "scopeId": "scope", "runId": "run-done", "nodeId": "node", "parentCheckpointId": nil, "ordinalWithinScope": 1, "appRunOrdinal": 1,
		"ref": "refs/t3/checkpoints/synthetic", "status": "ready", "files": []any{object{"path": "file.txt", "kind": "modified", "additions": 1, "deletions": 0}}, "capturedAt": stamp,
	}
	handoff := object{
		"id": "handoff", "threadId": "thread", "targetRunId": "run-done", "fromProviderThreadIds": []any{"provider-thread"}, "toProviderThreadId": "provider-thread",
		"coveredRunOrdinals": object{"from": 1, "to": 1}, "strategy": "full_thread_summary", "status": "ready", "summaryMessageId": nil, "summaryText": "Synthetic handoff summary",
		"createdByProviderInstanceId": nil, "createdAt": stamp, "updatedAt": stamp,
		"history": object{"messages": []any{}, "coverage": "synthetic history", "omittedItems": 0},
	}
	transfer := object{
		"id": "transfer", "type": "fork", "sourceThreadId": "thread", "targetThreadId": "fork", "sourcePoint": object{"threadId": "thread", "runId": "run-done"},
		"basePoint": nil, "sourceProviderInstanceId": "codex", "targetProviderInstanceId": "codex", "targetRunId": nil, "status": "consumed",
		"resolution": object{"strategy": "portable_context", "contextHandoffId": "handoff"}, "createdBy": "user", "error": nil, "createdAt": stamp, "updatedAt": stamp, "consumedAt": stamp,
	}
	return map[string][]object{
		"thread": {thread, fork}, "runs": {run, rolled, active, queued}, "attempts": {attempt, oldAttempt}, "nodes": {node}, "subagents": {subagent},
		"providerSessions": {session}, "providerThreads": {providerThread}, "providerTurns": {turn}, "runtimeRequests": {request}, "messages": {answer, message},
		"plans": {plan}, "turnItems": {user, command, rolledItem, assistant, queuedItem, interrupt}, "checkpointScopes": {scope}, "checkpoints": {checkpoint}, "contextHandoffs": {handoff}, "contextTransfers": {transfer},
	}
}

func fixtureItem(id, kind string, ordinal int) object {
	return object{
		"id": id, "threadId": "thread", "runId": "run-done", "nodeId": "node", "providerThreadId": "provider-thread", "providerTurnId": "provider-turn",
		"nativeItemRef": nil, "parentItemId": nil, "ordinal": ordinal, "status": "completed", "title": nil, "startedAt": stamp, "completedAt": stamp, "updatedAt": stamp, "type": kind,
	}
}

func fixtureCapabilities() object {
	fields := map[string][]string{
		"sessions":      {"supportsMultipleProviderThreadsPerSession", "supportsModelSwitchInSession", "supportsProviderSwitchingViaHandoff", "supportsRuntimeModeSwitchInSession", "pendingRequestsSurviveRestart"},
		"threads":       {"canCreateEmptyThread", "canReadThreadSnapshot", "canRollbackThread", "canForkThread", "canForkFromTurn", "canForkWhileSourceRunning", "canForkFromSubagentThread", "exposesNativeThreadId"},
		"turns":         {"exposesNativeTurnId", "emitsTurnStarted", "emitsTurnCompleted", "supportsInterrupt", "supportsNativeResume", "supportsActiveSteering", "supportsSteeringByInterruptRestart", "supportsQueuedMessages"},
		"streaming":     {"streamsAssistantText", "streamsReasoning", "streamsToolOutput", "streamsPlanText", "emitsMessageCompleted"},
		"tools":         {"exposesToolItemIds", "emitsToolStarted", "emitsToolCompleted", "emitsToolOutput", "supportsMcpTools", "supportsDynamicToolCallbacks"},
		"approvals":     {"supportsCommandApproval", "supportsFileReadApproval", "supportsFileChangeApproval", "supportsApplyPatchApproval", "approvalsHaveNativeRequestIds", "approvalCallbacksAreLiveOnly", "approvalsCanOriginateFromSubagents"},
		"planning":      {"emitsPlanUpdated", "emitsTodoList", "emitsProposedPlan", "supportsStructuredQuestions", "planDeltasHaveItemIds"},
		"subagents":     {"supportsSubagents", "exposesSubagentThreadIds", "emitsSubagentLifecycle", "canWaitForSubagents", "canCloseSubagents", "canForkSubagentThread"},
		"context":       {"acceptsSystemContext", "acceptsDeveloperContext", "acceptsSyntheticUserContext", "canGenerateSummaries", "canConsumeHandoffSummaries", "supportsDeltaHandoff", "supportsFullThreadHandoff"},
		"checkpointing": {"appCanCheckpointFilesystem", "supportsNestedCheckpointScopes", "providerCanRollbackConversation", "providerRollbackReturnsSnapshot", "providerCanReadConversationSnapshot"},
	}
	out := object{}
	for group, names := range fields {
		m := object{}
		for _, name := range names {
			m[name] = false
		}
		out[group] = m
	}
	obj(out["turns"])["terminalStatusQuality"] = "strong"
	obj(out["context"])["maxRecommendedHandoffChars"] = nil
	out["identity"] = object{"nativeThreadIds": "strong", "nativeTurnIds": "strong", "nativeItemIds": "strong", "nativeRequestIds": "strong"}
	// runtimePolicy intentionally omitted: the migration must materialize the schema default.
	return out
}
