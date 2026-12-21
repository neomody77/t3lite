package orchestration

import (
	"context"
	"errors"
	"maps"
	"regexp"
	"strings"
	"sync"

	"t3lite.local/server/internal/store"
)

func turnCapabilities(p, run Object) Object {
	pt := find(p, "providerThreads", Text(run["providerThreadId"]))
	session := find(p, "providerSessions", Text(pt["providerSessionId"]))
	return Obj(Obj(session["capabilities"])["turns"])
}

func currentTurn(p, run Object) Object {
	attempt := find(p, "attempts", Text(run["activeAttemptId"]))
	turn := find(p, "providerTurns", Text(attempt["providerTurnId"]))
	if turn["status"] != "running" || turn["runAttemptId"] != run["activeAttemptId"] {
		return nil
	}
	return turn
}

// Match the shared composer rule: an absolute file path is not a slash command.
var slashCommand = regexp.MustCompile(`^/[\w:-]+(?:[\s\p{Z}]|$)`)

func acceptsSteer(caps, message Object) bool {
	return caps["supportsActiveSteering"] == true && (len(Arr(message["attachments"])) == 0 || caps["activeSteeringAcceptsAttachments"] == true)
}

// Match draftModelPickMatchesThread: web can send fastMode=false where mobile omits it.
func sameSteerSelection(left, right Object) bool {
	if Text(left["instanceId"]) == "" || left["instanceId"] != right["instanceId"] || Text(left["model"]) == "" || left["model"] != right["model"] {
		return false
	}
	options := func(selection Object) (Object, bool) {
		values := Object{}
		for _, raw := range Arr(selection["options"]) {
			option := Obj(raw)
			id := Text(option["id"])
			if _, duplicate := values[id]; duplicate || id == "" {
				return nil, false
			}
			switch value := option["value"].(type) {
			case bool, string:
				values[id] = value
			default:
				return nil, false
			}
		}
		if values["fastMode"] == false {
			delete(values, "fastMode")
		}
		return values, true
	}
	a, okA := options(left)
	b, okB := options(right)
	return okA && okB && maps.Equal(a, b)
}

func checkPromotion(p, run, queued, msg Object) error {
	if queued["freshContext"] == true || queued["outputSchema"] != nil || queued["sourcePlanRef"] != nil {
		return errors.New("queued message requires its own turn")
	}
	selection := Obj(queued["modelSelection"])
	if msg["followsThreadSelection"] == true {
		selection = Obj(Obj(p["thread"])["modelSelection"])
	}
	if !sameSteerSelection(selection, Obj(run["modelSelection"])) {
		return errors.New("queued provider, model or options differ from the active run")
	}
	return checkSteerMessage(p, run, msg)
}

const maxPendingSteers = 16

func pendingSteers(p, run Object) int {
	count := 0
	for _, raw := range Arr(p["turnItems"]) {
		item := Obj(raw)
		if item["runId"] == run["id"] && item["status"] == "pending" && (item["inputIntent"] == "steer" || item["inputIntent"] == "promoted_queued_to_steer") {
			count++
		}
	}
	return count
}

func checkSteerMessage(p, run, message Object) error {
	if pendingSteers(p, run) >= maxPendingSteers {
		return errors.New("too many unconfirmed steers for this turn")
	}
	text := strings.TrimSpace(Text(message["text"]))
	task := find(p, "messages", Text(run["userMessageId"]))
	fields := strings.Fields(Text(task["text"]))
	if len(fields) > 0 && (fields[0] == "/compact" || fields[0] == "/logout") {
		return errors.New("message requires a separate turn")
	}
	if len(Arr(message["attachments"])) == 0 && slashCommand.MatchString(text) {
		return errors.New("message requires a separate turn")
	}
	if message["freshContext"] == true || message["outputSchema"] != nil || message["sourcePlanRef"] != nil || message["notification"] != nil || message["scheduledTaskId"] != nil {
		return errors.New("message requires a separate turn")
	}
	if sel := Obj(message["modelSelection"]); len(sel) > 0 && !sameSteerSelection(sel, Obj(run["modelSelection"])) {
		return errors.New("message requires a separate turn")
	}
	return nil
}

