package orchestration

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"t3lite.local/server/internal/store"
)

// A restart cancels only the current provider process. The run's parent
// context is still owned by Stop, force-stop and host shutdown.
type liveAttempt struct {
	ctx                      context.Context
	childNodes, childTargets sync.Map
	cancel                   context.CancelFunc
	replacement              *store.Effect
}

func attemptKey(run Object) string {
	id := Text(run["id"])
	if attempt := Text(run["activeAttemptId"]); attempt != "" && attempt != "attempt:"+id {
		return attempt
	}
	return id
}

func nextAttempt(p, r Object) (string, int, string) {
	ordinal := 1
	for _, v := range Arr(p["attempts"]) {
		a := Obj(v)
		if a["runId"] == r["id"] && integer(a["attemptOrdinal"]) >= ordinal {
			ordinal = integer(a["attemptOrdinal"]) + 1
		}
	}
	id := "attempt:" + Text(r["id"])
	if ordinal == 1 {
		return id, ordinal, "initial"
	}
	return fmt.Sprintf("%s:%d", id, ordinal), ordinal, "steering_restart"
}

func (e *Engine) requestRestart(ctx context.Context, effect store.Effect) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	rid, tid := Text(effect.Payload["runId"]), Text(effect.Payload["threadId"])
	attempt := e.attempts[rid]
	if attempt == nil || attempt.replacement != nil {
		return false
	}
	detail, err := e.GetThread(ctx, tid)
	if err != nil {
		return false
	}
	p := Obj(detail["projection"])
	run := activeCoreRun(p)
	if run == nil || run["id"] != rid || currentTurn(p, run)["id"] != effect.Payload["turnId"] {
		return false
	}
	attempt.replacement = &effect
	attempt.cancel()
	return true
}

func (e *Engine) runAttempt(ctx context.Context, req RunRequest) (*store.Effect, error) {
	child, stop := context.WithCancel(ctx)
	defer stop()
	attempt := &liveAttempt{cancel: stop, ctx: child}
	e.mu.Lock()
	if e.handoffDraining {
		e.mu.Unlock()
		return nil, ErrDetachedForUpgrade
	}
	if err := child.Err(); err != nil {
		e.mu.Unlock()
		return nil, err
	}
	e.attempts[req.RunID] = attempt
	e.mu.Unlock()
	var err error
	if e.RunnerBatch != nil {
		err = e.RunnerBatch(child, req, func(events []RunEvent) error {
			if child.Err() != nil {
				return child.Err()
			}
			return e.recordAttemptEvents(child, req.ThreadID, req.RunID, events, attempt)
		})
	} else {
		err = e.Runner(child, req, func(event RunEvent) error {
			if child.Err() != nil {
				return child.Err()
			}
			return e.recordAttemptEvent(child, req.ThreadID, req.RunID, event, attempt)
		})
	}
	e.mu.Lock()
	delete(e.attempts, req.RunID)
	draining := e.handoffDraining
	e.mu.Unlock()
	if errors.Is(err, ErrDetachedForUpgrade) || (draining && (err != nil || child.Err() != nil)) {
		return nil, ErrDetachedForUpgrade
	}
	return attempt.replacement, err
}

func (e *Engine) restartInput(ctx context.Context, req *RunRequest, effect store.Effect) error {
	detail, err := e.GetThread(ctx, req.ThreadID)
	if err != nil {
		return err
	}
	p := Obj(detail["projection"])
	run := find(p, "runs", req.RunID)
	msg := find(p, "messages", Text(effect.Payload["messageId"]))
	if run == nil || run["forceStopped"] == true || msg["runId"] != req.RunID || Text(p["nativeResumeId"]) == "" || (p["nativeResumeInstance"] != nil && p["nativeResumeInstance"] != req.ProviderInstanceID) {
		return errors.New("cannot resume interrupted provider turn")
	}
	req.ResumeID = Text(p["nativeResumeId"])
	req.FreshContext = false
	req.Prompt, req.Context, req.Attachments = Text(msg["text"]), msg["context"], Arr(msg["attachments"])
	return nil
}
