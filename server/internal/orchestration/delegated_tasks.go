package orchestration

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"t3lite.local/server/internal/store"
)

const (
	maxDelegationDepth          = 3
	maxDelegatedResultBytes     = 32_768
	DelegatedRunningTaskNextMsg = "Completion wakes this thread. Do not wait on it or poll it. Continue other work, and end your turn when none is left."
)

func runtimeModeRank(mode string) int {
	switch mode {
	case "approval-required":
		return 0
	case "auto-accept-edits":
		return 1
	case "auto-accept-writes":
		return 2
	case "full-access":
		return 3
	default:
		return 0
	}
}

func resolveDelegationLineage(tx *store.Tx, parentProj Object) (rootID string, depth int, err error) {
	current := Obj(parentProj["thread"])
	seen := map[string]bool{}
	for {
		tid := Text(current["id"])
		if tid == "" || seen[tid] {
			return "", 0, errors.New("invalid thread lineage cycle")
		}
		seen[tid] = true
		lineage := Obj(current["lineage"])
		root := Text(lineage["rootThreadId"])
		parentID := Text(lineage["parentThreadId"])
		if parentID == "" {
			if root == "" {
				root = tid
			}
			return root, depth, nil
		}
		depth++
		if depth >= maxDelegationDepth {
			return "", 0, fmt.Errorf("maximum subagent delegation depth (%d) exceeded", maxDelegationDepth)
		}
		nextProj, getErr := tx.Get("thread", parentID)
		if getErr != nil {
			if root != "" {
				return root, depth, nil
			}
			return tid, depth, nil
		}
		current = Obj(nextProj["thread"])
	}
}

func isDelegatedCommand(kind string) bool {
	switch kind {
	case "delegated_task.request", "delegated_task.wake-policy", "delegated_task.completion-delivery.acknowledge", "delegated_task.completion-delivery.dispose":
		return true
	}
	return false
}

func (e *Engine) dispatchDelegatedCommand(tx *store.Tx, cmd Object) (any, error) {
	switch Text(cmd["type"]) {
	case "delegated_task.request":
		return e.requestDelegatedTaskTx(tx, cmd)
	case "delegated_task.wake-policy":
		return e.updateDelegatedWakePolicyTx(tx, cmd)
	case "delegated_task.completion-delivery.acknowledge":
		return e.markDelegatedCompletionTx(tx, cmd, "acknowledged")
	case "delegated_task.completion-delivery.dispose":
		return e.markDelegatedCompletionTx(tx, cmd, "disposed")
	default:
		return nil, fmt.Errorf("unsupported delegated command %q", cmd["type"])
	}
}

func delegatedParentID(cmd Object) string {
	if id := Text(cmd["parentThreadId"]); id != "" {
		return id
	}
	return Text(cmd["threadId"])
}

