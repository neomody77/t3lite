package orchestration

import (
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"t3lite.local/server/internal/store"
)

func transferCreationFields(cmd Object) (Object, error) {
	fields := Object{"createdBy": "user", "creationSource": "web", "createdAt": Now()}
	copyFields(fields, cmd, "createdBy", "creationSource", "createdAt")
	switch fields["createdBy"] {
	case "user", "agent", "system":
	default:
		return nil, errors.New("invalid createdBy")
	}
	switch fields["creationSource"] {
	case "web", "mobile", "mcp", "provider", "server":
	default:
		return nil, errors.New("invalid creationSource")
	}
	if _, err := time.Parse(time.RFC3339Nano, Text(fields["createdAt"])); err != nil {
		return nil, errors.New("invalid createdAt")
	}
	return fields, nil
}

func runForSourcePoint(p, point Object) Object {
	var id string
	switch point["type"] {
	case "latest_stable":
		// Go does not create Git checkpoints, so completion is the stable boundary.
		var latest Object
		for _, v := range Arr(p["runs"]) {
			run := Obj(v)
			if run["status"] == "completed" && (latest == nil || integer(run["ordinal"]) > integer(latest["ordinal"])) {
				latest = run
			}
		}
		return latest
	case "run":
		id = Text(point["runId"])
	case "checkpoint":
		checkpointID := Text(point["checkpointId"])
		if checkpointID == "" {
			return nil
		}
		checkpoint := find(p, "checkpoints", checkpointID)
		if checkpoint["threadId"] != nil && checkpoint["threadId"] != Obj(p["thread"])["id"] {
			return nil
		}
		id = Text(checkpoint["runId"])
	}
	if id == "" {
		return nil
	}
	return find(p, "runs", id)
}

func sourceProviderTurn(p, run Object) Object {
	attemptID := Text(run["activeAttemptId"])
	if attemptID == "" {
		return nil
	}
	var latest Object
	for _, v := range Arr(p["providerTurns"]) {
		turn := Obj(v)
		if turn["runAttemptId"] == attemptID && (latest == nil || integer(turn["ordinal"]) > integer(latest["ordinal"])) {
			latest = turn
		}
	}
	if latest == nil {
		if id := Text(find(p, "attempts", attemptID)["providerTurnId"]); id != "" {
			return find(p, "providerTurns", id)
		}
	}
	return latest
}

func contextSourcePointForRun(p, run Object) Object {
	point := Object{"threadId": Obj(p["thread"])["id"]}
	if run == nil {
		return point
	}
	point["runId"] = run["id"]
	if run["checkpointId"] != nil {
		point["checkpointId"] = run["checkpointId"]
	}
	if id := Text(run["providerThreadId"]); id != "" {
		if ref := find(p, "providerThreads", id)["nativeThreadRef"]; ref != nil {
			point["providerThreadRef"] = ref
		}
	}
	if ref := sourceProviderTurn(p, run)["nativeTurnRef"]; ref != nil {
		point["providerTurnRef"] = ref
	}
	return point
}

func validateForkSource(p Object, sideChat bool) error {
	t := Obj(p["thread"])
	if t["deletedAt"] != nil {
		return errors.New("source thread deleted")
	}
	switch t["runtimeMode"] {
	case "approval-required", "auto-accept-edits", "auto", "full-access":
	default:
		return errors.New("invalid source runtime mode")
	}
	if t["interactionMode"] != "default" && t["interactionMode"] != "plan" {
		return errors.New("invalid source interaction mode")
	}
	if !sideChat {
		return nil
	}
	lineage := Obj(t["lineage"])
	if lineage["sideChat"] == true {
		return errors.New("a side chat cannot start another side chat")
	}
	if lineage["relationshipToParent"] == "subagent" || t["delegatedFrom"] != nil {
		return errors.New("a subagent cannot start a side chat")
	}
	latest := coreLatestExecuted(p, "")
	if t["worktreePath"] == nil && latest["startedAt"] == nil && Obj(latest["workspacePreparation"])["type"] == "worktree" {
		switch latest["status"] {
		case "preparing", "failed", "interrupted":
			return errors.New("start the side chat once the source worktree is set up")
		}
	}
	return nil
}

