package orchestration

import (
	"errors"

	"t3lite.local/server/internal/store"
)

func waitingForInput(p, run Object) bool {
	if run["completedAt"] != nil {
		return false
	}
	for _, value := range Arr(p["runtimeRequests"]) {
		request := Obj(value)
		if request["status"] == "pending" && find(p, "nodes", Text(request["nodeId"]))["runId"] == run["id"] {
			return true
		}
	}
	return false
}

func queuedInstance(p, run Object) string {
	if find(p, "messages", Text(run["userMessageId"]))["followsThreadSelection"] == true {
		return Text(Obj(Obj(p["thread"])["modelSelection"])["instanceId"])
	}
	return Text(run["providerInstanceId"])
}

func updateQueueHold(tx *store.Tx, p, run Object, hold bool) error {
	if (run["queueHeld"] == true) == hold {
		return nil
	}
	if hold {
		delete(run, "steerWhenReadyRunId")
	}
	run["queueHeld"] = hold
	return emit(tx, Text(Obj(p["thread"])["id"]), "run.updated", run)
}

func (e *Engine) stopThread(tx *store.Tx, p Object) error {
	thread := Obj(p["thread"])
	if recovery := Obj(thread["limitRecovery"]); recovery["autoResume"] == true {
		recovery["autoResume"] = false
		thread["updatedAt"] = Now()
		if err := emit(tx, Text(thread["id"]), "thread.metadata-updated", thread); err != nil {
			return err
		}
	}
	for _, run := range coreQueueOrder(p) {
		msg := find(p, "messages", Text(run["userMessageId"]))
		if msg["notification"] != nil {
			if err := e.cancelQueued(tx, p, run); err != nil {
				return err
			}
		} else if err := updateQueueHold(tx, p, run, true); err != nil {
			return err
		}
	}
	if run := activeCoreRun(p); run != nil {
		return interruptRun(tx, p, Object{"threadId": thread["id"], "runId": run["id"]})
	}
	return nil
}

func interruptRun(tx *store.Tx, p, cmd Object) error {
	active := activeCoreRun(p)
	if active == nil || Text(cmd["runId"]) == "" || active["id"] != cmd["runId"] {
		return errors.New("the targeted run is no longer active")
	}
	// Stop wins even if the runner reports success before cancellation arrives.
	if active["manualContinuationOfRunId"] != nil {
		active["resumeQueuedRunIds"] = []any{}
	}
	if cmd["holdQueue"] == true {
		for _, run := range coreQueueOrder(p) {
			if err := updateQueueHold(tx, p, run, true); err != nil {
				return err
			}
		}
	}
	// Persist the hold before the active run can finish and wake the scheduler.
	return tx.Enqueue(ID(), "interrupt", Object{"threadId": cmd["threadId"], "runId": active["id"]})
}

func heldQueueIDs(p Object, resume bool) []any {
	ids := []any{}
	if resume {
		for _, run := range coreQueueOrder(p) {
			if run["queueHeld"] == true {
				ids = append(ids, run["id"])
			}
		}
	}
	return ids
}

func releaseContinuationQueue(tx *store.Tx, p, run Object) error {
	for _, id := range Arr(run["resumeQueuedRunIds"]) {
		queued := find(p, "runs", Text(id))
		if queued["status"] == "queued" && queued["queueHeld"] == true {
			if err := updateQueueHold(tx, p, queued, false); err != nil {
				return err
			}
		}
	}
	return nil
}

func releaseQueued(tx *store.Tx, p, cmd Object) error {
	if Obj(p["thread"])["archivedAt"] != nil {
		return errors.New("Thread is not active.")
	}
	if cmd["type"] == "prepared-run.release" {
		run := find(p, "runs", Text(cmd["runId"]))
		if run == nil || run["status"] != "queued" || run["queueHeld"] != true {
			return errors.New("prepared run is not held")
		}
		return updateQueueHold(tx, p, run, false)
	}
	// Older clients send queue.resume immediately after the dispatch ACK. Bind
	// it to that continuation, including the gap before the worker starts it.
	latest := coreLatestExecuted(p, "")
	if next := find(p, "runs", Text(p["preferredQueuedRunId"])); next["status"] == "queued" && next["manualContinuationOfRunId"] != nil {
		latest = next
	}
	if latest["manualContinuationOfRunId"] != nil {
		if isLive(Text(latest["status"])) {
			if latest["resumeQueuedRunIds"] == nil {
				latest["resumeQueuedRunIds"] = heldQueueIDs(p, true)
				return emit(tx, Text(cmd["threadId"]), "run.updated", latest)
			}
			return nil
		}
		if cmd["queueOnly"] != true && (latest["status"] != "completed" || latest["resumeQueuedRunIds"] != nil) {
			return errors.New("Resume the queue explicitly after a manual continuation.")
		}
	}
	runs := coreQueueOrder(p)
	if len(runs) > 0 && coreUsageHolds(p, queuedInstance(p, runs[0])) {
		return errors.New("Continue the limited thread before resuming its queue.")
	}
	for _, run := range runs {
		if err := updateQueueHold(tx, p, run, false); err != nil {
			return err
		}
	}
	return nil
}

func canStartQueued(p, run Object) bool {
	if t := Obj(p["thread"]); t["deletedAt"] != nil || t["archivedAt"] != nil {
		return false
	}
	if run["queueHeld"] == true || activeCoreRun(p) != nil {
		return false
	}
	next := nextCoreQueuedRun(p)
	if next == nil || next["id"] != run["id"] {
		return false
	}
	return p["usageRecoveryRunId"] == run["id"] || !coreUsageHolds(p, queuedInstance(p, run))
}