func (e *Engine) requestDelegatedTaskTx(tx *store.Tx, cmd Object) (any, error) {
	parentID := delegatedParentID(cmd)
	if parentID == "" {
		return nil, errors.New("parentThreadId is required")
	}
	parentProj, err := tx.Get("thread", parentID)
	if err != nil {
		return nil, err
	}
	parent := Obj(parentProj["thread"])
	if parent["deletedAt"] != nil || parent["archivedAt"] != nil {
		return nil, errors.New("parent thread is not active")
	}
	taskText := strings.TrimSpace(Text(cmd["task"]))
	if taskText == "" {
		taskText = strings.TrimSpace(Text(cmd["prompt"]))
	}
	if taskText == "" {
		return nil, errors.New("delegated task prompt is required")
	}
	rootID, _, err := resolveDelegationLineage(tx, parentProj)
	if err != nil {
		return nil, err
	}
	projectID := Text(parent["projectId"])
	if _, err := tx.Get("project", projectID); err != nil {
		return nil, errors.New("project not found")
	}

	parentSelection := Obj(parent["modelSelection"])
	selection := shallowCloneObject(parentSelection)
	if override := Obj(cmd["modelSelection"]); len(override) > 0 {
		overrideInstance := Text(override["instanceId"])
		if overrideInstance != "" && overrideInstance != Text(parentSelection["instanceId"]) {
			delete(selection, "options")
		}
		if overrideInstance != "" {
			selection["instanceId"] = overrideInstance
		}
		if Text(override["model"]) != "" {
			selection["model"] = override["model"]
		}
		if opts, ok := override["options"]; ok {
			if opts == nil {
				delete(selection, "options")
			} else {
				selection["options"] = opts
			}
		}
	}
	if instID := Text(selection["instanceId"]); instID != "" {
		instances := Obj(Obj(e.Settings())["providerInstances"])
		if Obj(instances[instID]) == nil {
			alias := ""
			switch strings.ToLower(strings.NewReplacer("-", "", "_", "", " ", "").Replace(strings.TrimSpace(instID))) {
			case "claude", "claudecode", "claudeagent", "anthropic":
				alias = "claudeAgent"
			case "codex", "codexcli", "openai":
				alias = "codex"
			case "antigravity", "agy", "gemini":
				alias = "antigravity"
			}
			if alias != "" {
				selection["instanceId"] = alias
			}
		}
	}
	if Text(selection["instanceId"]) == "" || Text(selection["model"]) == "" {
		return nil, errors.New("modelSelection is required")
	}

	parentRuntime := Text(parent["runtimeMode"])
	if parentRuntime == "" {
		parentRuntime = "full-access"
	}
	runtimeMode := Text(cmd["runtimeMode"])
	if runtimeMode == "" || runtimeMode == "inherit" {
		runtimeMode = parentRuntime
	} else if runtimeModeRank(runtimeMode) > runtimeModeRank(parentRuntime) {
		return nil, fmt.Errorf("requested runtimeMode %q exceeds parent runtimeMode %q", runtimeMode, parentRuntime)
	}

	parentInteraction := Text(parent["interactionMode"])
	if parentInteraction == "" {
		parentInteraction = "default"
	}
	interactionMode := Text(cmd["interactionMode"])
	if interactionMode == "" || interactionMode == "inherit" {
		interactionMode = parentInteraction
	}

	wakePolicy := Text(cmd["wakePolicy"])
	switch wakePolicy {
	case "", "on_complete":
		wakePolicy = "on_complete"
	case "wait", "none":
	default:
		return nil, fmt.Errorf("invalid wakePolicy %q", wakePolicy)
	}

	taskID := Text(cmd["taskId"])
	if taskID == "" {
		taskID = "subagent:" + ID()
	}
	childThreadID := Text(cmd["childThreadId"])
	if childThreadID == "" {
		childThreadID = "thread:subagent:" + ID()
	}
	if existing, getErr := tx.Get("thread", childThreadID); getErr == nil && existing != nil {
		return nil, errors.New("delegated child thread already exists")
	}

	title := strings.TrimSpace(Text(cmd["title"]))
	if title == "" {
		firstLine := strings.TrimSpace(strings.SplitN(taskText, "\n", 2)[0])
		title = clip(firstLine, 80)
		if title == "" {
			title = "Subagent task"
		}
	}
	role := strings.TrimSpace(Text(cmd["role"]))
	if role == "" {
		role = "general"
	}

	driver := Text(selection["instanceId"])
	if settings := e.Settings(); settings != nil {
		if inst := Obj(Obj(settings["providerInstances"])[driver]); Text(inst["driver"]) != "" {
			driver = Text(inst["driver"])
		}
	}

	now := Now()
	childThread := Object{
		"id":                     childThreadID,
		"projectId":              projectID,
		"title":                  title,
		"providerInstanceId":     selection["instanceId"],
		"modelSelection":         selection,
		"runtimeMode":            runtimeMode,
		"interactionMode":        interactionMode,
		"branch":                 parent["branch"],
		"worktreePath":           parent["worktreePath"],
		"activeProviderThreadId": nil,
		"lineage": Object{
			"parentThreadId":       parentID,
			"relationshipToParent": "subagent",
			"rootThreadId":         rootID,
		},
		"forkedFrom":      nil,
		"createdAt":       now,
		"updatedAt":       now,
		"archivedAt":      nil,
		"settledOverride": nil,
		"settledAt":       nil,
		"lastVisitedAt":   nil,
		"deletedAt":       nil,
		"createdBy":      "agent",
		"creationSource": "mcp",
		"pullRequests":   []any{},
	}
	childProj := Object{"thread": childThread, "updatedAt": now}
	for _, key := range projectionKeys {
		childProj[key] = []any{}
	}
	if err := emit(tx, childThreadID, "thread.created", childThread); err != nil {
		return nil, err
	}

	initMsgID := Text(cmd["initialMessageId"])
	if initMsgID == "" {
		initMsgID = "msg:delegated:" + ID()
	}
	if err := e.enqueueMessage(tx, childProj, Object{
		"type":           "message.dispatch",
		"commandId":      Text(cmd["commandId"]),
		"threadId":       childThreadID,
		"messageId":      initMsgID,
		"text":           taskText,
		"attachments":    []any{},
		"dispatchMode":   Object{"type": "start_immediately"},
		"createdBy":      "agent",
		"creationSource": "mcp",
		"senderThreadId": parentID,
	}); err != nil {
		return nil, err
	}
	if err := persist(tx, childProj); err != nil {
		return nil, err
	}

	childRuns := Arr(childProj["runs"])
	childRun := Obj(childRuns[len(childRuns)-1])
	childRunID := Text(childRun["id"])
	childNodeID := Text(childRun["rootNodeId"])
	parentRunID := Text(activeCoreRun(parentProj)["id"])
	parentNodeID := Text(activeCoreRun(parentProj)["rootNodeId"])
	if parentRunID == "" {
		if latest := coreLatestExecuted(parentProj, ""); latest != nil {
			parentRunID = Text(latest["id"])
			parentNodeID = Text(latest["rootNodeId"])
		}
	}
	var parentRunRef any
	var nodeParentRef any
	rootNodeID := taskID
	subParentNodeID := taskID
	if parentRunID != "" {
		parentRunRef = parentRunID
		nodeParentRef = parentNodeID
		rootNodeID = parentNodeID
		subParentNodeID = parentNodeID
	}

	node := newNode(taskID, parentID, parentRunID, rootNodeID, "subagent")
	node["runId"] = parentRunRef
	node["parentNodeId"] = nodeParentRef
	node["status"] = "pending"
	upsert(parentProj, "nodes", node)
	if err := emit(tx, parentID, "node.updated", node); err != nil {
		return nil, err
	}

	sub := Object{
		"id":                 taskID,
		"threadId":           parentID,
		"runId":              parentRunRef,
		"parentNodeId":       subParentNodeID,
		"origin":             "app_owned",
		"createdBy":          "agent",
		"driver":             driver,
		"providerInstanceId": selection["instanceId"],
		"providerThreadId":   nil,
		"childThreadId":      childThreadID,
		"childRunId":         childRunID,
		"childNodeId":        childNodeID,
		"nativeTaskRef":      nil,
		"prompt":             truncateDetail(taskText, 8192),
		"title":              truncateDetail(title, 256),
		"role":               role,
		"model":              selection["model"],
		"modelSelection":     selection,
		"status":             "pending",
		"result":             nil,
		"wakePolicy":         wakePolicy,
		"startedAt":          now,
		"completedAt":        nil,
		"updatedAt":          now,
	}
	upsert(parentProj, "subagents", sub)
	if err := emit(tx, parentID, "subagent.updated", sub); err != nil {
		return nil, err
	}

	item := newItem(parentProj, "item:"+taskID, parentID, parentRunID, taskID, "subagent")
	item["runId"] = parentRunRef
	item["subagentId"] = taskID
	copyFields(item, sub, "origin", "driver", "providerInstanceId", "childThreadId", "prompt", "title", "status", "result", "startedAt", "completedAt", "updatedAt")
	item["result"] = nil
	if err := putItem(tx, parentProj, item); err != nil {
		return nil, err
	}
	if err := persist(tx, parentProj); err != nil {
		return nil, err
	}
	return Object{
		"sequence":      tx.Sequence(),
		"taskId":        taskID,
		"childThreadId": childThreadID,
		"childRunId":    childRunID,
		"childNodeId":   childNodeID,
	}, nil
}

