package orchestration

import (
	"errors"
	"time"

	"t3lite.local/server/internal/sharing/lifecycle"
	"t3lite.local/server/internal/store"
)

// Only the command which actually commits may tear down a live process or file.
// A receipt replay must not stop work created after an unarchive.
type retiredThreads struct {
	ids         []string
	attachments []string
}

func hasLiveDelegation(p Object) bool {
	for _, raw := range Arr(p["subagents"]) {
		agent := Obj(raw)
		if agent["origin"] == "app_owned" && activeRetainedWork(Text(agent["status"])) {
			return true
		}
	}
	return false
}

func (e *Engine) changeThreadLifecycle(tx *store.Tx, p, cmd Object, retired *retiredThreads) error {
	kind := Text(cmd["type"])
	t := Obj(p["thread"])
	id := Text(t["id"])
	prior := t["archivedAt"]
	if kind == "thread.archive" && (prior != nil || hasLiveDelegation(p)) {
		return errors.New("thread already archived or has active delegated work")
	}
	if kind == "thread.unarchive" && prior == nil {
		return errors.New("thread is not archived")
	}
	stamp := Now()
	if err := e.transitionThread(tx, p, kind, stamp, Text(cmd["commandId"]), retired); err != nil {
		return err
	}
	childIDs, err := tx.SideChatIDs(id)
	if err != nil {
		return err
	}
	for _, childID := range childIDs {
		if childID == id {
			continue
		}
		child, err := tx.Get("thread", childID)
		if err != nil {
			return err
		}
		ct := Obj(child["thread"])
		if kind == "thread.archive" && (ct["archivedAt"] != nil || hasLiveDelegation(child)) {
			continue
		}
		if kind == "thread.unarchive" && (ct["archivedAt"] == nil || parseTime(ct["archivedAt"]).Before(parseTime(prior))) {
			continue
		}
		if err = e.transitionThread(tx, child, kind, stamp, Text(cmd["commandId"])+":"+childID, retired); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) transitionThread(tx *store.Tx, p Object, kind, stamp, commandID string, retired *retiredThreads) error {
	t := Obj(p["thread"])
	id := Text(t["id"])
	event := "thread.unarchived"
	if kind == "thread.unarchive" {
		t["archivedAt"] = nil
	} else {
		deleting := kind == "thread.delete"
		retired.attachments = append(retired.attachments, lifecycle.Close(t)...)
		retired.ids = append(retired.ids, id)
		for _, v := range Arr(p["runs"]) {
			run := Obj(v)
			if !isLive(Text(run["status"])) {
				continue
			}
			status := "cancelled"
			if !deleting && run["status"] != "queued" && run["status"] != "preparing" {
				status = "interrupted"
			}
			if err := e.forceSettleRun(tx, p, run, status); err != nil {
				return err
			}
		}
		for _, v := range Arr(p["runtimeRequests"]) {
			request := Obj(v)
			if request["status"] != "pending" {
				continue
			}
			request["status"], request["resolvedAt"] = "cancelled", stamp
			if err := emit(tx, id, "runtime-request.updated", request); err != nil {
				return err
			}
		}
		for _, v := range Arr(p["providerSessions"]) {
			session := Obj(v)
			if session["status"] == "error" && !deleting {
				continue
			}
			linked := false
			for _, pt := range Arr(p["providerThreads"]) {
				if Obj(pt)["providerSessionId"] == session["id"] {
					linked = true
					break
				}
			}
			if session["status"] == "stopped" && !linked {
				continue
			}
			if err := e.detachCoreSession(tx, p, session, commandID); err != nil {
				return err
			}
		}
		delete(p, "preferredQueuedRunId")
		delete(p, "usageRecoveryRunId")
		if recovery := Obj(t["limitRecovery"]); len(recovery) > 0 {
			recovery["autoResume"], recovery["snooze"] = false, false
		}
		t["titleRegeneration"] = nil
		p["promptSuggestion"] = nil
		if deleting {
			t["deletedAt"] = stamp
			event = "thread.deleted"
		} else {
			t["archivedAt"] = stamp
			event = "thread.archived"
		}
	}
	t["updatedAt"] = stamp
	if err := emit(tx, id, event, t); err != nil {
		return err
	}
	return persist(tx, p)
}

func (e *Engine) cancelQueued(tx *store.Tx, p, run Object) error {
	if run == nil || run["status"] != "queued" {
		return errors.New("queued run not found")
	}
	if err := e.forceSettleRun(tx, p, run, "cancelled"); err != nil {
		return err
	}
	if lifecycle.CancelSend(p, run, Text(run["completedAt"])) {
		return emit(tx, Text(run["threadId"]), "thread.guest-share-updated", Obj(p["thread"]))
	}
	return nil
}

func snoozeThread(p, cmd Object) error {
	if !parseTime(cmd["snoozedUntil"]).After(time.Now()) {
		return errors.New("snooze time must be in the future")
	}
	for _, v := range Arr(p["runtimeRequests"]) {
		r := Obj(v)
		if r["status"] == "pending" && r["kind"] != "user_input" {
			return errors.New("thread has a pending approval")
		}
	}
	for _, r := range coreQueueOrder(p) {
		m := find(p, "messages", Text(r["userMessageId"]))
		if m["notification"] == nil && m["delegatedCompletion"] == nil && !coreUsageHolds(p, queuedInstance(p, r)) {
			return errors.New("thread has a queued run")
		}
	}
	t := Obj(p["thread"])
	t["snoozedUntil"], t["snoozedAt"] = cmd["snoozedUntil"], Now()
	if recovery := Obj(t["limitRecovery"]); len(recovery) > 0 {
		recovery["snooze"] = false
	}
	return nil
}

func wakeThread(t Object, stamp any) {
	if t["snoozedUntil"] != nil {
		t["lastSnoozeWakeAt"] = stamp
	}
	t["snoozedUntil"], t["snoozedAt"] = nil, nil
}
