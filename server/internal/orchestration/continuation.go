package orchestration

import (
	"context"
	"errors"
	"strings"
	"time"

	"t3lite.local/server/internal/store"
)

func (e *Engine) releaseBindings(tx *store.Tx, p, cmd Object, workspaceChanged bool) error {
	if workspaceChanged && activeCoreRun(p) != nil {
		return errors.New("stop the running turn before changing its workspace")
	}
	for _, v := range Arr(p["providerSessions"]) {
		session := Obj(v)
		if session["status"] == "stopped" || session["status"] == "error" {
			continue
		}
		if !workspaceChanged && Obj(Obj(session["capabilities"])["sessions"])["supportsRuntimeModeSwitchInSession"] == true {
			continue
		}
		if activeCoreRun(p) != nil {
			return errors.New("stop the running turn before changing its runtime mode")
		}
		for _, binding := range Arr(p["providerThreads"]) {
			pt := Obj(binding)
			if pt["providerSessionId"] == session["id"] && len(Arr(pt["pendingBackgroundTasks"])) > 0 {
				return errors.New("session has running background work")
			}
		}
		if err := e.detachCoreSession(tx, p, session, Text(cmd["commandId"])); err != nil {
			return err
		}
	}
	if workspaceChanged {
		p["workspaceChanged"] = true
		delete(p, "nativeResumeId")
		delete(p, "providerHandoff")
		Obj(p["thread"])["activeProviderThreadId"] = nil
	}
	return nil
}

func pendingRequest(p Object) bool {
	for _, value := range Arr(p["runtimeRequests"]) {
		if Obj(value)["status"] == "pending" {
			return true
		}
	}
	return false
}

func checkContinuation(p, cmd Object) error {
	manual, automatic := Text(cmd["manualContinuationOfRunId"]), Text(cmd["usageLimitContinuationOfRunId"])
	if manual == "" && automatic == "" {
		return nil
	}
	t := Obj(p["thread"])
	latest := coreLatestExecuted(p, "")
	if latest == nil || Text(Obj(cmd["dispatchMode"])["type"]) != "start_immediately" || pendingRequest(p) || t["archivedAt"] != nil || t["deletedAt"] != nil || cmd["deliveryIntent"] != nil {
		return errors.New("thread can no longer be resumed")
	}
	limited := coreUsageHolds(p, Text(latest["providerInstanceId"]))
	if manual != "" {
		// Dispatch can be replayed under a new command ID before the worker starts.
		for _, value := range Arr(p["runs"]) {
			if run := Obj(value); run["status"] == "queued" && run["manualContinuationOfRunId"] == manual {
				return errors.New("manual continuation is already queued")
			}
		}
		if automatic != "" || latest["id"] != manual || (latest["status"] != "interrupted" && !limited) {
			return errors.New("invalid manual continuation source")
		}
		return nil
	}
	recovery := Obj(t["limitRecovery"])
	reset := parseTime(recovery["resetAt"])
	if !limited || latest["id"] != automatic || recovery["autoResume"] != true || recovery["requestId"] != cmd["usageLimitRecoveryRequestId"] || recovery["runId"] != automatic || reset.IsZero() || reset.After(time.Now()) || !reset.Equal(parseTime(latestRootFailure(p, latest)["resetAt"])) || t["settledOverride"] == "settled" || t["providerInstanceId"] != latest["providerInstanceId"] || parseTime(t["snoozedUntil"]).After(time.Now()) {
		return errors.New("usage limit recovery no longer applies")
	}
	return nil
}

func updateRecovery(tx *store.Tx, p, cmd Object) error {
	value, ok := cmd["limitRecovery"]
	if !ok {
		return nil
	}
	t := Obj(p["thread"])
	prior := Obj(t["limitRecovery"])
	next := Obj(value)
	if value != nil {
		run := coreLatestExecuted(p, "")
		reset := parseTime(next["resetAt"])
		if run == nil || run["id"] != next["runId"] || !coreUsageHolds(p, Text(run["providerInstanceId"])) || reset.IsZero() || !reset.Equal(parseTime(latestRootFailure(p, run)["resetAt"])) || !reset.After(parseTime(run["completedAt"])) || pendingRequest(p) || t["settledOverride"] == "settled" || t["archivedAt"] != nil {
			return errors.New("provider limit changed before recovery could be configured")
		}
		recovery := Object{"runId": run["id"], "resetAt": next["resetAt"], "requestId": cmd["commandId"], "autoResume": false, "snooze": false}
		if prior["runId"] == run["id"] && parseTime(prior["resetAt"]).Equal(reset) {
			copyFields(recovery, prior, "autoResume", "snooze")
		}
		copyFields(recovery, next, "autoResume", "snooze")
		if next["snooze"] == true && !reset.After(time.Now()) {
			return errors.New("reset time already passed")
		}
		if recovery["autoResume"] == true {
			if err := tx.Enqueue("limit-resume:"+Text(cmd["commandId"]), "limit-resume", Object{"threadId": t["id"], "requestId": cmd["commandId"], "runId": run["id"], "resetAt": next["resetAt"]}); err != nil {
				return err
			}
		}
		t["limitRecovery"] = recovery
	} else {
		t["limitRecovery"] = nil
	}
	if recovery := Obj(t["limitRecovery"]); recovery["snooze"] == true && parseTime(recovery["resetAt"]).After(time.Now()) {
		t["snoozedAt"], t["snoozedUntil"] = Now(), recovery["resetAt"]
	} else if prior["snooze"] == true && t["snoozedUntil"] != nil && parseTime(t["snoozedUntil"]).Equal(parseTime(prior["resetAt"])) {
		wakeThread(t, Now())
	}
	return nil
}

// A timer is only a wakeup. Revalidate the original request in the same
// transaction that accepts its single continuation and retires the effect.
func (e *Engine) resumeLimited(ctx context.Context, effect store.Effect) error {
	tid := Text(effect.Payload["threadId"])
	cmd := Object{"type": "message.dispatch", "threadId": tid, "commandId": effect.ID, "messageId": effect.ID, "createdBy": "agent", "creationSource": "server", "attachments": []any{}, "text": "Continue where you left off.", "dispatchMode": Object{"type": "start_immediately"}, "usageLimitRecoveryRequestId": effect.Payload["requestId"], "usageLimitContinuationOfRunId": effect.Payload["runId"]}
	_, err := e.Store.Update(ctx, "", nil, func(tx *store.Tx) (any, error) {
		p, err := tx.Get("thread", tid)
		if errors.Is(err, store.ErrNotFound) {
			return nil, tx.CompleteEffect(effect.ID)
		}
		if err != nil {
			return nil, err
		}
		if checkContinuation(p, cmd) == nil {
			if err = e.enqueueMessage(tx, p, cmd); err != nil {
				return nil, err
			}
			if err = persist(tx, p); err != nil {
				return nil, err
			}
		}
		return nil, tx.CompleteEffect(effect.ID)
	})
	return err
}

func seedThreadTitle(tx *store.Tx, p, cmd Object) error {
	seed := strings.TrimSpace(Text(cmd["titleSeed"]))
	t := Obj(p["thread"])
	if seed == "" || len(Arr(p["messages"])) != 0 || t["titleRenamed"] == true {
		return nil
	}
	title := strings.TrimSpace(Text(t["title"]))
	if title != "" && title != "New thread" && t["forkedFrom"] == nil && Obj(t["lineage"])["sideChat"] != true {
		return nil
	}
	t["title"] = seed
	t["updatedAt"] = Now()
	return emit(tx, Text(t["id"]), "thread.metadata-updated", t)
}
