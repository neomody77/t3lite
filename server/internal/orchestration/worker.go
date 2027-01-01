package orchestration

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"t3lite.local/server/internal/store"
)

func int64Value(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case int:
		return int64(x)
	case float64:
		return int64(x)
	}
	return 0
}

func (e *Engine) isHandoffDraining() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.handoffDraining
}

func (e *Engine) MarkHandoffDraining() {
	e.mu.Lock()
	e.handoffDraining = true
	e.mu.Unlock()
}

func syncMapToObject(m *sync.Map) Object {
	out := Object{}
	m.Range(func(k, v any) bool {
		if ks, ok := k.(string); ok {
			if vs, ok := v.(string); ok {
				out[ks] = vs
			}
		}
		return true
	})
	return out
}

func objectToSyncMap(m *sync.Map, obj Object) {
	for k, v := range obj {
		if vs, ok := v.(string); ok && k != "" && vs != "" {
			m.Store(k, vs)
		}
	}
}

func (e *Engine) attachExistingRun(ctx context.Context, threadID, runID string) (bool, error) {
	if !e.DetachedRuns || e.ProbeRunner == nil || e.ReattachRunner == nil || threadID == "" || runID == "" {
		return false, nil
	}
	if !e.ProbeRunner(runID) {
		return false, nil
	}
	var afterSeq int64
	var req RunRequest
	childNodes := Object{}
	childTargets := Object{}
	live := false
	err := e.Store.View(ctx, func(tx *store.Tx) error {
		p, _, err := tx.GetThreadBase(threadID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil
			}
			return err
		}
		r := find(p, "runs", runID)
		if r == nil || !isLive(Text(r["status"])) || r["forceStopped"] == true {
			return nil
		}
		live = true
		req = RunRequest{
			RunID:              runID,
			ThreadID:           threadID,
			ProviderInstanceID: Text(r["providerInstanceId"]),
			Model:              Text(Obj(r["modelSelection"])["model"]),
			RuntimeMode:        Text(Obj(p["thread"])["runtimeMode"]),
			InteractionMode:    Text(Obj(p["thread"])["interactionMode"]),
			Options:            map[string]any{},
			Instance:           Obj(Obj(e.Settings()["providerInstances"])[Text(r["providerInstanceId"])]),
		}
		if len(req.Instance) == 0 {
			req.Instance = Object{"driver": req.ProviderInstanceID, "enabled": true, "config": Object{}}
		}
		if project, pErr := tx.Get("project", Text(Obj(p["thread"])["projectId"])); pErr == nil {
			req.Cwd = Text(project["workspaceRoot"])
		}
		if w := Text(Obj(p["thread"])["worktreePath"]); w != "" {
			req.Cwd = w
		}
		if rs, rsErr := tx.Get("runner_state", runID); rsErr == nil {
			afterSeq = int64Value(rs["seq"])
			if meta := Obj(rs["req"]); len(meta) > 0 {
				if v := Text(meta["cwd"]); v != "" {
					req.Cwd = v
				}
				if v := Text(meta["providerInstanceId"]); v != "" {
					req.ProviderInstanceID = v
				}
				if v := Text(meta["model"]); v != "" {
					req.Model = v
				}
				if v := Text(meta["runtimeMode"]); v != "" {
					req.RuntimeMode = v
				}
				if v := Text(meta["interactionMode"]); v != "" {
					req.InteractionMode = v
				}
				if opts := Obj(meta["options"]); len(opts) > 0 {
					req.Options = opts
				}
				if inst := Obj(meta["instance"]); len(inst) > 0 {
					req.Instance = inst
				}
			}
			childNodes = Obj(rs["childNodes"])
			childTargets = Obj(rs["childTargets"])
		}
		return nil
	})
	if err != nil || !live {
		return false, err
	}
	e.mu.Lock()
	if e.handoffDraining {
		e.mu.Unlock()
		return false, nil
	}
	if _, exists := e.running[threadID]; exists {
		e.mu.Unlock()
		return true, nil
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	attempt := &liveAttempt{cancel: cancel, ctx: runCtx}
	objectToSyncMap(&attempt.childNodes, childNodes)
	objectToSyncMap(&attempt.childTargets, childTargets)
	e.running[threadID] = cancel
	e.runningCtx[threadID] = runCtx
	e.runningDone[threadID] = done
	e.runningRun[threadID] = runID
	e.attempts[runID] = attempt
	e.wg.Add(1)
	e.mu.Unlock()

	go func() {
		defer e.wg.Done()
		defer cancel()
		defer func() {
			e.mu.Lock()
			delete(e.running, threadID)
			delete(e.runningCtx, threadID)
			delete(e.runningDone, threadID)
			delete(e.runningRun, threadID)
			delete(e.attempts, runID)
			close(done)
			draining := e.handoffDraining
			e.mu.Unlock()
			if !draining && ctx.Err() == nil {
				e.drainEffects(ctx)
			}
		}()
		e.executeReattached(runCtx, threadID, runID, req, afterSeq, attempt)
	}()
	return true, nil
}

func (e *Engine) executeReattached(ctx context.Context, threadID, runID string, req RunRequest, afterSeq int64, attempt *liveAttempt) {
	var err error
	if e.ReattachRunnerBatch != nil {
		err = e.ReattachRunnerBatch(ctx, req, afterSeq, func(events []RunEvent) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return e.recordAttemptEvents(ctx, threadID, runID, events, attempt)
		})
	} else {
		err = e.ReattachRunner(ctx, req, afterSeq, func(event RunEvent) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return e.recordAttemptEvent(ctx, threadID, runID, event, attempt)
		})
	}
	e.mu.Lock()
	delete(e.attempts, runID)
	draining := e.handoffDraining
	e.mu.Unlock()
	if errors.Is(err, ErrDetachedForUpgrade) || (draining && (err != nil || ctx.Err() != nil)) {
		return
	}
	if attempt.replacement != nil {
		replacement := attempt.replacement
		err = e.restartInput(ctx, &req, *replacement)
		if err == nil {
			err = e.finishAttempt(ctx, threadID, runID, "interrupted", nil, true)
		}
		if doneErr := e.finishSteer(context.WithoutCancel(ctx), *replacement, err == nil); doneErr != nil && err == nil {
			err = doneErr
		}
		if err == nil && ctx.Err() == nil {
			e.executePrepared(ctx, threadID, runID, req, nil)
			return
		}
	}
	status := "completed"
	if err != nil {
		status = "failed"
	}
	if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		status = "interrupted"
		err = nil
	}
	_ = e.finishRun(context.WithoutCancel(ctx), threadID, runID, status, err)
}

