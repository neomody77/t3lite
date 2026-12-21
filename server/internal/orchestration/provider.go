package orchestration

import "t3lite.local/server/internal/store"

func (e *Engine) recordSession(tx *store.Tx, p, r, data Object) error {
	thread := Obj(p["thread"])
	threadID, runID := Text(thread["id"]), Text(r["id"])
	driver := Text(data["driver"])
	if driver == "" {
		driver = Text(r["providerInstanceId"])
	}
	nativeID := Text(data["nativeThreadId"])
	if nativeID == "" {
		nativeID = Text(data["resumeId"])
	}
	if nativeID != "" {
		p["nativeResumeId"] = nativeID
		p["nativeResumeInstance"] = r["providerInstanceId"]
	}
	caps := Obj(data["capabilities"])
	if len(caps) == 0 {
		return nil
	}
	sessionID := "provider-session:" + runID
	session := Object{"id": sessionID, "driver": driver, "providerInstanceId": r["providerInstanceId"], "status": "running", "cwd": data["cwd"], "model": Obj(r["modelSelection"])["model"], "capabilities": caps, "createdAt": Now(), "updatedAt": Now(), "lastError": nil}
	upsert(p, "providerSessions", session)
	if err := emit(tx, threadID, "provider-session.attached", session); err != nil {
		return err
	}
	providerThreadID := "provider-thread:" + Text(r["providerInstanceId"]) + ":" + nativeID
	if nativeID == "" {
		providerThreadID = "provider-thread:" + runID
	}
	var nativeRef any
	if nativeID != "" {
		nativeRef = Object{"driver": driver, "nativeId": nativeID, "strength": "strong"}
	}
	pt := find(p, "providerThreads", providerThreadID)
	if pt == nil {
		pt = Object{"id": providerThreadID, "driver": driver, "providerInstanceId": r["providerInstanceId"], "providerSessionId": sessionID, "appThreadId": threadID, "ownerNodeId": r["rootNodeId"], "nativeThreadRef": nativeRef, "nativeConversationHeadRef": nil, "status": "active", "firstRunOrdinal": r["ordinal"], "lastRunOrdinal": r["ordinal"], "handoffIds": []any{}, "forkedFrom": nil, "pendingBackgroundTasks": []any{}, "createdAt": Now(), "updatedAt": Now()}
	} else {
		pt["providerSessionId"] = sessionID
		pt["status"] = "active"
		pt["lastRunOrdinal"] = r["ordinal"]
		pt["updatedAt"] = Now()
	}
	upsert(p, "providerThreads", pt)
	if err := emit(tx, threadID, "provider-thread.updated", pt); err != nil {
		return err
	}
	if h := find(p, "contextHandoffs", Text(r["contextHandoffId"])); h != nil && h["targetRunId"] == runID && h["toProviderThreadId"] != providerThreadID {
		h["toProviderThreadId"], h["updatedAt"] = providerThreadID, Now()
		if err := emit(tx, threadID, "context-handoff.updated", h); err != nil {
			return err
		}
		if item := find(p, "turnItems", "handoff:"+runID); item != nil {
			item["toProviderThreadId"], item["providerThreadId"], item["updatedAt"] = providerThreadID, providerThreadID, Now()
			if err := putItem(tx, p, item); err != nil {
				return err
			}
		}
	}
	r["providerThreadId"] = providerThreadID
	thread["activeProviderThreadId"] = providerThreadID
	attemptID, ordinal, reason := nextAttempt(p, r)
	attempt := Object{"id": attemptID, "nativeThreadId": nativeID, "runId": runID, "attemptOrdinal": ordinal, "rootNodeId": r["rootNodeId"], "providerInstanceId": r["providerInstanceId"], "providerThreadId": providerThreadID, "providerTurnId": nil, "reason": reason, "status": "running", "startedAt": Now(), "completedAt": nil, "startedModes": Object{"runtimeMode": thread["runtimeMode"], "interactionMode": thread["interactionMode"]}}
	upsert(p, "attempts", attempt)
	r["activeAttemptId"] = attemptID
	if ordinal > 1 {
		r["status"] = "running"
	}
	if err := emit(tx, threadID, "run-attempt.created", attempt); err != nil {
		return err
	}
	if err := emit(tx, threadID, "run.updated", r); err != nil {
		return err
	}
	return emit(tx, threadID, "thread.metadata-updated", thread)
}
func (e *Engine) recordTurnStart(tx *store.Tx, p, r, data Object) error {
	threadID := Text(Obj(p["thread"])["id"])
	ptID := Text(r["providerThreadId"])
	if ptID == "" {
		return nil
	}
	pt := find(p, "providerThreads", ptID)
	// A resumable target that accepted the input already owns this context,
	// even if the user subsequently stops the turn. Init alone is insufficient.
	if h := Obj(p["providerHandoff"]); h["runId"] == r["id"] && h["targetInstanceId"] == r["providerInstanceId"] && Text(Obj(pt["nativeThreadRef"])["nativeId"]) != "" {
		delete(p, "providerHandoff")
	}
	driver := Text(pt["driver"])
	var nativeRef any
	if id := Text(data["nativeTurnId"]); id != "" {
		nativeRef = Object{"driver": driver, "nativeId": id, "strength": "strong"}
	}
	turnID := "provider-turn:" + attemptKey(r)
	turn := Object{"id": turnID, "providerThreadId": ptID, "nodeId": r["rootNodeId"], "runAttemptId": r["activeAttemptId"], "nativeTurnRef": nativeRef, "ordinal": r["ordinal"], "status": "running", "startedAt": Now(), "completedAt": nil, "model": Obj(r["modelSelection"])["model"]}
	upsert(p, "providerTurns", turn)
	if err := emit(tx, threadID, "provider-turn.updated", turn); err != nil {
		return err
	}
	if a := find(p, "attempts", Text(r["activeAttemptId"])); a != nil {
		a["providerTurnId"] = turnID
		if err := emit(tx, threadID, "run-attempt.updated", a); err != nil {
			return err
		}
	}
	if n := find(p, "nodes", Text(r["rootNodeId"])); n != nil {
		n["providerThreadId"] = ptID
		n["providerTurnId"] = turnID
		return emit(tx, threadID, "node.updated", n)
	}
	return nil
}
func (e *Engine) finishProviderRecords(tx *store.Tx, p, r Object, status string, runErr error) error {
	threadID, runID := Text(Obj(p["thread"])["id"]), Text(r["id"])
	if session := find(p, "providerSessions", "provider-session:"+runID); session != nil {
		session["status"] = "stopped"
		session["updatedAt"] = Now()
		if runErr != nil {
			session["lastError"] = runErr.Error()
		}
		if err := emit(tx, threadID, "provider-session.updated", session); err != nil {
			return err
		}
	}
	if thread := find(p, "providerThreads", Text(r["providerThreadId"])); thread != nil {
		thread["status"] = "idle"
		thread["updatedAt"] = Now()
		if err := emit(tx, threadID, "provider-thread.updated", thread); err != nil {
			return err
		}
	}
	if turn := find(p, "providerTurns", "provider-turn:"+attemptKey(r)); turn != nil {
		turn["status"] = status
		turn["completedAt"] = Now()
		if err := emit(tx, threadID, "provider-turn.updated", turn); err != nil {
			return err
		}
	}
	if attempt := find(p, "attempts", Text(r["activeAttemptId"])); attempt != nil {
		attempt["status"] = status
		attempt["completedAt"] = Now()
		if err := emit(tx, threadID, "run-attempt.updated", attempt); err != nil {
			return err
		}
	}
	for _, v := range Arr(p["runtimeRequests"]) {
		request := Obj(v)
		native := Obj(Obj(p["nativeRequests"])[Text(request["id"])])
		if request["status"] == "pending" && native["runId"] == runID {
			request["status"] = "cancelled"
			request["resolvedAt"] = Now()
			if err := emit(tx, threadID, "runtime-request.updated", request); err != nil {
				return err
			}
		}
	}
	return nil
}