// Only auto is a preference. An explicit follow-up must never become a new task.
func (e *Engine) routeFollowUp(tx *store.Tx, p, cmd Object) (handled bool, park string, err error) {
	mode := Obj(cmd["dispatchMode"])
	kind := Text(mode["type"])
	explicit := kind == "steer_active" || kind == "restart_active"
	intent := Text(cmd["deliveryIntent"])
	if !explicit && (kind != "start_immediately" || intent == "") {
		return false, "", nil
	}
	run := activeCoreRun(p)
	if explicit && (run == nil || mode["targetRunId"] != run["id"]) {
		return false, "", errors.New("target run is no longer active")
	}
	strict := explicit || intent == "steer" || intent == "restart"
	if run == nil {
		if strict {
			return false, "", errors.New("target run is no longer active")
		}
		return false, "", nil
	}
	restart := kind == "restart_active" || !explicit && intent == "restart"
	caps := turnCapabilities(p, run)
	if restart && (caps["supportsSteeringByInterruptRestart"] != true || currentTurn(p, run) == nil || run["outputSchema"] != nil || Text(p["nativeResumeId"]) == "") {
		return false, "", errors.New("active turn does not support restart")
	}
	if err := checkSteerMessage(p, run, cmd); err != nil {
		if strict {
			return false, "", err
		}
		return false, "", nil
	}
	if e.Steer == nil || len(caps) > 0 && !acceptsSteer(caps, cmd) {
		if strict {
			return false, "", errors.New("provider cannot steer this message")
		}
		return false, "", nil
	}
	if currentTurn(p, run) == nil {
		if strict {
			return false, Text(run["id"]), nil
		}
		return false, "", nil
	}
	if caps["supportsActiveSteering"] != true {
		if strict {
			return false, "", errors.New("provider steering unavailable")
		}
		return false, "", nil
	}
	m := Object{"id": cmd["messageId"], "role": "user", "text": cmd["text"], "attachments": Arr(cmd["attachments"]), "createdAt": Now(), "createdBy": "user", "creationSource": "web", "streaming": false}
	copyFields(m, cmd, "createdBy", "creationSource", "context", "senderThreadId")
	return true, "", appendSteer(tx, p, run, m, "steer", restart)
}

func appendSteer(tx *store.Tx, p, run, msg Object, intent string, restart bool) error {
	tid, rid, mid := Text(run["threadId"]), Text(run["id"]), Text(msg["id"])
	if pendingSteers(p, run) > 0 {
		replacing, err := tx.RestartPending(rid)
		if err != nil {
			return err
		}
		if restart || replacing {
			return errors.New("cannot overlap restart and steering")
		}
	}
	msg["threadId"], msg["runId"], msg["nodeId"], msg["updatedAt"] = tid, rid, run["rootNodeId"], Now()
	delete(msg, "followsThreadSelection")
	upsert(p, "messages", msg)
	if err := emit(tx, tid, "message.updated", msg); err != nil {
		return err
	}
	item := newItem(p, "item:"+mid, tid, rid, Text(run["rootNodeId"]), "user_message")
	copyFields(item, msg, "text", "context", "createdBy", "creationSource", "attachments")
	item["inputIntent"], item["messageId"], item["status"] = intent, mid, "pending"
	item["providerThreadId"], item["providerTurnId"] = run["providerThreadId"], currentTurn(p, run)["id"]
	if err := putItem(tx, p, item); err != nil {
		return err
	}
	kind := "steer"
	if restart {
		kind = "restart"
	}
	return tx.Enqueue(ID(), kind, Object{"threadId": tid, "runId": rid, "messageId": mid, "turnId": item["providerTurnId"]})
}

func (e *Engine) promoteSteer(tx *store.Tx, p, cmd Object) error {
	run := activeCoreRun(p)
	if run == nil || run["id"] != cmd["targetRunId"] {
		return errors.New("steering target is not active")
	}
	queued, msg, err := coreQueuedUser(p, Text(cmd["queuedRunId"]))
	if err != nil {
		return err
	}
	if e.Steer == nil {
		return errors.New("provider steering unavailable")
	}
	if err := checkPromotion(p, run, queued, msg); err != nil {
		return err
	}
	caps := turnCapabilities(p, run)
	if len(caps) > 0 && !acceptsSteer(caps, msg) {
		return errors.New("provider cannot steer this message")
	}
	tid := Text(run["threadId"])
	if currentTurn(p, run) == nil {
		queued["queueHeld"] = false
		queued["steerWhenReadyRunId"] = run["id"]
		return emit(tx, tid, "run.updated", queued)
	}
	if caps["supportsActiveSteering"] != true {
		return errors.New("provider steering unavailable")
	}
	queued["status"], queued["completedAt"], queued["queuePosition"] = "cancelled", Now(), nil
	delete(queued, "steerWhenReadyRunId")
	if err = emit(tx, tid, "run.updated", queued); err != nil {
		return err
	}
	if node := find(p, "nodes", Text(queued["rootNodeId"])); node != nil {
		node["status"], node["completedAt"] = "cancelled", Now()
		if err = emit(tx, tid, "node.updated", node); err != nil {
			return err
		}
	}
	if err = tx.CompleteEffect(Text(queued["id"])); err != nil {
		return err
	}
	return appendSteer(tx, p, run, msg, "promoted_queued_to_steer", false)
}