func (e *Engine) updateDelegatedWakePolicyTx(tx *store.Tx, cmd Object) (any, error) {
	parentID := delegatedParentID(cmd)
	taskID := Text(cmd["taskId"])
	policy := Text(cmd["wakePolicy"])
	if policy != "on_complete" && policy != "wait" && policy != "none" {
		return nil, fmt.Errorf("invalid wakePolicy %q", policy)
	}
	p, err := tx.Get("thread", parentID)
	if err != nil {
		return nil, err
	}
	sub := find(p, "subagents", taskID)
	if sub == nil || sub["origin"] != "app_owned" {
		return nil, store.ErrNotFound
	}
	sub["wakePolicy"] = policy
	sub["updatedAt"] = Now()
	upsert(p, "subagents", sub)
	if err := emit(tx, parentID, "subagent.updated", sub); err != nil {
		return nil, err
	}
	if err := persist(tx, p); err != nil {
		return nil, err
	}
	return Object{"sequence": tx.Sequence()}, nil
}

func (e *Engine) markDelegatedCompletionTx(tx *store.Tx, cmd Object, state string) (any, error) {
	parentID := delegatedParentID(cmd)
	taskID := Text(cmd["taskId"])
	p, err := tx.Get("thread", parentID)
	if err != nil {
		return nil, err
	}
	sub := find(p, "subagents", taskID)
	if sub == nil || sub["origin"] != "app_owned" {
		return nil, store.ErrNotFound
	}
	sub["completionDeliveryState"] = state
	if state == "acknowledged" {
		sub["completionAcknowledgedAt"] = Now()
	}
	sub["updatedAt"] = Now()
	upsert(p, "subagents", sub)
	if err := emit(tx, parentID, "subagent.updated", sub); err != nil {
		return nil, err
	}
	if err := persist(tx, p); err != nil {
		return nil, err
	}
	return Object{"sequence": tx.Sequence()}, nil
}

