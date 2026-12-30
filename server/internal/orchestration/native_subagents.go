package orchestration

import (
	"context"
	"errors"
	"strings"
	"time"

	"t3lite.local/server/internal/store"
)

// A provider's task/thread handle is neither a public identifier nor durable
// authority to stop work. Map it to a fresh node inside the live attempt only.
func (a *liveAttempt) childNode(event RunEvent) string {
	native := Text(event.Data["id"])
	if native == "" || len(native) > 1024 {
		return ""
	}
	node, ok := a.childNodes.Load(native)
	if !ok && event.Type == "subagent.started" {
		node, _ = a.childNodes.LoadOrStore(native, "subagent:"+ID())
	}
	if node == nil {
		return ""
	}
	id := node.(string)
	if event.Data["canStop"] == true && event.Type != "subagent.completed" {
		a.childTargets.Store(id, native)
	}
	if event.Type == "subagent.completed" {
		a.childTargets.Delete(id)
	}
	return id
}

func appendChildProgress(child Object, value string) {
	line := truncateDetail(strings.TrimSpace(value), 512)
	if line == "" {
		return
	}
	previous := Text(child["progress"])
	if previous == line || strings.HasSuffix(previous, "\n"+line) {
		return
	}
	if previous != "" {
		line = previous + "\n" + line
	}
	lines := strings.Split(line, "\n")
	child["progress"] = strings.Join(lines[max(0, len(lines)-12):], "\n")
}

// The provider adapter supplies a safe display label, never raw tool input/output.
// Reconstruct each step instead of persisting arbitrary provider metadata. Keep the
// tail bounded because every update is also sent to clients as a full child record.
const maxChildSteps = 32

// Only persist the provider's bounded display fields. Never forward an entire
// input/result object: each step also travels in subsequent timeline updates.
func childToolPreview(src Object) Object {
	if len(src) == 0 {
		return nil
	}
	preview := Object{}
	remaining := 2048
	for _, key := range []string{"filePath", "command", "pattern", "oldText", "newText", "content", "output"} {
		text, ok := src[key].(string)
		if !ok {
			continue
		}
		if len(text) > remaining {
			preview["truncated"] = true
			if remaining <= len(TruncationMarker) {
				continue
			}
			text = truncateDetail(text, remaining)
		}
		preview[key] = text
		remaining -= len(text)
	}
	for _, key := range []string{"offset", "limit", "exitCode"} {
		switch n := src[key].(type) {
		case int:
			preview[key] = n
		case float64:
			if float64(int(n)) == n {
				preview[key] = int(n)
			}
		}
	}
	if len(preview) == 0 {
		return nil
	}
	if src["truncated"] == true {
		preview["truncated"] = true
	}
	return preview
}

func appendChildStep(child, step Object) {
	kind, status := Text(step["kind"]), Text(step["status"])
	if kind != "tool" && kind != "progress" {
		return
	}
	switch status {
	case "running", "completed", "failed", "info":
	default:
		return
	}
	label := strings.TrimSpace(truncateDetail(strings.TrimSpace(Text(step["label"])), 192))
	if label == "" {
		return
	}
	steps := Arr(child["activitySteps"])
	seq := 1
	if n := len(steps); n > 0 {
		seq += integer(Obj(steps[n-1])["seq"])
		steps = steps[max(0, n-maxChildSteps+1):]
	}
	entry := Object{"seq": seq, "at": Now(), "kind": kind, "label": label, "status": status}
	if ordinal := integer(step["callOrdinal"]); kind == "tool" && ordinal > 0 {
		entry["callOrdinal"] = ordinal
		if detail := childToolPreview(Obj(step["detail"])); detail != nil {
			entry["detail"] = detail
		}
	}
	child["activitySteps"] = append(steps, entry)
}

func recordNativeChild(tx *store.Tx, p, run Object, event RunEvent, id string, stoppable bool) error {
	if id == "" || !isLive(Text(run["status"])) {
		return nil
	}
	data := event.Data
	child := find(p, "subagents", id)
	driver := Text(data["driver"])
	if child == nil {
		if event.Type != "subagent.started" || (driver != "claudeAgent" && driver != "codex" && driver != "antigravity") {
			return nil
		}
		child = Object{"id": id, "threadId": run["threadId"], "runId": run["id"], "parentNodeId": run["rootNodeId"], "origin": "provider_native", "createdBy": "agent", "driver": driver, "providerInstanceId": run["providerInstanceId"], "providerThreadId": nil, "childThreadId": nil, "nativeTaskRef": nil, "prompt": "", "title": nil, "model": nil, "status": "running", "result": nil, "startedAt": Now(), "completedAt": nil}
	} else if child["runId"] != run["id"] || child["origin"] != "provider_native" || !activeRetainedWork(Text(child["status"])) || (driver != "" && child["driver"] != driver) {
		return nil
	}
	// A late full tool frame can enrich a previously empty streaming block.
	if title := strings.TrimSpace(Text(data["title"])); title != "" {
		child["title"] = truncateDetail(title, 256)
	}
	if prompt := Text(data["prompt"]); prompt != "" {
		child["prompt"] = truncateDetail(prompt, 8192)
	}
	if model := strings.TrimSpace(Text(data["model"])); model != "" {
		child["model"] = truncateDetail(model, 128)
	}
	if bg, ok := data["background"].(bool); ok {
		child["background"] = bg
	}
	if data["canStop"] == true && stoppable && child["driver"] == "claudeAgent" && child["canStop"] == nil {
		child["canStop"] = true
	}
	appendChildProgress(child, Text(data["progress"]))
	if step, ok := data["step"].(map[string]any); ok {
		appendChildStep(child, step)
	}
	if event.Type == "subagent.completed" {
		status := Text(data["status"])
		switch status {
		case "completed", "failed", "cancelled", "interrupted":
		default:
			status = "interrupted"
		}
		child["status"], child["completedAt"] = status, Now()
		delete(child, "canStop")
		if result := Text(data["result"]); result != "" {
			child["result"] = truncateDetail(result, 32768)
		}
	}
	return putNativeChild(tx, p, child)
}

