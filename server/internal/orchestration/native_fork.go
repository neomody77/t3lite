package orchestration

// Older app-servers may ignore lastTurnId. Only offer the native path for a
// completed head; the adapter must still verify the returned fork boundary.
func captureNativeFork(parent, child Object, throughRunID string) {
	if throughRunID == "" || activeCoreRun(parent) != nil {
		return
	}
	run := find(parent, "runs", throughRunID)
	if run["status"] != "completed" || run["providerThreadId"] != Obj(parent["thread"])["activeProviderThreadId"] {
		return
	}
	pt := find(parent, "providerThreads", Text(run["providerThreadId"]))
	attempt := find(parent, "attempts", Text(run["activeAttemptId"]))
	turn := find(parent, "providerTurns", Text(attempt["providerTurnId"]))
	if pt["driver"] != "codex" || pt["lastRunOrdinal"] != run["ordinal"] || pt["providerInstanceId"] != run["providerInstanceId"] ||
		attempt["runId"] != throughRunID || attempt["status"] != "completed" || attempt["providerThreadId"] != pt["id"] ||
		turn["runAttemptId"] != attempt["id"] || turn["status"] != "completed" || turn["providerThreadId"] != pt["id"] {
		return
	}
	threadRef, turnRef := Obj(pt["nativeThreadRef"]), Obj(turn["nativeTurnRef"])
	for _, ref := range []Object{threadRef, turnRef} {
		if ref["driver"] != "codex" || ref["strength"] != "strong" || Text(ref["nativeId"]) == "" {
			return
		}
	}
	if threadRef["nativeId"] != parent["nativeResumeId"] {
		return
	}
	child["nativeFork"] = Object{"instance": pt["providerInstanceId"], "session": threadRef["nativeId"], "turn": turnRef["nativeId"]}
}

func applyNativeFork(p Object, req *RunRequest, nativePrompt string) {
	source := Obj(p["nativeFork"])
	if req.ResumeID != "" || req.ProviderInstanceID == "" || source["instance"] != req.ProviderInstanceID || Text(source["session"]) == "" || Text(source["turn"]) == "" {
		return
	}
	req.Fork = &NativeFork{SessionID: Text(source["session"]), TurnID: Text(source["turn"]), NativePrompt: nativePrompt}
}
