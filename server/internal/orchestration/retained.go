package orchestration

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"t3lite.local/server/internal/store"
)

type RetainedError struct{ Fields Object }

func (e *RetainedError) Error() string {
	if message := Text(e.Fields["message"]); message != "" {
		return message
	}
	if e.Fields["reason"] == "superseded" {
		return "A new turn started, so nothing was force stopped."
	}
	return Text(e.Fields["_tag"])
}
func (e *RetainedError) Wire() map[string]any {
	out := Object{}
	for k, v := range e.Fields {
		out[k] = v
	}
	return out
}
func retainedError(tag, threadID, message string) *RetainedError {
	fields := Object{"_tag": tag}
	if threadID != "" {
		fields["threadId"] = threadID
	}
	if message != "" {
		fields["message"] = message
	}
	return &RetainedError{fields}
}

func (e *Engine) ThreadLinkMetadata(ctx context.Context, ids []string) (Object, error) {
	result := Object{}
	err := e.Store.View(ctx, func(tx *store.Tx) error {
		for _, id := range ids {
			projection, err := tx.Get("thread", id)
			if errors.Is(err, store.ErrNotFound) {
				continue
			}
			if err != nil {
				return err
			}
			thread := Obj(projection["thread"])
			if thread["deletedAt"] != nil {
				continue
			}
			var projectID any
			if value := Text(thread["projectId"]); value != "" {
				projectID = value
			}
			result[id] = Object{"title": Text(thread["title"]), "projectId": projectID}
		}
		return nil
	})
	if err != nil {
		return nil, retainedError("OrchestrationV2GetShellSnapshotError", "", "Failed to read thread link metadata.")
	}
	return result, nil
}
func (e *Engine) NativeChildWork(ctx context.Context, threadID string) (Object, error) {
	detail, err := e.GetThread(ctx, threadID)
	if err != nil || Obj(Obj(detail["projection"])["thread"])["deletedAt"] != nil {
		return nil, retainedError("OrchestrationV2GetNativeChildWorkError", threadID, "")
	}
	// The retained Codex/Claude adapters do not expose native child transcripts.
	// No records currently prove an Antigravity-style child-of-subagent relation.
	return Object{"children": []any{}}, nil
}