func (e *Engine) forkThread(tx *store.Tx, cmd Object) (any, error) {
	sourceID, targetID := Text(cmd["sourceThreadId"]), Text(cmd["targetThreadId"])
	if strings.TrimSpace(sourceID) == "" || strings.TrimSpace(targetID) == "" || sourceID == targetID {
		return nil, errors.New("distinct sourceThreadId and targetThreadId are required")
	}
	creation, err := transferCreationFields(cmd)
	if err != nil {
		return nil, err
	}
	sideChat, ok := cmd["sideChat"].(bool)
	if _, provided := cmd["sideChat"]; provided && !ok {
		return nil, errors.New("invalid sideChat")
	}
	parent, err := tx.Get("thread", sourceID)
	if err != nil {
		return nil, err
	}
	source := Obj(parent["thread"])
	if source["id"] != sourceID || Text(Obj(source["lineage"])["rootThreadId"]) == "" {
		return nil, errors.New("invalid fork source identity")
	}
	if err := validateForkSource(parent, sideChat); err != nil {
		return nil, err
	}
	project, err := tx.Get("project", Text(source["projectId"]))
	if err != nil {
		return nil, err
	}
	if project["deletedAt"] != nil {
		return nil, errors.New("source project deleted")
	}
	if _, err := tx.Get("thread", targetID); err == nil {
		return nil, errors.New("target thread already exists")
	} else if !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	point := Obj(cmd["sourcePoint"])
	run := runForSourcePoint(parent, point)
	if run == nil {
		if !sideChat || point["type"] != "latest_stable" {
			return nil, errors.New("no stable source run was found for fork")
		}
	} else {
		if run["threadId"] != sourceID || Text(run["id"]) == "" {
			return nil, errors.New("invalid fork source run identity")
		}
		if !handoffTerminal(run) {
			return nil, fmt.Errorf("fork source run %s is %s; in-progress and rolled-back runs cannot be forked", run["id"], run["status"])
		}
	}
	title := Text(source["title"]) + " fork"
	if v, exists := cmd["title"]; exists {
		title = strings.TrimSpace(Text(v))
		if title == "" {
			return nil, errors.New("thread title is required")
		}
	}
	lineage := Object{"parentThreadId": sourceID, "relationshipToParent": "fork", "rootThreadId": Obj(source["lineage"])["rootThreadId"]}
	if sideChat {
		lineage["sideChat"] = true
	}
	now := creation["createdAt"]
	t := maps.Clone(source)
	delete(t, "delegatedFrom")
	delete(t, "workflowRun")
	if links := Arr(source["pullRequests"]); len(links) != 0 {
		copies := make([]any, len(links))
		for i, v := range links {
			link := maps.Clone(Obj(v))
			delete(link, "watch")
			copies[i] = link
		}
		t["pullRequests"] = copies
	}
	for _, key := range []string{"titleRegeneration", "activeProviderThreadId", "forkedFrom", "archivedAt", "settledOverride", "settledAt", "snoozedUntil", "snoozedAt", "lastSnoozeWakeAt", "pinnedAt", "pinOrderKey", "activeOrderKey", "autoSettleDisabledAt", "guestShare", "lastVisitedAt", "opens", "deletedAt"} {
		t[key] = nil
	}
	maps.Copy(t, creation)
	t["id"], t["title"], t["titleRenamed"], t["lineage"], t["updatedAt"] = targetID, title, false, lineage, now
	if run != nil {
		t["forkedFrom"] = Object{"type": "run", "threadId": sourceID, "runId": run["id"]}
	}
	child := Object{"thread": t, "updatedAt": now}
	for _, key := range projectionKeys {
		child[key] = []any{}
	}
	if !sideChat {
		child["visibleTurnItems"] = inheritedForkTimeline(parent, t, run)
	}
	canonical := contextSourcePointForRun(parent, run)
	transfer := Object{
		"id": ID(), "type": "fork", "sourceThreadId": sourceID, "targetThreadId": targetID,
		"sourcePoint": canonical, "basePoint": nil, "sourceProviderInstanceId": source["providerInstanceId"],
		"targetProviderInstanceId": nil, "targetRunId": nil, "status": "pending", "resolution": nil,
		"createdBy": creation["createdBy"], "error": nil, "createdAt": now, "updatedAt": now, "consumedAt": nil,
	}
	if run["providerInstanceId"] != nil {
		transfer["sourceProviderInstanceId"] = run["providerInstanceId"]
	}
	if Obj(canonical["providerThreadRef"])["strength"] != "strong" {
		transfer["error"] = "Source provider thread does not expose a strong native thread ref."
	} else if run["status"] == "completed" || run["status"] == "waiting" {
		if usage := sourceProviderTurn(parent, run)["tokenUsage"]; usage != nil {
			transfer["sourceTokenUsage"] = usage
		}
	}
	child["contextTransfers"] = []any{transfer}
	if err := captureForkHandoff(parent, child, Text(run["id"]), sideChat); err != nil {
		return nil, err
	}
	for _, event := range []Object{
		{"type": "thread.created", "providerInstanceId": t["providerInstanceId"], "payload": t},
		{"type": "context-transfer.created", "providerInstanceId": transfer["sourceProviderInstanceId"], "payload": transfer},
	} {
		event["id"], event["threadId"], event["occurredAt"] = ID(), targetID, now
		if _, err := tx.Emit(targetID, "domain", event); err != nil {
			return nil, err
		}
	}
	if err := tx.Put("thread", targetID, child); err != nil {
		return nil, err
	}
	return Object{"sequence": tx.Sequence()}, nil
}

