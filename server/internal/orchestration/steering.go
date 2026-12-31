package orchestration

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"regexp"
	"strings"
	"sync"
	"time"

	"t3lite.local/server/internal/store"
)

// ErrSteerNotDelivered means zero bytes were written to the provider CLI, so an auto follow-up may safely queue a new turn.
var ErrSteerNotDelivered = errors.New("provider steering not delivered")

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

func pendingSteersTx(tx *store.Tx, p, run Object, baseOnly bool) (int, error) {
	if !baseOnly {
		return pendingSteers(p, run), nil
	}
	return tx.CountSplitPendingSteers(Text(run["threadId"]), Text(run["id"]))
}

func checkSteerMessageTx(tx *store.Tx, p, run, message Object, baseOnly bool) error {
	cnt, err := pendingSteersTx(tx, p, run, baseOnly)
	if err != nil {
		return err
	}
	if cnt >= maxPendingSteers {
		return errors.New("too many unconfirmed steers for this turn")
	}
	text := strings.TrimSpace(Text(message["text"]))
	var task Object
	if baseOnly {
		tid := Text(run["threadId"])
		if splitMsgs, _ := tx.HasSplitEntityCollection(tid, "messages"); splitMsgs {
			task, _ = tx.GetSplitEntity(tid, "messages", Text(run["userMessageId"]))
		} else {
			task = find(p, "messages", Text(run["userMessageId"]))
		}
	} else {
		task = find(p, "messages", Text(run["userMessageId"]))
	}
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
	sel := Obj(message["modelSelection"])
	if len(sel) == 0 {
		sel = Obj(Obj(p["thread"])["modelSelection"])
	}
	if len(sel) > 0 && !sameSteerSelection(sel, Obj(run["modelSelection"])) {
		return errors.New("message requires a separate turn")
	}
	return nil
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
	sel := Obj(message["modelSelection"])
	if len(sel) == 0 {
		sel = Obj(Obj(p["thread"])["modelSelection"])
	}
	if len(sel) > 0 && !sameSteerSelection(sel, Obj(run["modelSelection"])) {
		return errors.New("message requires a separate turn")
	}
	return nil
}

// Only auto is a preference. An explicit follow-up must never become a new task.
func (e *Engine) routeFollowUp(tx *store.Tx, p, cmd Object) (handled bool, park string, err error) {
	return e.routeFollowUpWithMode(tx, p, cmd, false)
}