func findDelegatedSubagent(parentProj Object, childThreadID string) Object {
	for _, raw := range Arr(parentProj["subagents"]) {
		sub := Obj(raw)
		if sub["origin"] == "app_owned" && Text(sub["childThreadId"]) == childThreadID {
			return sub
		}
	}
	return nil
}

func (e *Engine) syncDelegatedChildStart(tx *store.Tx, childProj, childRun Object) error {
	childThread := Obj(childProj["thread"])
	lineage := Obj(childThread["lineage"])
	parentID := Text(lineage["parentThreadId"])
	if parentID == "" || Text(lineage["relationshipToParent"]) != "subagent" {
		return nil
	}
	parentProj, err := tx.Get("thread", parentID)
	if err != nil {
		return nil
	}
	sub := findDelegatedSubagent(parentProj, Text(childThread["id"]))
	if sub == nil || !activeRetainedWork(Text(sub["status"])) {
		return nil
	}
	now := Now()
	sub["status"] = "running"
	sub["childRunId"] = childRun["id"]
	sub["updatedAt"] = now
	upsert(parentProj, "subagents", sub)
	if err := emit(tx, parentID, "subagent.updated", sub); err != nil {
		return err
	}
	if node := find(parentProj, "nodes", Text(sub["id"])); node != nil {
		node["status"] = "running"
		upsert(parentProj, "nodes", node)
		if err := emit(tx, parentID, "node.updated", node); err != nil {
			return err
		}
	}
	if item := find(parentProj, "turnItems", "item:"+Text(sub["id"])); item != nil {
		item["status"] = "running"
		item["updatedAt"] = now
		if err := putItem(tx, parentProj, item); err != nil {
			return err
		}
	}
	return persist(tx, parentProj)
}