// Synthetic and inherited rows are a frozen prefix, not executable child records.
func forkTimelinePrefix(p Object) []any {
	rows := Arr(p["visibleTurnItems"])
	n := 0
	for n < len(rows) {
		visibility := Obj(rows[n])["visibility"]
		if visibility != "inherited" && visibility != "synthetic" {
			break
		}
		n++
	}
	return rows[:n:n]
}

func inheritedForkTimeline(parent, childThread, through Object) []any {
	source := Obj(parent["thread"])
	rows := []any{}
	for _, v := range forkTimelinePrefix(parent) {
		row := maps.Clone(Obj(v))
		row["visibility"], row["position"] = "inherited", len(rows)
		rows = append(rows, row)
	}
	included := map[string]Object{}
	for _, v := range Arr(parent["runs"]) {
		run := Obj(v)
		if integer(run["ordinal"]) <= integer(through["ordinal"]) && run["status"] != "rolled_back" {
			included[Text(run["id"])] = run
		}
	}
	superseded := map[[2]string]bool{}
	for _, v := range Arr(parent["attempts"]) {
		a := Obj(v)
		if a["status"] == "superseded" {
			superseded[[2]string{Text(a["runId"]), Text(a["rootNodeId"])}] = true
		}
	}
	interrupts := map[string]bool{}
	for _, v := range Arr(parent["turnItems"]) {
		if item := Obj(v); item["type"] == "run_interrupt_request" {
			interrupts[Text(item["runId"])] = true
		}
	}
	for _, v := range Arr(parent["turnItems"]) {
		item := Obj(v)
		id := Text(item["runId"])
		run := included[id]
		if run == nil && !(item["runId"] == nil && source["historyOrigin"] == "v1_import") {
			continue
		}
		if item["type"] == "user_message" && item["inputIntent"] == "queued_turn" && (run["status"] == "queued" || run["status"] == "cancelled" && run["startedAt"] == nil) {
			continue
		}
		if item["type"] == "run_interrupt_result" && !interrupts[id] && superseded[[2]string{id, Text(item["nodeId"])}] {
			continue
		}
		rows = append(rows, Object{"position": len(rows), "visibility": "inherited", "sourceThreadId": source["id"], "sourceItemId": item["id"], "item": item})
	}
	marker := Object{
		"id": "turn-item:fork:" + Text(childThread["id"]), "threadId": childThread["id"], "type": "fork",
		"runId": nil, "nodeId": nil, "providerThreadId": nil, "providerTurnId": nil, "nativeItemRef": nil, "parentItemId": nil,
		"ordinal": 0, "status": "completed", "title": "Forked from conversation", "startedAt": nil,
		"completedAt": childThread["createdAt"], "updatedAt": childThread["createdAt"],
		"source": childThread["forkedFrom"], "targetThreadId": childThread["id"],
	}
	return append(rows, Object{"position": len(rows), "visibility": "synthetic", "sourceThreadId": source["id"], "sourceItemId": marker["id"], "item": marker})
}