func (e *Engine) routeFollowUpWithMode(tx *store.Tx, p, cmd Object, baseOnly bool) (handled bool, park string, err error) {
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
	var caps Object
	if baseOnly {
		tid := Text(run["threadId"])
		if splitSess, _ := tx.HasSplitEntityCollection(tid, "providerSessions"); splitSess {
			pt := find(p, "providerThreads", Text(run["providerThreadId"]))
			if pt != nil {
				if sess, sErr := tx.GetSplitEntity(tid, "providerSessions", Text(pt["providerSessionId"])); sErr == nil && sess != nil {
					caps = Obj(Obj(sess["capabilities"])["turns"])
				}
			}
		}
		if caps == nil {
			caps = turnCapabilities(p, run)
		}
	} else {
		caps = turnCapabilities(p, run)
	}
	if restart && (caps["supportsSteeringByInterruptRestart"] != true || currentTurn(p, run) == nil || run["outputSchema"] != nil || Text(p["nativeResumeId"]) == "") {
		return false, "", errors.New("active turn does not support restart")
	}
	if err := checkSteerMessageTx(tx, p, run, cmd, baseOnly); err != nil {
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
	return true, "", appendSteerWithMode(tx, p, run, m, "steer", restart, !strict, baseOnly)
}

func appendSteer(tx *store.Tx, p, run, msg Object, intent string, restart, fallbackToQueue bool) error {
	return appendSteerWithMode(tx, p, run, msg, intent, restart, fallbackToQueue, false)
}

func appendSteerWithMode(tx *store.Tx, p, run, msg Object, intent string, restart, fallbackToQueue, baseOnly bool) error {
	tid, rid, mid := Text(run["threadId"]), Text(run["id"]), Text(msg["id"])
	cnt, err := pendingSteersTx(tx, p, run, baseOnly)
	if err != nil {
		return err
	}
	if cnt > 0 {
		replacing, err := tx.RestartPending(rid)
		if err != nil {
			return err
		}
		if restart || replacing {
			return errors.New("cannot overlap restart and steering")
		}
	}
	now := Now()
	msg["threadId"], msg["runId"], msg["nodeId"], msg["updatedAt"] = tid, rid, run["rootNodeId"], now
	delete(msg, "followsThreadSelection")
	if baseOnly {
		if splitMsgs, _ := tx.HasSplitEntityCollection(tid, "messages"); splitMsgs {
			if err := tx.UpsertSplitEntity(tid, "messages", msg); err != nil {
				return err
			}
		} else {
			upsert(p, "messages", msg)
		}
	} else {
		upsert(p, "messages", msg)
	}
	if err := emit(tx, tid, "message.updated", msg); err != nil {
		return err
	}
	if baseOnly {
		nextOrd, ordErr := tx.NextSplitTurnItemOrdinal(tid)
		if ordErr != nil {
			return ordErr
		}
		item := Object{
			"id": "item:" + mid, "threadId": tid, "runId": rid, "nodeId": Text(run["rootNodeId"]),
			"providerThreadId": run["providerThreadId"], "providerTurnId": currentTurn(p, run)["id"],
			"nativeItemRef": nil, "parentItemId": nil, "ordinal": nextOrd, "status": "pending",
			"title": nil, "startedAt": now, "completedAt": nil, "updatedAt": now, "type": "user_message",
			"inputIntent": intent, "messageId": mid,
		}
		copyFields(item, msg, "text", "context", "createdBy", "creationSource", "attachments")
		item = store.NormalizeTurnItem(item)
		if err := tx.UpsertSplitTurnItem(tid, item, true); err != nil {
			return err
		}
		if err := emit(tx, tid, "turn-item.updated", item); err != nil {
			return err
		}
		kind := "steer"
		if restart {
			kind = "restart"
		}
		payload := Object{"threadId": tid, "runId": rid, "messageId": mid, "turnId": item["providerTurnId"]}
		if fallbackToQueue && !restart {
			payload["fallbackToQueue"] = true
		}
		return tx.Enqueue(ID(), kind, payload)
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
	payload := Object{"threadId": tid, "runId": rid, "messageId": mid, "turnId": item["providerTurnId"]}
	if fallbackToQueue && !restart {
		payload["fallbackToQueue"] = true
	}
	return tx.Enqueue(ID(), kind, payload)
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
	return appendSteer(tx, p, run, msg, "promoted_queued_to_steer", false, false)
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
		submitted := e.releaseSubmission(rid)
		var steerErr error
		if err != nil {
			steerErr = err
		} else if e.Steer == nil {
			steerErr = errors.New("provider steering unavailable")
		} else if run == nil || run["id"] != rid || msg["runId"] != rid || currentTurn(p, run)["id"] != effect.Payload["turnId"] {
			steerErr = ErrSteerNotDelivered
		} else {
			steerErr = e.Steer(ctx, RunRequest{EffectID: effect.ID, OnSteerSubmitted: submitted, ThreadID: tid, RunID: rid, ProviderInstanceID: Text(run["providerInstanceId"]), Prompt: Text(msg["text"]), Context: msg["context"], Attachments: Arr(msg["attachments"])})
		}
		e.settleControl(ctx, effect, steerErr)
		submitted()
	}()
}

// Only the last claimed steer for each run can still be awaiting submission:
// earlier submissions released the FIFO before the next claim was made.
func (e *Engine) recoverControls(ctx context.Context, effects []store.Effect) {
	last := make(map[string]string)
	for _, effect := range effects {
		if effect.Status == "working" && effect.Kind == "steer" {
			last[Text(effect.Payload["runId"])] = effect.ID
		}
	}
	for _, effect := range effects {
		if effect.Status != "working" || (effect.Kind != "steer" && effect.Kind != "respond") {
			continue
		}
		rid := Text(effect.Payload["runId"])
		submitted := func() {}
		if last[rid] == effect.ID {
			e.steering.Store(rid, true)
			submitted = e.releaseSubmission(rid)
		}
		e.wg.Add(1)
		go func() {
			defer e.wg.Done()
			observeCtx := ctx
			if effect.Kind == "respond" {
				var cancel context.CancelFunc
				observeCtx, cancel = context.WithTimeout(ctx, 5*time.Second)
				defer cancel()
			}
			err := e.ObserveControl(observeCtx, rid, effect.ID, submitted)
			e.settleControl(ctx, effect, err)
			submitted()
		}()
	}
}

func (e *Engine) settleControl(ctx context.Context, effect store.Effect, outcome error) {
	rid := Text(effect.Payload["runId"])
	commitCtx := context.WithoutCancel(ctx)
	err := e.Store.SettleControl(ctx, func() error {
		if effect.Kind == "respond" {
			return e.finishResponse(commitCtx, effect, outcome)
		}
		if outcome == nil {
			return e.finishSteer(commitCtx, effect, true)
		}
		if effect.Payload["fallbackToQueue"] == true && errors.Is(outcome, ErrSteerNotDelivered) {
			if fellBack, err := e.fallbackSteerToRun(commitCtx, effect); err != nil || fellBack {
				return err
			}
		}
		return e.finishSteerWithMessage(commitCtx, effect, false, steerFailureMessage(outcome))
	})
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("orchestration: settle control %s: %v", effect.ID, err)
		}
		return
	}
	if e.AckControl != nil {
		e.AckControl(rid, effect.ID)
	}
}