func extractChildAssistantSummary(childProj Object, runID, status string, runErr error) string {
	messages := Arr(childProj["messages"])
	for i := len(messages) - 1; i >= 0; i-- {
		m := Obj(messages[i])
		if m["role"] == "assistant" && (runID == "" || m["runId"] == runID) {
			if text := strings.TrimSpace(Text(m["text"])); text != "" {
				return truncateDetail(text, maxDelegatedResultBytes)
			}
		}
	}
	if status == "failed" && runErr != nil {
		return truncateDetail(strings.TrimSpace(runErr.Error()), maxDelegatedResultBytes)
	}
	return ""
}

func (e *Engine) syncDelegatedChildFinish(tx *store.Tx, childProj, childRun Object, status string, runErr error) error {
	childThread := Obj(childProj["thread"])
	childThreadID := Text(childThread["id"])
	lineage := Obj(childThread["lineage"])
	parentID := Text(lineage["parentThreadId"])
	if parentID == "" || Text(lineage["relationshipToParent"]) != "subagent" {
		return nil
	}
	parentProj, err := tx.Get("thread", parentID)
	if err != nil {
		return nil
	}
	sub := findDelegatedSubagent(parentProj, childThreadID)
	if sub == nil {
		return nil
	}
	childRunID := Text(childRun["id"])
	mappedStatus := status
	switch mappedStatus {
	case "completed", "failed", "cancelled", "interrupted":
	default:
		mappedStatus = "interrupted"
	}
	summary := extractChildAssistantSummary(childProj, childRunID, mappedStatus, runErr)
	now := Now()
	sub["status"] = mappedStatus
	sub["completedAt"] = now
	sub["updatedAt"] = now
	sub["latestTerminalRunId"] = childRunID
	sub["latestTerminalStatus"] = mappedStatus
	if summary != "" {
		sub["result"] = summary
		sub["latestTerminalSummary"] = summary
	} else {
		sub["latestTerminalSummary"] = nil
	}
	upsert(parentProj, "subagents", sub)
	if err := emit(tx, parentID, "subagent.updated", sub); err != nil {
		return err
	}
	if node := find(parentProj, "nodes", Text(sub["id"])); node != nil {
		node["status"] = mappedStatus
		node["completedAt"] = now
		upsert(parentProj, "nodes", node)
		if err := emit(tx, parentID, "node.updated", node); err != nil {
			return err
		}
	}
	if item := find(parentProj, "turnItems", "item:"+Text(sub["id"])); item != nil {
		item["status"] = mappedStatus
		item["completedAt"] = now
		item["updatedAt"] = now
		if summary != "" {
			item["result"] = summary
		}
		if err := putItem(tx, parentProj, item); err != nil {
			return err
		}
	}

	parent := Obj(parentProj["thread"])
	taskID := Text(sub["id"])
	if sub["wakePolicy"] == "on_complete" && parent["deletedAt"] == nil && parent["archivedAt"] == nil && Text(sub["completionDeliveredRunId"]) != childRunID {
		sub["completionDeliveredRunId"] = childRunID
		upsert(parentProj, "subagents", sub)
		if err := emit(tx, parentID, "subagent.updated", sub); err != nil {
			return err
		}
		wakeText := fmt.Sprintf("Subagent task \"%s\" (%s) finished with status: %s.", Text(sub["title"]), taskID, mappedStatus)
		if summary != "" {
			wakeText += "\n\n" + truncateDetail(summary, 16_384)
		}
		wakeMsg := Object{
			"type":           "message.dispatch",
			"commandId":      "delegated-wake:" + taskID + ":" + childRunID,
			"threadId":       parentID,
			"messageId":      "msg:delegated-wake:" + ID(),
			"text":           wakeText,
			"attachments":    []any{},
			"dispatchMode":   Object{"type": "queue_after_active"},
			"createdBy":      "system",
			"creationSource": "mcp",
			"senderThreadId": childThreadID,
		}
		wakeParentRunID := Text(sub["runId"])
		if wakeParentRunID == "" {
			if latest := coreLatestExecuted(parentProj, ""); latest != nil {
				wakeParentRunID = Text(latest["id"])
			}
		}
		if wakeParentRunID != "" {
			wakeMsg["delegatedCompletion"] = Object{
				"parentRunId": wakeParentRunID,
				"generation":  1,
				"taskIds":     []any{taskID},
			}
		}
		if err := e.enqueueMessage(tx, parentProj, wakeMsg); err != nil {
			return err
		}
	}
	return persist(tx, parentProj)
}