func (e *Engine) Start(ctx context.Context) error {
	if e.Runner == nil {
		return errors.New("provider runner is required")
	}
	e.mu.Lock()
	e.engineCtx = ctx
	e.mu.Unlock()
	effects, err := e.Store.Effects(ctx)
	if err != nil {
		return err
	}
	if e.DetachedRuns && e.ObserveControl != nil {
		e.recoverControls(ctx, effects)
	}
	for _, effect := range effects {
		if effect.Kind == CheckpointAfterEffectKind {
			continue
		}
		// Older hosts persisted thread-wide cancel effects. Process these before
		// any queued run is admitted; never replay a cancellation against a new owner.
		if effect.Kind == "cancel" {
			cancelThreadID := Text(effect.Payload["threadId"])
			_, err = e.Store.Update(ctx, "", nil, func(tx *store.Tx) (any, error) {
				p, baseOnly, readErr := tx.GetThreadBase(cancelThreadID)
				if readErr != nil && !errors.Is(readErr, store.ErrNotFound) {
					return nil, readErr
				}
				if readErr == nil && Obj(p["thread"])["deletedAt"] == nil {
					for _, run := range coreQueueOrder(p) {
						if err := updateQueueHold(tx, p, run, true); err != nil {
							return nil, err
						}
					}
					p["updatedAt"] = Now()
					if baseOnly {
						if err := tx.PutThreadBase(cancelThreadID, p); err != nil {
							return nil, err
						}
					} else if err := tx.Put("thread", cancelThreadID, p); err != nil {
						return nil, err
					}
				}
				return nil, tx.CompleteEffect(effect.ID)
			})
			if err != nil {
				return err
			}
			continue
		}
		if effect.Status == "working" {
			if e.DetachedRuns && e.ObserveControl != nil && (effect.Kind == "steer" || effect.Kind == "respond") {
				continue
			}
			if effect.Kind == "steer" || effect.Kind == "restart" {
				if err = e.finishSteer(ctx, effect, false); err != nil {
					return err
				}
			} else if effect.Kind == "run" {
				threadID := Text(effect.Payload["threadId"])
				runID := Text(effect.Payload["runId"])
				attached, attachErr := e.attachExistingRun(ctx, threadID, runID)
				if attachErr != nil {
					return attachErr
				}
				if attached {
					continue
				}
				if err = e.finishRun(ctx, threadID, runID, "interrupted", errors.New("provider process was lost when the host stopped")); err != nil {
					return err
				}
			} else {
				_, err = e.Store.Update(ctx, "", nil, func(tx *store.Tx) (any, error) { return nil, tx.CompleteEffect(effect.ID) })
				if err != nil {
					return err
				}
			}
		}
	}
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		e.backfillThreadShells(ctx)
	}()
	wake, unsubscribe := e.Store.Subscribe()
	e.scanBarrier = make(chan chan struct{})
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		defer unsubscribe()
		var timer *time.Timer
		defer func() {
			if timer != nil {
				timer.Stop()
			}
		}()
		var scanned chan struct{}
		for {
			next := e.drainEffects(ctx)
			if scanned != nil {
				close(scanned)
				scanned = nil
			}
			var due <-chan time.Time
			if timer != nil {
				timer.Stop()
			}
			if !next.IsZero() {
				if timer == nil {
					timer = time.NewTimer(time.Until(next))
				} else {
					timer.Reset(time.Until(next))
				}
				due = timer.C
			}
		wait:
			select {
			case done := <-e.scanBarrier:
				// The select can choose the barrier ahead of a queued store notification.
				select {
				case _, ok := <-wake:
					if !ok {
						return
					}
					scanned = done
				default:
					close(done)
					goto wait
				}
			case <-due:
			case <-e.steerReady:
			case <-ctx.Done():
				e.mu.Lock()
				for _, cancel := range e.running {
					cancel()
				}
				e.mu.Unlock()
				return
			case _, ok := <-wake:
				if !ok {
					return
				}
			}
		}
	}()
	return nil
}