func (e *Engine) fallbackSteerToRun(ctx context.Context, effect store.Effect) (bool, error) {
	tid, mid := Text(effect.Payload["threadId"]), Text(effect.Payload["messageId"])
	fellBack := false
	_, err := e.Store.Update(ctx, "", nil, func(tx *store.Tx) (any, error) {
		p, err := tx.Get("thread", tid)
		if err != nil {
			return nil, err
		}
		t := Obj(p["thread"])
		if t["deletedAt"] != nil || t["archivedAt"] != nil {
			return nil, nil
		}
		prev := find(p, "runs", Text(effect.Payload["runId"]))
		if prev != nil && prev["forceStopped"] == true {
			return nil, nil
		}
		msg := find(p, "messages", mid)
		if msg == nil {
			fellBack = true
			return nil, tx.CompleteEffect(effect.ID)
		}
		ordinal := len(Arr(p["runs"])) + 1
		runID := fmt.Sprintf("run:thread:%s:ordinal:%d", tid, ordinal)
		nodeID := "node:" + runID + ":root"
		selection := Obj(t["modelSelection"])
		now := Now()
		run := Object{
			"id": runID, "threadId": tid, "ordinal": ordinal,
			"providerInstanceId": selection["instanceId"], "modelSelection": selection,
			"providerThreadId": nil, "userMessageId": mid, "rootNodeId": nodeID,
			"activeAttemptId": nil, "status": "queued", "queuePosition": ordinal,
			"requestedAt": now, "startedAt": nil, "completedAt": nil,
			"checkpointId": nil, "contextHandoffId": nil,
		}
		msg["runId"] = runID
		msg["nodeId"] = nodeID
		msg["updatedAt"] = now
		msg["followsThreadSelection"] = true
		node := newNode(nodeID, tid, runID, nodeID, "root_turn")
		node["status"] = "pending"
		upsert(p, "runs", run)
		upsert(p, "messages", msg)
		upsert(p, "nodes", node)
		if err := emit(tx, tid, "run.created", run); err != nil {
			return nil, err
		}
		if err := emit(tx, tid, "node.updated", node); err != nil {
			return nil, err
		}
		if err := emit(tx, tid, "message.updated", msg); err != nil {
			return nil, err
		}
		if item := find(p, "turnItems", "item:"+mid); item != nil {
			item["runId"] = runID
			item["nodeId"] = nodeID
			item["providerThreadId"] = nil
			item["providerTurnId"] = nil
			item["inputIntent"] = "queued_turn"
			item["status"] = "pending"
			item["completedAt"] = nil
			item["updatedAt"] = now
			if err := putItem(tx, p, item); err != nil {
				return nil, err
			}
		}
		if err := persist(tx, p); err != nil {
			return nil, err
		}
		if err := tx.Enqueue(runID, "run", Object{"threadId": tid, "runId": runID}); err != nil {
			return nil, err
		}
		fellBack = true
		return nil, tx.CompleteEffect(effect.ID)
	})
	return fellBack, err
}

func steerFailureMessage(err error) string {
	if errors.Is(err, ErrSteerNotDelivered) {
		return "Steer was not delivered because the active turn is no longer accepting input. Send it again as a new message."
	}
	return "Steer delivery could not be confirmed. The message was not retried."
}

func (e *Engine) finishSteer(ctx context.Context, effect store.Effect, delivered bool) error {
	return e.finishSteerWithMessage(ctx, effect, delivered, "")
}

func (e *Engine) finishSteerWithMessage(ctx context.Context, effect store.Effect, delivered bool, failureMsg string) error {
	if failureMsg == "" {
		failureMsg = "Steer delivery could not be confirmed. The message was not retried."
	}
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
				notice["message"] = failureMsg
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

func (e *Engine) releaseSubmission(rid string) func() {
	return sync.OnceFunc(func() {
		e.steering.Delete(rid)
		select {
		case e.steerReady <- struct{}{}:
		default:
		}
	})
}