func putNativeChild(tx *store.Tx, p, child Object) error {
	id, tid, rid := Text(child["id"]), Text(child["threadId"]), Text(child["runId"])
	node := find(p, "nodes", id)
	fresh := node == nil
	if fresh {
		node = newNode(id, tid, rid, Text(child["parentNodeId"]), "subagent")
		node["parentNodeId"], node["startedAt"] = child["parentNodeId"], child["startedAt"]
	}
	if fresh || node["status"] != child["status"] {
		node["status"], node["completedAt"] = child["status"], child["completedAt"]
		upsert(p, "nodes", node)
		if err := emit(tx, tid, "node.updated", node); err != nil {
			return err
		}
	}
	child["updatedAt"] = Now()
	upsert(p, "subagents", child)
	if err := emit(tx, tid, "subagent.updated", child); err != nil {
		return err
	}
	item := find(p, "turnItems", "item:"+id)
	if item == nil {
		item = newItem(p, "item:"+id, tid, rid, id, "subagent")
		item["subagentId"] = id
	}
	delete(item, "canStop")
	copyFields(item, child, "origin", "driver", "providerInstanceId", "childThreadId", "prompt", "title", "status", "progress", "result", "startedAt", "completedAt", "updatedAt", "canStop", "background")
	// Keep activitySteps on the card for initial creation and terminal snapshots/exports;
	// omit it on intermediate progress ticks where subagent.updated already carries it.
	if fresh || child["completedAt"] != nil {
		copyFields(item, child, "activitySteps")
	} else {
		delete(item, "activitySteps")
	}
	// Nullable fields are required even before the provider supplies a value.
	item["childThreadId"], item["result"] = nil, child["result"]
	return putItem(tx, p, item)
}

func interruptUnfinishedChildren(tx *store.Tx, p, run Object) error {
	for _, raw := range Arr(p["subagents"]) {
		child := Obj(raw)
		if child["runId"] != run["id"] || child["origin"] != "provider_native" || child["childThreadId"] != nil || !strings.HasPrefix(Text(child["id"]), "subagent:") || !activeRetainedWork(Text(child["status"])) {
			continue
		}
		// A parent result is not evidence of successful child completion.
		child["status"], child["completedAt"] = "interrupted", Now()
		delete(child, "canStop")
		if err := putNativeChild(tx, p, child); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) queueChildStop(tx *store.Tx, p, cmd Object) error {
	id := Text(cmd["subagentId"])
	child := find(p, "subagents", id)
	run := activeCoreRun(p)
	if e.StopSubagent == nil || run == nil || cmd["runId"] != run["id"] || child == nil || child["runId"] != run["id"] || child["threadId"] != cmd["threadId"] || child["origin"] != "provider_native" || child["childThreadId"] != nil || child["driver"] != "claudeAgent" || child["canStop"] != true || child["status"] != "running" {
		return errors.New("subagent is not independently stoppable on this run")
	}
	child["canStop"] = false
	if err := putNativeChild(tx, p, child); err != nil {
		return err
	}
	return tx.Enqueue(ID(), "subagent.stop", Object{"threadId": cmd["threadId"], "runId": run["id"], "subagentId": id})
}

func (e *Engine) dispatchChildStop(ctx context.Context, effect store.Effect) {
	if claimed, err := e.Store.ClaimEffect(ctx, effect.ID); err != nil || !claimed {
		return
	}
	rid, id, tid := Text(effect.Payload["runId"]), Text(effect.Payload["subagentId"]), Text(effect.Payload["threadId"])
	e.mu.Lock()
	a := e.attempts[rid]
	e.mu.Unlock()
	e.wg.Go(func() {
		confirmed := false
		if a != nil && e.StopSubagent != nil {
			if target, ok := a.childTargets.Load(id); ok {
				timeout, cancel := context.WithTimeout(a.ctx, 15*time.Second)
				if timeout.Err() == nil {
					confirmed = e.StopSubagent(timeout, rid, target.(string)) == nil
				}
				cancel()
			}
		}
		_, _ = e.Store.Update(context.WithoutCancel(ctx), "", nil, func(tx *store.Tx) (any, error) {
			if !confirmed {
				p, err := tx.Get("thread", tid)
				if err != nil && !errors.Is(err, store.ErrNotFound) {
					return nil, err
				}
				if child := find(p, "subagents", id); child != nil && child["runId"] == rid && child["status"] == "running" && Obj(p["thread"])["deletedAt"] == nil {
					child["canStop"] = true
					appendChildProgress(child, "Stop could not be confirmed. No automatic retry.")
					if err := putNativeChild(tx, p, child); err != nil {
						return nil, err
					}
					if err := persist(tx, p); err != nil {
						return nil, err
					}
				}
			}
			return nil, tx.CompleteEffect(effect.ID)
		})
	})
}