// Parked messages are bound to this run. Only an explicit queue action may
// release them as independent work if the provider never accepts the steer.
func (e *Engine) resolveParkedSteers(tx *store.Tx, p, run Object, ready bool) error {
	for _, queued := range coreQueueOrder(p) {
		if queued["steerWhenReadyRunId"] != run["id"] {
			continue
		}
		msg := find(p, "messages", Text(queued["userMessageId"]))
		if ready && queued["queueHeld"] != true && e.Steer != nil && currentTurn(p, run) != nil && acceptsSteer(turnCapabilities(p, run), msg) && checkPromotion(p, run, queued, msg) == nil {
			if err := e.promoteSteer(tx, p, Object{"queuedRunId": queued["id"], "targetRunId": run["id"]}); err != nil {
				return err
			}
			continue
		}
		delete(queued, "steerWhenReadyRunId")
		queued["queueHeld"] = true
		tid := Text(run["threadId"])
		if err := emit(tx, tid, "run.updated", queued); err != nil {
			return err
		}
		notice := newItem(p, "item:steer-error:"+Text(msg["id"]), tid, Text(run["id"]), Text(run["rootNodeId"]), "system_notice")
		notice["message"] = "The active turn could not accept this steer. The message is paused in the queue."
		notice["completedAt"] = Now()
		if err := putItem(tx, p, notice); err != nil {
			return err
		}
	}
	return nil
}

// The protocol reader must stay free to receive the acknowledgement. Serialize
// deliveries per run, without blocking Stop, approvals, or unrelated threads.
func (e *Engine) dispatchSteer(ctx context.Context, effect store.Effect) {
	rid := Text(effect.Payload["runId"])
	if _, busy := e.steering.LoadOrStore(rid, true); busy {
		return
	}
	claimed, err := e.Store.ClaimEffect(ctx, effect.ID)
	if err != nil || !claimed {
		e.steering.Delete(rid)
		return
	}
	if effect.Kind == "restart" {
		if !e.requestRestart(ctx, effect) {
			_ = e.finishSteer(context.WithoutCancel(ctx), effect, false)
		}
		e.steering.Delete(rid)
		return
	}
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		tid, mid := Text(effect.Payload["threadId"]), Text(effect.Payload["messageId"])
		detail, err := e.GetThread(ctx, tid)
		p := Obj(detail["projection"])
		run := activeCoreRun(p)
		msg := find(p, "messages", mid)
		// Release FIFO admission after ordered submission, not after the provider's
		// potentially turn-ending acknowledgement. Legacy adapters release on return.
		submitted := sync.OnceFunc(func() {
			e.steering.Delete(rid)
			select {
			case e.steerReady <- struct{}{}:
			default:
			}
		})
		delivered := false
		if err == nil && e.Steer != nil && run != nil && run["id"] == rid && msg["runId"] == rid && currentTurn(p, run)["id"] == effect.Payload["turnId"] {
			delivered = e.Steer(ctx, RunRequest{OnSteerSubmitted: submitted, ThreadID: tid, RunID: rid, ProviderInstanceID: Text(run["providerInstanceId"]), Prompt: Text(msg["text"]), Context: msg["context"], Attachments: Arr(msg["attachments"])}) == nil
		}
		_ = e.finishSteer(context.WithoutCancel(ctx), effect, delivered)
		submitted()
	}()
}

func (e *Engine) finishSteer(ctx context.Context, effect store.Effect, delivered bool) error {
	tid, mid := Text(effect.Payload["threadId"]), Text(effect.Payload["messageId"])
	_, err := e.Store.Update(ctx, "", nil, func(tx *store.Tx) (any, error) {
		p, err := tx.Get("thread", tid)
		if err != nil {
			return nil, err
		}
		item := find(p, "turnItems", "item:"+mid)
		if item != nil && item["runId"] == effect.Payload["runId"] {
			item["status"], item["completedAt"] = "completed", Now()
			if !delivered {
				item["status"] = "failed"
			}
			if err = putItem(tx, p, item); err != nil {
				return nil, err
			}
			if !delivered {
				notice := newItem(p, "item:steer-error:"+mid, tid, Text(item["runId"]), Text(item["nodeId"]), "system_notice")
				notice["message"] = "Steer delivery could not be confirmed. The message was not retried."
				notice["completedAt"] = Now()
				if err = putItem(tx, p, notice); err != nil {
					return nil, err
				}
			}
			if err = persist(tx, p); err != nil {
				return nil, err
			}
		}
		return nil, tx.CompleteEffect(effect.ID)
	})
	return err
}