// WaitForEffectScan waits for the started worker to process prior store notifications.
// It does not wait for running effects or prevent future writes.
func (e *Engine) WaitForEffectScan(ctx context.Context) error {
	done := make(chan struct{})
	select {
	case e.scanBarrier <- done:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (e *Engine) Wait() { e.wg.Wait() }

// A force-stopped run can be terminal on disk while its provider is still
// unwinding. Hold launch ownership until the durable admission gate is shut.
func (e *Engine) TryDrain(ctx context.Context) (func(), error) {
	if !e.mu.TryLock() {
		return nil, errors.New("orchestration is busy")
	}
	steering := false
	e.steering.Range(func(_, _ any) bool {
		steering = true
		return false
	})
	if !e.DetachedRuns {
		defer e.mu.Unlock()
		if len(e.running) != 0 || len(e.attempts) != 0 || steering {
			return nil, errors.New("provider work is still active")
		}
		return e.Store.TryDrain(ctx)
	}
	// Do not turn a user cancellation that has not reached the runner into
	// a detach. Restart and child-stop claims are fenced by the store.
	for _, runCtx := range e.runningCtx {
		if runCtx.Err() != nil {
			e.mu.Unlock()
			return nil, errors.New("provider stop is still in flight")
		}
	}
	if e.handoffDraining {
		e.mu.Unlock()
		return nil, errors.New("orchestration is busy")
	}
	resumeStore, err := e.Store.TryDrainForHandoff(ctx)
	if err != nil {
		e.mu.Unlock()
		return nil, err
	}
	e.handoffDraining = true
	if e.DetachRunnersForUpgrade != nil {
		e.DetachRunnersForUpgrade()
	}
	waits := make([]chan struct{}, 0, len(e.runningDone))
	for _, done := range e.runningDone {
		waits = append(waits, done)
	}
	for _, cancel := range e.running {
		cancel()
	}
	engineCtx := e.engineCtx
	e.mu.Unlock()

	waitCtx, stopWait := context.WithTimeout(ctx, 2*time.Second)
	defer stopWait()
	for _, done := range waits {
		select {
		case <-done:
		case <-waitCtx.Done():
			e.mu.Lock()
			e.handoffDraining = false
			if e.ResumeRunnersFromUpgrade != nil {
				e.ResumeRunnersFromUpgrade()
			}
			e.mu.Unlock()
			resumeStore()
			return nil, errors.New("timed out detaching active turn runners")
		}
	}

	return sync.OnceFunc(func() {
		e.mu.Lock()
		e.handoffDraining = false
		if e.ResumeRunnersFromUpgrade != nil {
			e.ResumeRunnersFromUpgrade()
		}
		e.mu.Unlock()
		resumeStore()
		if engineCtx != nil && engineCtx.Err() == nil {
			if effects, effErr := e.Store.Effects(engineCtx); effErr == nil {
				for _, effect := range effects {
					if effect.Status == "working" && effect.Kind == "run" {
						_, _ = e.attachExistingRun(engineCtx, Text(effect.Payload["threadId"]), Text(effect.Payload["runId"]))
					}
				}
			}
		}
	}), nil
}

func (e *Engine) drainEffects(ctx context.Context) (nextWake time.Time) {
	if e.isHandoffDraining() {
		return
	}
	effects, err := e.Store.Effects(ctx)
	if err != nil {
		return
	}
	seenSteer := make(map[string]bool)
	for _, effect := range effects {
		if ctx.Err() != nil {
			return
		}
		if effect.Status != "pending" {
			continue
		}
		threadID := Text(effect.Payload["threadId"])
		if effect.Kind == "limit-resume" {
			due := parseTime(effect.Payload["resetAt"])
			if !due.After(time.Now()) {
				if err := e.resumeLimited(ctx, effect); err == nil {
					continue
				}
				due = time.Now().Add(time.Minute)
			}
			if nextWake.IsZero() || due.Before(nextWake) {
				nextWake = due
			}
			continue
		}
		if effect.Kind == "steer" || effect.Kind == "restart" {
			// Never skip over a busy head if its submission completes mid-scan.
			rid := Text(effect.Payload["runId"])
			if !seenSteer[rid] {
				seenSteer[rid] = true
				e.dispatchSteer(ctx, effect)
			}
			continue
		}
		if effect.Kind == "subagent.stop" {
			e.dispatchChildStop(ctx, effect)
			continue
		}
		if effect.Kind == "respond" {
			claimed, claimErr := e.Store.ClaimEffect(ctx, effect.ID)
			if claimErr != nil || !claimed {
				continue
			}
			rid, requestID, result := Text(effect.Payload["runId"]), Text(effect.Payload["requestId"]), Obj(effect.Payload["result"])
			if e.RespondEffect != nil {
				e.wg.Add(1)
				go func() {
					defer e.wg.Done()
					e.settleControl(ctx, effect, e.RespondEffect(ctx, rid, effect.ID, requestID, result))
				}()
				continue
			}
			responseErr := errors.New("provider response service is unavailable")
			if e.Responder != nil {
				responseErr = e.Responder(rid, requestID, result)
			}
			_ = e.finishResponse(ctx, effect, responseErr)
			continue
		}
		if effect.Kind == "detach" || effect.Kind == "interrupt" {
			claimed, claimErr := e.Store.ClaimEffect(ctx, effect.ID)
			if claimErr != nil || !claimed {
				continue
			}
			e.mu.Lock()
			owned := e.runningRun[threadID]
			targets := Arr(effect.Payload["runIds"])
			if effect.Kind == "interrupt" {
				targets = []any{effect.Payload["runId"]}
			}
			for _, runID := range targets {
				if Text(runID) == owned && owned != "" {
					if cancel := e.running[threadID]; cancel != nil {
						cancel()
					}
					break
				}
			}
			e.mu.Unlock()
			_, _ = e.Store.Update(ctx, "", nil, func(tx *store.Tx) (any, error) { return nil, tx.CompleteEffect(effect.ID) })
			continue
		}
		if effect.Kind != "run" {
			continue
		}
		runID := Text(effect.Payload["runId"])
		e.mu.Lock()
		if e.handoffDraining {
			e.mu.Unlock()
			return
		}
		if _, exists := e.running[threadID]; exists {
			e.mu.Unlock()
			continue
		}
		detail, err := e.GetThread(ctx, threadID)
		if err != nil {
			e.mu.Unlock()
			continue
		}
		p := Obj(detail["projection"])
		run := find(p, "runs", runID)
		if run == nil || !isLive(Text(run["status"])) {
			_, _ = e.Store.Update(ctx, "", nil, func(tx *store.Tx) (any, error) { return nil, tx.CompleteEffect(effect.ID) })
			e.mu.Unlock()
			continue
		}
		if !canStartQueued(p, run) {
			e.mu.Unlock()
			continue
		}
		runCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		e.running[threadID] = cancel
		e.runningCtx[threadID] = runCtx
		e.runningDone[threadID] = done
		e.runningRun[threadID] = runID
		claimed, err := e.Store.ClaimEffect(ctx, effect.ID)
		if err != nil || !claimed {
			cancel()
			delete(e.running, threadID)
			delete(e.runningCtx, threadID)
			delete(e.runningDone, threadID)
			delete(e.runningRun, threadID)
			close(done)
			e.mu.Unlock()
			continue
		}
		req, started, prepareErr := e.prepareRun(runCtx, threadID, runID)
		if prepareErr == nil && !started {
			cancel()
			delete(e.running, threadID)
			delete(e.runningCtx, threadID)
			delete(e.runningDone, threadID)
			delete(e.runningRun, threadID)
			close(done)
			e.mu.Unlock()
			continue
		}
		e.wg.Add(1)
		e.mu.Unlock()
		go func() {
			defer e.wg.Done()
			defer cancel()
			defer func() {
				e.mu.Lock()
				delete(e.running, threadID)
				delete(e.runningCtx, threadID)
				delete(e.runningDone, threadID)
				delete(e.runningRun, threadID)
				close(done)
				e.mu.Unlock()
				if ctx.Err() == nil {
					e.drainEffects(ctx)
				}
			}()
			e.executePrepared(runCtx, threadID, runID, req, prepareErr)
		}()
	}
	return nextWake
}

func (e *Engine) execute(ctx context.Context, threadID, runID string) {
	req, started, err := e.prepareRun(ctx, threadID, runID)
	if err == nil && !started {
		return
	}
	e.executePrepared(ctx, threadID, runID, req, err)
}
func (e *Engine) prepareRun(ctx context.Context, threadID, runID string) (RunRequest, bool, error) {
	var req RunRequest
	started := false
	_, err := e.Store.Update(ctx, "", nil, func(tx *store.Tx) (any, error) {
		p, err := tx.Get("thread", threadID)
		if err != nil {
			return nil, err
		}
		t := Obj(p["thread"])
		r := find(p, "runs", runID)
		if r == nil {
			return nil, store.ErrNotFound
		}
		if t["deletedAt"] != nil || t["archivedAt"] != nil || r["status"] != "queued" {
			return nil, tx.CompleteEffect(runID)
		}
		if err = ctx.Err(); err != nil {
			return nil, err
		}
		project, err := tx.Get("project", Text(t["projectId"]))
		if err != nil {
			return nil, err
		}
		message := find(p, "messages", Text(r["userMessageId"]))
		if message == nil {
			return nil, store.ErrNotFound
		}
		selection := Obj(r["modelSelection"])
		if message["followsThreadSelection"] == true {
			selection = Obj(t["modelSelection"])
			r["modelSelection"] = selection
			r["providerInstanceId"] = selection["instanceId"]
		}
		if !sameCoreSelection(Obj(t["modelSelection"]), selection) {
			if err = e.coreSwitch(tx, p, Object{"commandId": "run-selection:" + runID, "modelSelection": selection}); err != nil {
				return nil, err
			}
		}
		instanceID := Text(selection["instanceId"])
		settings := e.Settings()
		instance := Obj(Obj(settings["providerInstances"])[instanceID])
		if len(instance) == 0 {
			instance = Object{"driver": instanceID, "enabled": true, "config": Object{}}
		}
		if instance["enabled"] == false {
			return nil, fmt.Errorf("provider %s is disabled", instanceID)
		}
		req = RunRequest{RunID: runID, ThreadID: threadID, Cwd: Text(project["workspaceRoot"]), Prompt: Text(message["text"]), ProviderInstanceID: instanceID, Model: Text(selection["model"]), Options: map[string]any{}, Instance: instance, RuntimeMode: Text(t["runtimeMode"]), InteractionMode: Text(t["interactionMode"]), ResumeID: Text(p["nativeResumeId"]), Attachments: Arr(message["attachments"]), Context: message["context"]}
		if w := Text(t["worktreePath"]); w != "" {
			req.Cwd = w
		}
		previousBinding := t["activeProviderThreadId"]
		if e.ShouldRotateSession != nil && req.ResumeID != "" && r["freshContext"] != true && p["workspaceChanged"] != true {
			if rotate, _ := e.ShouldRotateSession(req.ProviderInstanceID, req.ResumeID); rotate {
				req.ResumeID, req.FreshContext = "", true
				if err := captureProviderWindow(p, req.ProviderInstanceID, req.ProviderInstanceID, 0); err != nil {
					return nil, err
				}
				delete(p, "nativeResumeId")
				t["activeProviderThreadId"] = nil
			}
		}
		if err := prepareConversation(tx, p, r, message, &req); err != nil {
			return nil, err
		}
		if previousBinding != nil && t["activeProviderThreadId"] == nil {
			if err := emit(tx, threadID, "thread.metadata-updated", t); err != nil {
				return nil, err
			}
		}
		for _, option := range Arr(selection["options"]) {
			o := Obj(option)
			req.Options[Text(o["id"])] = o["value"]
		}
		if err := prepareRunOutput(r, &req); err != nil {
			return nil, err
		}
		started = true
		if p["usageRecoveryRunId"] == runID {
			delete(p, "usageRecoveryRunId")
		}
		if p["preferredQueuedRunId"] == runID {
			delete(p, "preferredQueuedRunId")
		}
		p["promptSuggestion"] = nil
		r["status"] = "running"
		r["startedAt"] = Now()
		r["queuePosition"] = nil
		if err = emit(tx, threadID, "run.updated", r); err != nil {
			return nil, err
		}
		if item := find(p, "turnItems", "item:"+Text(r["userMessageId"])); item != nil && item["type"] == "user_message" && (item["inputIntent"] == "queued_turn" || item["status"] == "pending") {
			item["inputIntent"] = "turn_start"
			item["status"] = "completed"
			item["completedAt"] = r["startedAt"]
			item["updatedAt"] = r["startedAt"]
			if err = putItem(tx, p, item); err != nil {
				return nil, err
			}
		}
		node := find(p, "nodes", Text(r["rootNodeId"]))
		if node != nil {
			node["status"] = "running"
			node["startedAt"] = Now()
			if err = emit(tx, threadID, "node.updated", node); err != nil {
				return nil, err
			}
		}
		if err = e.syncDelegatedChildStart(tx, p, r); err != nil {
			return nil, err
		}
		if e.DetachedRuns {
			if err = tx.Put("runner_state", runID, Object{
				"runId":    runID,
				"threadId": threadID,
				"seq":      int64(0),
				"req": Object{
					"cwd":                req.Cwd,
					"providerInstanceId": req.ProviderInstanceID,
					"model":              req.Model,
					"runtimeMode":        req.RuntimeMode,
					"interactionMode":    req.InteractionMode,
					"options":            req.Options,
					"instance":           req.Instance,
				},
				"childNodes":   Object{},
				"childTargets": Object{},
			}); err != nil {
				return nil, err
			}
		}
		return nil, persist(tx, p)
	})
	return req, started, err
}
func (e *Engine) executePrepared(ctx context.Context, threadID, runID string, req RunRequest, err error) {
	if e.isHandoffDraining() {
		return
	}
	for err == nil && ctx.Err() == nil {
		var replacement *store.Effect
		replacement, err = e.runAttempt(ctx, req)
		if errors.Is(err, ErrDetachedForUpgrade) || (e.isHandoffDraining() && (err != nil || ctx.Err() != nil)) {
			return
		}
		if replacement == nil {
			break
		}
		err = e.restartInput(ctx, &req, *replacement)
		if err == nil {
			err = e.finishAttempt(ctx, threadID, runID, "interrupted", nil, true)
		}
		if doneErr := e.finishSteer(context.WithoutCancel(ctx), *replacement, err == nil); doneErr != nil && err == nil {
			err = doneErr
		}
	}
	if e.isHandoffDraining() {
		return
	}
	status := "completed"
	if err != nil {
		status = "failed"
	}
	if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		status = "interrupted"
		err = nil
	}
	_ = e.finishRun(context.WithoutCancel(ctx), threadID, runID, status, err)
}

func (e *Engine) recordRunEvent(ctx context.Context, threadID, runID string, event RunEvent) error {
	return e.recordAttemptEvent(ctx, threadID, runID, event, nil)
}
func (e *Engine) recordAttemptEvent(ctx context.Context, threadID, runID string, event RunEvent, attempt *liveAttempt) error {
	return e.recordAttemptEvents(ctx, threadID, runID, []RunEvent{event}, attempt)
}
func isTextDeltaEventType(t string) bool {
	switch t {
	case "text_delta", "assistant_delta", "delta", "text", "text.started", "text.delta", "text.completed":
		return true
	}
	return false
}

func (e *Engine) tryRecordTextDeltasO1(tx *store.Tx, threadID, runID string, events []RunEvent) (bool, error) {
	for _, ev := range events {
		if !isTextDeltaEventType(ev.Type) {
			return false, nil
		}
	}
	p, split, err := tx.GetThreadBase(threadID)
	if err != nil || !split {
		return false, err
	}
	hasMsgs, err := tx.HasSplitEntityCollection(threadID, "messages")
	if err != nil || !hasMsgs {
		return false, err
	}
	hasNodes, err := tx.HasSplitEntityCollection(threadID, "nodes")
	if err != nil || !hasNodes {
		return false, err
	}
	r := find(p, "runs", runID)
	if r == nil {
		return false, nil
	}
	if r["forceStopped"] == true {
		return true, context.Canceled
	}
	// Pre-flight: only take O(1) path when every targeted message & turnItem already exist.
	type resolved struct {
		ev        RunEvent
		messageID string
		m         Object
		item      Object
	}
	var runnerState Object
	if e.DetachedRuns {
		if rs, rsErr := tx.Get("runner_state", runID); rsErr == nil {
			runnerState = rs
		}
	}
	runnerSeq := int64(0)
	if runnerState != nil {
		runnerSeq = int64Value(runnerState["seq"])
	}
	pending := make([]resolved, 0, len(events))
	cachedMsgs := make(map[string]Object)
	cachedItems := make(map[string]Object)
	for _, ev := range events {
		if runnerState != nil && ev.Seq > 0 && ev.Seq <= runnerSeq {
			continue
		}
		if runnerState != nil && ev.Seq > 0 {
			runnerSeq = ev.Seq
		}
		data := ev.Data
		if data == nil {
			data = Object{}
		}
		messageID := Text(data["messageId"])
		nativeID := Text(data["itemId"])
		if messageID == "" {
			messageID = "message:assistant:" + attemptKey(r)
			if nativeID != "" {
				messageID += ":" + nativeID
			}
		}
		m, ok := cachedMsgs[messageID]
		if !ok {
			m, err = tx.GetSplitEntity(threadID, "messages", messageID)
			if errors.Is(err, store.ErrNotFound) {
				return false, nil
			}
			if err != nil {
				return false, err
			}
			cachedMsgs[messageID] = m
		}
		item, ok := cachedItems[messageID]
		if !ok {
			item, err = tx.GetSplitTurnItem(threadID, "item:"+messageID)
			if errors.Is(err, store.ErrNotFound) {
				return false, nil
			}
			if err != nil {
				return false, err
			}
			cachedItems[messageID] = item
		}
		pending = append(pending, resolved{ev: ev, messageID: messageID, m: m, item: item})
	}
	if len(pending) == 0 {
		return true, nil
	}
	projectionDirty := false
	for _, entry := range pending {
		ev := entry.ev
		data := ev.Data
		if data == nil {
			data = Object{}
		}
		done := ev.Type == "text.completed"
		m := entry.m
		if m["runId"] != runID || m["role"] != "assistant" || m["streaming"] == false {
			continue
		}
		if done {
			if node, nErr := tx.GetSplitEntity(threadID, "nodes", Text(m["nodeId"])); nErr == nil && node != nil {
				node["status"], node["completedAt"] = "completed", Now()
				if err = tx.UpsertSplitEntity(threadID, "nodes", node); err != nil {
					return true, err
				}
				if err = emit(tx, threadID, "node.updated", node); err != nil {
					return true, err
				}
			}
		}
		m["streaming"] = !done
		delta := Text(data["text"])
		if delta == "" {
			delta = Text(data["delta"])
		}
		if data["replace"] == true || done && data["text"] != nil {
			m["text"] = delta
		} else {
			m["text"] = Text(m["text"]) + delta
		}
		m["updatedAt"] = Now()
		if err = tx.UpsertSplitEntity(threadID, "messages", m); err != nil {
			return true, err
		}
		if err = emit(tx, threadID, "message.updated", m); err != nil {
			return true, err
		}
		item := entry.item
		item["messageId"] = entry.messageID
		item["text"] = m["text"]
		item["streaming"] = !done
		item["status"] = "running"
		if done {
			item["status"], item["completedAt"] = "completed", Now()
		}
		switch phase := Text(data["phase"]); phase {
		case "commentary", "partial_answer", "final_answer":
			item["phase"] = phase
		}
		item["updatedAt"] = Now()
		item = store.NormalizeTurnItem(item)
		cachedItems[entry.messageID] = item
		if err = tx.UpsertSplitTurnItem(threadID, item, false); err != nil {
			return true, err
		}
		if err = emit(tx, threadID, "turn-item.updated", item); err != nil {
			return true, err
		}
		projectionDirty = true
	}
	if runnerState != nil {
		runnerState["seq"] = runnerSeq
		if err = tx.Put("runner_state", runID, runnerState); err != nil {
			return true, err
		}
	}
	if projectionDirty {
		p["updatedAt"] = Now()
		if err = tx.PutThreadBase(threadID, p); err != nil {
			return true, err
		}
	}
	return true, nil
}

func (e *Engine) recordAttemptEvents(ctx context.Context, threadID, runID string, events []RunEvent, attempt *liveAttempt) error {
	if len(events) == 0 {
		return nil
	}
	_, err := e.Store.Update(ctx, "", nil, func(tx *store.Tx) (any, error) {
		if handled, o1Err := e.tryRecordTextDeltasO1(tx, threadID, runID, events); handled || o1Err != nil {
			return nil, o1Err
		}
		p, err := tx.Get("thread", threadID)
		if err != nil {
			return nil, err
		}
		r := find(p, "runs", runID)
		if r == nil {
			return nil, store.ErrNotFound
		}
		if r["forceStopped"] == true {
			return nil, context.Canceled
		}
		var runnerState Object
		if e.DetachedRuns {
			if rs, rsErr := tx.Get("runner_state", runID); rsErr == nil {
				runnerState = rs
			}
		}
		projectionDirty := false
		runnerStateDirty := false
		subagentStateDirty := false
		for _, event := range events {
			if runnerState != nil && event.Seq > 0 {
				if event.Seq <= int64Value(runnerState["seq"]) {
					continue
				}
				runnerState["seq"] = event.Seq
				runnerStateDirty = true
			}
			data := event.Data
			if data == nil {
				data = Object{}
			}
			switch event.Type {
			case "subagent.started", "subagent.progress", "subagent.completed":
				if attempt == nil {
					return nil, errors.New("subagent has no provider attempt")
				}
				if err = recordNativeChild(tx, p, r, event, attempt.childNode(event), e.StopSubagent != nil); err != nil {
					return nil, err
				}
				if event.Type == "subagent.started" || event.Type == "subagent.completed" {
					subagentStateDirty = true
				}
			case "provider.notification", "provider.warning", "provider.child_event":
				// These adapter extension envelopes are nonterminal. In particular,
				// do not persist their raw params or mark the run completed.
				if err = validateProviderExtension(p, event); err != nil {
					return nil, err
				}
				continue
			case "native_thread", "thread.started", "session", "session.started":
				if native := Text(data["resumeId"]); native != "" {
					p["nativeResumeId"] = native
				}
				if native := Text(data["nativeThreadId"]); native != "" {
					p["nativeResumeId"] = native
				}
				if native := Text(data["sessionId"]); native != "" {
					p["nativeResumeId"] = native
				}
				if err = e.recordSession(tx, p, r, data); err != nil {
					return nil, err
				}
				p["nativeResumeInstance"] = r["providerInstanceId"]
				delete(p, "workspaceChanged")
			case "text_delta", "assistant_delta", "delta", "text", "text.started", "text.delta", "text.completed":
				messageID := Text(data["messageId"])
				nativeID := Text(data["itemId"])
				if messageID == "" {
					messageID = "message:assistant:" + attemptKey(r)
					if nativeID != "" {
						messageID += ":" + nativeID
					}
				}
				done := event.Type == "text.completed"
				m := find(p, "messages", messageID)
				if m != nil && (m["runId"] != runID || m["role"] != "assistant" || m["streaming"] == false) {
					continue
				}
				if m == nil {
					m = Object{"createdBy": "agent", "creationSource": "provider", "id": messageID, "threadId": threadID, "runId": runID, "nodeId": "node:" + messageID, "role": "assistant", "text": "", "attachments": []any{}, "streaming": true, "createdAt": Now(), "updatedAt": Now()}
					node := newNode(Text(m["nodeId"]), threadID, runID, Text(r["rootNodeId"]), "assistant_message")
					node["parentNodeId"] = r["rootNodeId"]
					bindProviderItem(p, r, node, nativeID)
					upsert(p, "nodes", node)
					if !done {
						if err = emit(tx, threadID, "node.updated", node); err != nil {
							return nil, err
						}
					}
				}
				if done {
					if node := find(p, "nodes", Text(m["nodeId"])); node != nil {
						node["status"], node["completedAt"] = "completed", Now()
						if err = emit(tx, threadID, "node.updated", node); err != nil {
							return nil, err
						}
					}
				}
				m["streaming"] = !done
				delta := Text(data["text"])
				if delta == "" {
					delta = Text(data["delta"])
				}
				if data["replace"] == true || done && data["text"] != nil {
					m["text"] = delta
				} else {
					m["text"] = Text(m["text"]) + delta
				}
				m["updatedAt"] = Now()
				upsert(p, "messages", m)
				if err = emit(tx, threadID, "message.updated", m); err != nil {
					return nil, err
				}
				item := find(p, "turnItems", "item:"+messageID)
				if item == nil {
					item = newItem(p, "item:"+messageID, threadID, runID, Text(m["nodeId"]), "assistant_message")
					item["phase"] = "final_answer"
					bindProviderItem(p, r, item, nativeID)
				}
				item["messageId"] = messageID
				item["text"] = m["text"]
				item["streaming"] = !done
				item["status"] = "running"
				if done {
					item["status"], item["completedAt"] = "completed", Now()
				}
				switch phase := Text(data["phase"]); phase {
				case "commentary", "partial_answer", "final_answer":
					item["phase"] = phase
				}
				item["updatedAt"] = Now()
				if err = putItem(tx, p, item); err != nil {
					return nil, err
				}
			case "reasoning_delta", "reasoning.delta":
				id := "item:reasoning:" + attemptKey(r)
				item := find(p, "turnItems", id)
				if item == nil {
					item = newItem(p, id, threadID, runID, Text(r["rootNodeId"]), "reasoning")
					item["text"] = ""
				}
				delta := Text(data["text"])
				if delta == "" {
					delta = Text(data["delta"])
				}
				item["text"] = Text(item["text"]) + delta
				item["streaming"] = true
				item["status"] = "running"
				if err = putItem(tx, p, item); err != nil {
					return nil, err
				}
			case "notice", "system_notice":
				item := newItem(p, "item:"+ID(), threadID, runID, Text(r["rootNodeId"]), "system_notice")
				item["message"] = data["message"]
				item["title"] = data["title"]
				item["completedAt"] = Now()
				if err = putItem(tx, p, item); err != nil {
					return nil, err
				}
			case "tool.started", "tool.completed", "tool.delta":
				itemID := Text(data["itemId"])
				if itemID == "" {
					itemID = Text(data["id"])
				}
				if itemID == "" {
					return nil, errors.New("provider tool event has no item id")
				}
				id := "item:tool:" + attemptKey(r) + ":" + itemID
				item := find(p, "turnItems", id)
				if item == nil {
					item = newItem(p, id, threadID, runID, Text(r["rootNodeId"]), "dynamic_tool")
					bindProviderItem(p, r, item, itemID)
					item["toolName"] = nil
					item["input"] = data
					item["output"] = ""
				} else if item["completedAt"] != nil {
					continue
				}
				updateToolItem(item, event)
				if err = putItem(tx, p, item); err != nil {
					return nil, err
				}
			case "turn.interrupted":
				r["status"] = "interrupted"
			case "turn.started":
				if err = e.recordTurnStart(tx, p, r, data); err != nil {
					return nil, err
				}
				if err = e.resolveParkedSteers(tx, p, r, true); err != nil {
					return nil, err
				}
			case "approval.requested", "question.requested":
				if err = e.recordRequest(tx, p, r, data, event.Type); err != nil {
					return nil, err
				}
			case "request.closed":
				id := "request:" + attemptKey(r) + ":" + Text(data["requestId"])
				if request := find(p, "runtimeRequests", id); request != nil && request["status"] == "pending" {
					request["status"] = "cancelled"
					request["resolvedAt"] = Now()
					if err = emit(tx, threadID, "runtime-request.updated", request); err != nil {
						return nil, err
					}
				}
			case "prompt.suggestion", "prompt_suggestion":
				p["promptSuggestion"] = nil
				if text, ok := data["text"].(string); ok {
					p["promptSuggestion"] = Object{"runId": runID, "text": text}
				}
			case "error":
				return nil, newRunFailure(data)
			case "plan.started", "plan.delta", "plan.completed", "plan.updated":
				if err = recordPlan(tx, p, r, event); err != nil {
					return nil, err
				}
			case "usage":
				if err = recordUsage(tx, p, r, data); err != nil {
					return nil, err
				}
			case "complete", "completed", "turn.completed":
			default:
				return nil, fmt.Errorf("unmapped provider event %q", event.Type)
			}
			projectionDirty = true
		}
		if runnerState != nil && (runnerStateDirty || subagentStateDirty) {
			if subagentStateDirty && attempt != nil {
				runnerState["childNodes"] = syncMapToObject(&attempt.childNodes)
				runnerState["childTargets"] = syncMapToObject(&attempt.childTargets)
			}
			if err = tx.Put("runner_state", runID, runnerState); err != nil {
				return nil, err
			}
		}
		if projectionDirty {
			return nil, persist(tx, p)
		}
		return nil, nil
	})
	// The store freezes under e.mu just before the manager switches to detach.
	// Do not let a rejected batch trigger a provider interrupt in that gap.
	if err != nil && e.DetachedRuns && e.isHandoffDraining() {
		return ErrDetachedForUpgrade
	}
	return err
}
func (e *Engine) finishRun(ctx context.Context, threadID, runID, status string, runErr error) error {
	return e.finishAttempt(ctx, threadID, runID, status, runErr, false)
}
func (e *Engine) finishAttempt(ctx context.Context, threadID, runID, status string, runErr error, restarting bool) error {
	_, err := e.Store.Update(ctx, "", nil, func(tx *store.Tx) (any, error) {
		p, err := tx.Get("thread", threadID)
		if err != nil {
			return nil, err
		}
		r := find(p, "runs", runID)
		if r == nil {
			return nil, store.ErrNotFound
		}
		manual := r["manualContinuationOfRunId"] != nil
		if r["forceStopped"] == true || (manual && (!isLive(Text(r["status"])) || activeCoreRun(p)["id"] != runID)) {
			return nil, tx.CompleteEffect(runID)
		}
		if err = interruptUnfinishedChildren(tx, p, r); err != nil {
			return nil, err
		}
		if status == "completed" && runErr == nil {
			if err := finishRunOutput(tx, p, r); err != nil {
				status, runErr = "failed", err
			}
		}
		if !restarting {
			if err = e.resolveParkedSteers(tx, p, r, false); err != nil {
				return nil, err
			}
			now := Now()
			r["status"] = status
			r["completedAt"] = now
			r["queuePosition"] = nil
			if t := Obj(p["thread"]); t != nil && parseTime(now).After(parseTime(t["updatedAt"])) {
				t["updatedAt"] = now
			}
			if err = emit(tx, threadID, "run.updated", r); err != nil {
				return nil, err
			}
		}
		for _, v := range Arr(p["messages"]) {
			m := Obj(v)
			if m["runId"] == runID && m["streaming"] == true {
				m["streaming"] = false
				m["updatedAt"] = Now()
				if err = emit(tx, threadID, "message.updated", m); err != nil {
					return nil, err
				}
			}
		}
		for _, v := range Arr(p["turnItems"]) {
			item := Obj(v)
			if item["type"] == "user_message" && (item["inputIntent"] == "steer" || item["inputIntent"] == "promoted_queued_to_steer") {
				continue
			}
			if item["runId"] == runID && (item["status"] == "running" || item["status"] == "pending") {
				item["status"] = status
				if status == "completed" && (item["type"] == "dynamic_tool" || item["type"] == "command_execution") {
					item["status"] = "interrupted"
				}
				item["streaming"] = false
				item["completedAt"] = Now()
				item["updatedAt"] = Now()
				if err = putItem(tx, p, item); err != nil {
					return nil, err
				}
			}
		}
		for _, v := range Arr(p["nodes"]) {
			n := Obj(v)
			if restarting && n["id"] == r["rootNodeId"] {
				continue
			}
			if n["runId"] == runID && (n["status"] == "running" || n["status"] == "pending" || n["status"] == "waiting") {
				n["status"] = status
				n["completedAt"] = Now()
				if err = emit(tx, threadID, "node.updated", n); err != nil {
					return nil, err
				}
			}
		}
		if runErr != nil {
			item := newItem(p, "item:error:"+runID, threadID, runID, Text(r["rootNodeId"]), "error")
			item["message"] = runErr.Error()
			var failure *runFailure
			if errors.As(runErr, &failure) {
				item["failure"] = failure.failure
			}
			item["completedAt"] = Now()
			item["status"] = "failed"
			if err = putItem(tx, p, item); err != nil {
				return nil, err
			}
		}
		if manual && !restarting && status == "completed" && runErr == nil && coreLatestExecuted(p, "")["id"] == runID {
			if err = releaseContinuationQueue(tx, p, r); err != nil {
				return nil, err
			}
		}
		if handoff := Obj(p["providerHandoff"]); status == "completed" && handoff["runId"] == runID {
			delete(p, "providerHandoff")
		}
		if err = e.finishProviderRecords(tx, p, r, status, runErr); err != nil {
			return nil, err
		}
		if restarting {
			r["status"] = "starting"
			r["activeAttemptId"] = nil
			if err = emit(tx, threadID, "run.updated", r); err != nil {
				return nil, err
			}
			if e.DetachedRuns {
				if rs, rsErr := tx.Get("runner_state", runID); rsErr == nil {
					rs["seq"] = int64(0)
					rs["childNodes"] = Object{}
					rs["childTargets"] = Object{}
					if err = tx.Put("runner_state", runID, rs); err != nil {
						return nil, err
					}
				}
			}
			return nil, persist(tx, p)
		}
		if !restarting {
			if err = e.syncDelegatedChildFinish(tx, p, r, status, runErr); err != nil {
				return nil, err
			}
		}
		if e.DetachedRuns {
			_ = tx.Delete("runner_state", runID)
		}
		if err = persist(tx, p); err != nil {
			return nil, err
		}
		return nil, tx.CompleteEffect(runID)
	})
	if err == nil && e.AckDone != nil {
		e.AckDone(runID)
	}
	return err
}

func (e *Engine) finishResponse(ctx context.Context, effect store.Effect, responseErr error) error {
	threadID := Text(effect.Payload["threadId"])
	_, err := e.Store.Update(ctx, "", nil, func(tx *store.Tx) (any, error) {
		if responseErr != nil {
			p, baseOnly, err := tx.GetThreadBase(threadID)
			if err != nil {
				return nil, err
			}
			r := find(p, "runs", Text(effect.Payload["runId"]))
			if r != nil {
				now := Now()
				if baseOnly {
					nextOrd, ordErr := tx.NextSplitTurnItemOrdinal(threadID)
					if ordErr != nil {
						return nil, ordErr
					}
					item := store.NormalizeTurnItem(Object{
						"id": "item:response-error:" + effect.ID, "threadId": threadID, "runId": Text(r["id"]),
						"nodeId": Text(r["rootNodeId"]), "providerThreadId": nil, "providerTurnId": nil,
						"nativeItemRef": nil, "parentItemId": nil, "ordinal": nextOrd, "status": "completed",
						"title": nil, "startedAt": now, "completedAt": now, "updatedAt": now,
						"type": "system_notice", "message": "The provider could not accept this response: " + responseErr.Error(),
					})
					if err = tx.UpsertSplitTurnItem(threadID, item, true); err != nil {
						return nil, err
					}
					if err = emit(tx, threadID, "turn-item.updated", item); err != nil {
						return nil, err
					}
					p["updatedAt"] = now
					if err = tx.PutThreadBase(threadID, p); err != nil {
						return nil, err
					}
				} else {
					p, err = tx.Get("thread", threadID)
					if err != nil {
						return nil, err
					}
					item := newItem(p, "item:response-error:"+effect.ID, threadID, Text(r["id"]), Text(r["rootNodeId"]), "system_notice")
					item["message"] = "The provider could not accept this response: " + responseErr.Error()
					item["completedAt"] = now
					if err = putItem(tx, p, item); err != nil {
						return nil, err
					}
					if err = persist(tx, p); err != nil {
						return nil, err
					}
				}
			}
		}
		return nil, tx.CompleteEffect(effect.ID)
	})
	return err
}