func (e *Engine) RequestDelegatedTask(ctx context.Context, cmd Object) (Object, error) {
	payload := shallowCloneObject(cmd)
	payload["type"] = "delegated_task.request"
	if Text(payload["commandId"]) == "" {
		payload["commandId"] = "delegated:" + ID()
	}
	parentID := delegatedParentID(payload)
	payload["threadId"] = parentID
	payload["parentThreadId"] = parentID
	res, err := e.Dispatch(ctx, payload)
	if err != nil {
		return nil, err
	}
	taskID := Text(Obj(res)["taskId"])
	return e.GetDelegatedTaskStatus(ctx, parentID, taskID)
}

func (e *Engine) SetDelegatedTaskWakePolicy(ctx context.Context, parentThreadID, taskID, policy string) error {
	_, err := e.Dispatch(ctx, Object{
		"type":           "delegated_task.wake-policy",
		"commandId":      "delegated-wake-policy:" + ID(),
		"threadId":       parentThreadID,
		"parentThreadId": parentThreadID,
		"taskId":         taskID,
		"wakePolicy":     policy,
	})
	return err
}

func (e *Engine) GetDelegatedTaskStatus(ctx context.Context, parentThreadID, taskID string) (Object, error) {
	var out Object
	err := e.Store.View(ctx, func(tx *store.Tx) error {
		parentProj, err := tx.Get("thread", parentThreadID)
		if err != nil {
			return err
		}
		sub := find(parentProj, "subagents", taskID)
		if sub == nil || sub["origin"] != "app_owned" {
			return store.ErrNotFound
		}
		childThreadID := Text(sub["childThreadId"])
		childProj, _ := tx.Get("thread", childThreadID)
		status := Text(sub["status"])
		if status == "" || status == "pending" {
			status = "queued"
		}
		hasPendingQuestion := false
		var pendingApproval any = nil
		if childProj != nil {
			for _, raw := range Arr(childProj["runtimeRequests"]) {
				req := Obj(raw)
				if req["status"] != "pending" {
					continue
				}
				kind := Text(req["kind"])
				if kind == "question" {
					hasPendingQuestion = true
				} else if pendingApproval == nil {
					node := find(childProj, "nodes", Text(req["nodeId"]))
					pendingApproval = Object{
						"requestId": req["id"],
						"kind":      kind,
						"runId":     node["runId"],
					}
				}
			}
		}
		var summary any = sub["result"]
		var latestTerminalRunID any = sub["latestTerminalRunId"]
		var latestTerminalStatus any = sub["latestTerminalStatus"]
		var latestTerminalSummary any = sub["latestTerminalSummary"]
		workState := "working"
		if !isLive(status) {
			workState = "result_available"
		}
		selection := Obj(sub["modelSelection"])
		out = Object{
			"taskId":                                taskID,
			"childThreadId":                         childThreadID,
			"childRunId":                            sub["childRunId"],
			"childNodeId":                           sub["childNodeId"],
			"status":                                status,
			"workState":                             workState,
			"hasPendingChildRuns":                   isLive(status),
			"latestTerminalRunId":                   latestTerminalRunID,
			"latestTerminalStatus":                  latestTerminalStatus,
			"latestTerminalSummary":                 latestTerminalSummary,
			"latestTerminalResultContextTransferId": nil,
			"providerInstanceId":                    sub["providerInstanceId"],
			"model":                                 selection["model"],
			"executedModel":                         nil,
			"summary":                               summary,
			"resultContextTransferId":               nil,
			"hasPendingQuestion":                    hasPendingQuestion,
			"pendingApproval":                       pendingApproval,
			"waitTimedOut":                          false,
		}
		if opts := Arr(selection["options"]); len(opts) > 0 {
			out["options"] = opts
		}
		if isLive(status) {
			out["next"] = DelegatedRunningTaskNextMsg
		}
		return nil
	})
	return out, err
}