// ForceStopThread changes queued state while worker admission is locked, then
// cancels only this Engine's captured run context. No PID lookup or global CLI
// process is consulted. A run registered from an old outbox snapshot is gated a
// second time by execute's transactional queued-state check.
func (e *Engine) ForceStopThread(ctx context.Context, input Object) (Object, error) {
	threadID := Text(input["threadId"])
	tag := "OrchestrationV2ForceStopThreadError"
	e.mu.Lock()
	done := e.runningDone[threadID]
	cancel := e.running[threadID]
	_, err := e.Store.Update(ctx, "", nil, func(tx *store.Tx) (any, error) {
		p, err := tx.Get("thread", threadID)
		if err != nil || Obj(p["thread"])["deletedAt"] != nil {
			return nil, retainedError(tag, threadID, "")
		}
		var target, latest Object
		for _, value := range Arr(p["runs"]) {
			run := Obj(value)
			if run["status"] == "queued" {
				continue
			}
			if latest == nil || integer(run["ordinal"]) > integer(latest["ordinal"]) {
				latest = run
			}
			if isLive(Text(run["status"])) && (target == nil || integer(run["ordinal"]) > integer(target["ordinal"])) {
				target = run
			}
		}
		if target == nil {
			target = latest
		}
		if expected := Text(input["runId"]); expected != "" && (target == nil || target["id"] != expected) {
			return nil, &RetainedError{Object{"_tag": tag, "threadId": threadID, "reason": "superseded"}}
		}
		for _, value := range Arr(p["runs"]) {
			run := Obj(value)
			status := Text(run["status"])
			if status == "queued" {
				if err = e.forceSettleRun(tx, p, run, "cancelled"); err != nil {
					return nil, err
				}
			} else if isLive(status) {
				if err = e.forceSettleRun(tx, p, run, "interrupted"); err != nil {
					return nil, err
				}
			}
		}
		p["promptSuggestion"] = nil
		if err = persist(tx, p); err != nil {
			return nil, err
		}
		return nil, nil
	})
	if err == nil && cancel != nil {
		cancel()
	}
	e.mu.Unlock()
	if err != nil {
		var typed *RetainedError
		if errors.As(err, &typed) {
			return nil, err
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, retainedError(tag, threadID, "")
	}
	result := Object{"outcome": "released", "sharedWithThreadIds": []any{}}
	if cancel != nil && done != nil {
		timer := time.NewTimer(500 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-done:
		case <-timer.C:
			result["outcome"] = "releasing"
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return result, nil
}
func (e *Engine) forceSettleRun(tx *store.Tx, p, run Object, status string) error {
	threadID, runID := Text(Obj(p["thread"])["id"]), Text(run["id"])
	now := Now()
	if err := interruptUnfinishedChildren(tx, p, run); err != nil {
		return err
	}
	run["forceStopped"] = true
	run["status"] = status
	run["completedAt"] = now
	run["queuePosition"] = nil
	if err := emit(tx, threadID, "run.updated", run); err != nil {
		return err
	}
	for _, value := range Arr(p["messages"]) {
		message := Obj(value)
		if message["runId"] == runID && message["streaming"] == true {
			message["streaming"] = false
			message["updatedAt"] = now
			if err := emit(tx, threadID, "message.updated", message); err != nil {
				return err
			}
		}
	}
	for _, value := range Arr(p["turnItems"]) {
		item := Obj(value)
		if item["runId"] != runID || !activeRetainedWork(Text(item["status"])) {
			continue
		}
		item["status"] = status
		item["streaming"] = false
		item["completedAt"] = now
		item["updatedAt"] = now
		if err := putItem(tx, p, item); err != nil {
			return err
		}
	}
	for _, value := range Arr(p["nodes"]) {
		node := Obj(value)
		if node["runId"] != runID || !activeRetainedWork(Text(node["status"])) {
			continue
		}
		node["status"] = status
		node["completedAt"] = now
		if err := emit(tx, threadID, "node.updated", node); err != nil {
			return err
		}
	}
	if err := e.finishProviderRecords(tx, p, run, status, nil); err != nil {
		return err
	}
	return tx.CompleteEffect(runID)
}
func activeRetainedWork(status string) bool {
	switch status {
	case "pending", "running", "waiting", "queued", "preparing", "starting":
		return true
	}
	return false
}

const retainedOutputTailUnits = 64 * 1024

func boundedCommandText(text string) (string, bool) {
	units := 0
	cut := len(text)
	for offset := len(text); offset > 0; {
		r, size := utf8.DecodeLastRuneInString(text[:offset])
		cost := 1
		if r > 0xffff {
			cost = 2
		}
		if units+cost > retainedOutputTailUnits {
			break
		}
		units += cost
		offset -= size
		cut = offset
	}
	if cut == 0 {
		return text, false
	}
	tail := text[cut:]
	if newline := strings.IndexByte(tail, '\n'); newline >= 0 && newline+1 < len(tail) {
		tail = tail[newline+1:]
	}
	return tail, true
}
func commandOutputText(item Object) string {
	text := Text(item["output"])
	// Compatibility for the old persisted Claude Bash envelope described by the
	// source commandItemOutput helper; newer raw outputs remain untouched.
	ref := Obj(item["nativeItemRef"])
	at := parseTime(item["startedAt"])
	if at.IsZero() {
		at = parseTime(item["updatedAt"])
	}
	if ref["driver"] == "claudeAgent" && !at.IsZero() && at.Before(time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC)) && strings.HasPrefix(strings.TrimSpace(text), `{"stdout"`) {
		var envelope struct {
			Stdout, Stderr string
			Interrupted    bool
		}
		if json.Unmarshal([]byte(text), &envelope) == nil {
			out, err := envelope.Stdout, envelope.Stderr
			if strings.TrimSpace(out) == "" {
				out = ""
			}
			if strings.TrimSpace(err) == "" {
				err = ""
			}
			if out != "" && err != "" && !strings.HasSuffix(out, "\n") {
				out += "\n"
			}
			return out + err
		}
	}
	return text
}
func (e *Engine) commandOutputSnapshot(ctx context.Context, threadID, itemID string) (Object, error) {
	detail, err := e.GetThread(ctx, threadID)
	if err != nil {
		return nil, retainedError("OrchestrationV2CommandOutputError", threadID, "No such command.")
	}
	p := Obj(detail["projection"])
	if Obj(p["thread"])["deletedAt"] != nil {
		return nil, retainedError("OrchestrationV2CommandOutputError", threadID, "No such command.")
	}
	item := find(p, "turnItems", itemID)
	if item == nil || item["type"] != "command_execution" {
		return nil, retainedError("OrchestrationV2CommandOutputError", threadID, "No such command.")
	}
	return item, nil
}

// Store's one-slot notification is a wakeup, not an output queue: a slow receiver
// always resynchronizes against the durable output and cannot lose the final tail.
func (e *Engine) StreamCommandOutput(ctx context.Context, threadID, itemID string, send func(any) error) error {
	wake, unsubscribe := e.Store.Subscribe()
	defer unsubscribe()
	previous := ""
	havePrevious := false
	lastRunning := false
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		item, err := e.commandOutputSnapshot(ctx, threadID, itemID)
		if err != nil {
			return err
		}
		text := commandOutputText(item)
		if _, hasOutput := item["output"].(string); !hasOutput {
			if havePrevious {
				text = previous
			} else if item["outputOmitted"] == true {
				return retainedError("OrchestrationV2CommandOutputError", threadID, "Command output is not available in the retained projection.")
			}
		}
		running := activeRetainedWork(Text(item["status"]))
		tail, truncated := boundedCommandText(text)
		if !havePrevious || text != previous || running != lastRunning {
			frame := Object{"kind": "replace", "text": tail, "truncated": truncated, "running": running}
			if havePrevious && running && strings.HasPrefix(text, previous) {
				delta := text[len(previous):]
				if len(utf16.Encode([]rune(delta))) <= 16*1024 && delta != "" {
					frame["kind"] = "append"
					frame["text"] = delta
				}
			}
			if err = send(frame); err != nil {
				return err
			}
			previous = text
			lastRunning = running
			havePrevious = true
		}
		if !running {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case _, ok := <-wake:
			if !ok {
				return retainedError("OrchestrationV2CommandOutputError", threadID, "Lost the thread's event stream.")
			}
		}
	}
}
func (e *Engine) StreamPromptSuggestion(ctx context.Context, threadID string, send func(any) error) error {
	wake, unsubscribe := e.Store.Subscribe()
	defer unsubscribe()
	last := ""
	initialized := false
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		var suggestion any
		detail, err := e.GetThread(ctx, threadID)
		if err == nil {
			p := Obj(detail["projection"])
			candidate := Obj(p["promptSuggestion"])
			if Obj(p["thread"])["deletedAt"] == nil && Text(candidate["runId"]) != "" && find(p, "runs", Text(candidate["runId"])) != nil {
				suggestion = Object{"runId": candidate["runId"], "text": Text(candidate["text"])}
			}
		}
		encoded, _ := json.Marshal(suggestion)
		if !initialized || string(encoded) != last {
			if err = send(suggestion); err != nil {
				return err
			}
			initialized = true
			last = string(encoded)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case _, ok := <-wake:
			if !ok {
				return nil
			}
		}
	}
}