func (e *Engine) CancelDelegatedTask(ctx context.Context, parentThreadID, taskID, reason string) (Object, error) {
	e.mu.Lock()
	var childToCancel string
	var resultStatus string
	_, err := e.Store.Update(ctx, "delegated-cancel:"+ID(), Object{"type": "delegated_task.cancel", "threadId": parentThreadID, "taskId": taskID, "reason": reason}, func(tx *store.Tx) (any, error) {
		parentProj, err := tx.Get("thread", parentThreadID)
		if err != nil {
			return nil, err
		}
		sub := find(parentProj, "subagents", taskID)
		if sub == nil || sub["origin"] != "app_owned" {
			return nil, store.ErrNotFound
		}
		currentStatus := Text(sub["status"])
		if !isLive(currentStatus) {
			resultStatus = currentStatus
			return Object{"status": resultStatus}, nil
		}
		sub["wakePolicy"] = "none"
		childThreadID := Text(sub["childThreadId"])
		childProj, childErr := tx.Get("thread", childThreadID)
		if childErr == nil && activeCoreRun(childProj) != nil {
			if err := e.stopThread(tx, childProj); err != nil {
				return nil, err
			}
			if err := persist(tx, childProj); err != nil {
				return nil, err
			}
			childToCancel = childThreadID
			resultStatus = "cancel_requested"
			sub["updatedAt"] = Now()
			upsert(parentProj, "subagents", sub)
			if err := emit(tx, parentThreadID, "subagent.updated", sub); err != nil {
				return nil, err
			}
			return nil, persist(tx, parentProj)
		}
		// Child wasn't actively running (e.g. still queued); cancel queued runs and settle immediately.
		if childErr == nil {
			for _, raw := range Arr(childProj["runs"]) {
				run := Obj(raw)
				if run["status"] == "queued" {
					_ = e.cancelQueued(tx, childProj, run)
				}
			}
			if err := persist(tx, childProj); err != nil {
				return nil, err
			}
		}
		now := Now()
		sub["status"] = "cancelled"
		sub["completedAt"] = now
		sub["updatedAt"] = now
		sub["latestTerminalStatus"] = "cancelled"
		upsert(parentProj, "subagents", sub)
		if err := emit(tx, parentThreadID, "subagent.updated", sub); err != nil {
			return nil, err
		}
		if node := find(parentProj, "nodes", taskID); node != nil {
			node["status"] = "cancelled"
			node["completedAt"] = now
			upsert(parentProj, "nodes", node)
			if err := emit(tx, parentThreadID, "node.updated", node); err != nil {
				return nil, err
			}
		}
		if item := find(parentProj, "turnItems", "item:"+taskID); item != nil {
			item["status"] = "cancelled"
			item["completedAt"] = now
			item["updatedAt"] = now
			if err := putItem(tx, parentProj, item); err != nil {
				return nil, err
			}
		}
		resultStatus = "cancelled"
		return nil, persist(tx, parentProj)
	})
	if err == nil && childToCancel != "" {
		if cancel := e.running[childToCancel]; cancel != nil {
			cancel()
		}
	}
	e.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return Object{"taskId": taskID, "status": resultStatus}, nil
}
