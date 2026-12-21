package orchestration

import (
	"errors"
	"fmt"
	"strings"

	"t3lite.local/server/internal/store"
)

func hasActionableProposedPlan(p Object) bool {
	for _, v := range Arr(p["plans"]) {
		if plan := Obj(v); plan["kind"] == "proposed_plan" && plan["status"] == "active" {
			return true
		}
	}
	return false
}

func consumeSourcePlan(tx *store.Tx, p, cmd, run Object) error {
	raw, ok := cmd["sourcePlanRef"]
	if !ok {
		return nil
	}
	ref := Obj(raw)
	threadID, planID := Text(ref["threadId"]), Text(ref["planId"])
	if threadID == "" || planID == "" {
		return errors.New("sourcePlanRef requires threadId and planId")
	}
	source := p
	other := threadID != Obj(p["thread"])["id"]
	if other {
		var err error
		source, err = tx.Get("thread", threadID)
		if err != nil {
			return err
		}
	}
	plan := find(source, "plans", planID)
	if plan["kind"] != "proposed_plan" {
		return fmt.Errorf("Proposed plan %s does not exist on thread %s.", planID, threadID)
	}
	if Obj(source["thread"])["projectId"] != Obj(p["thread"])["projectId"] {
		return fmt.Errorf("Proposed plan %s belongs to a different project.", planID)
	}
	if plan["status"] != "active" {
		return fmt.Errorf("Proposed plan %s is not active.", planID)
	}
	run["sourcePlanRef"] = Object{"threadId": threadID, "planId": planID}
	plan["status"] = "completed"
	if err := emit(tx, threadID, "plan.updated", plan); err != nil {
		return err
	}
	if other {
		return persist(tx, source)
	}
	return nil
}

func recordPlan(tx *store.Tx, p, r Object, event RunEvent) error {
	data := event.Data
	threadID, runID := Text(Obj(p["thread"])["id"]), Text(r["id"])
	nativeID := Text(data["itemId"])
	kind, nodeKind := "proposed_plan", "plan"
	done := event.Type == "plan.completed"
	if event.Type == "plan.updated" {
		kind, nodeKind, done = "todo_list", "todo_list", true
		nativeID = "turn-plan:" + Text(data["turnId"])
	} else if nativeID == "" {
		return errors.New("provider plan event has no item id")
	}
	id := kind + ":" + attemptKey(r) + ":" + nativeID
	node := find(p, "nodes", "node:"+id)
	item := find(p, "turnItems", "item:"+id)
	if item == nil {
		node = newNode("node:"+id, threadID, runID, Text(r["rootNodeId"]), nodeKind)
		node["parentNodeId"], node["countsForRun"] = r["rootNodeId"], false
		bindProviderItem(p, r, node, nativeID)
		upsert(p, "nodes", node)
		item = newItem(p, "item:"+id, threadID, runID, Text(node["id"]), kind)
		item["planId"] = "plan:" + id
		bindProviderItem(p, r, item, nativeID)
	} else if kind == "proposed_plan" && item["streaming"] == false {
		return nil
	}
	plan := Object{"id": item["planId"], "threadId": threadID, "runId": runID, "nodeId": node["id"], "kind": kind, "status": "active"}
	if kind == "todo_list" {
		steps := []any{}
		for i, v := range Arr(data["plan"]) {
			step := Obj(v)
			status := "pending"
			switch step["status"] {
			case "inProgress", "in_progress", "running":
				status = "running"
			case "completed":
				status = "completed"
			}
			text := strings.TrimSpace(Text(step["step"]))
			if text == "" {
				text = fmt.Sprintf("Step %d", i+1)
			}
			steps = append(steps, Object{"id": fmt.Sprintf("step-%d", i+1), "text": text, "status": status})
		}
		plan["steps"], item["steps"] = steps, steps
		delete(item, "explanation")
		if explanation := strings.TrimSpace(Text(data["explanation"])); explanation != "" {
			plan["explanation"], item["explanation"] = explanation, explanation
		}
	} else {
		text := Text(item["markdown"]) + Text(data["delta"])
		if snapshot := Text(data["text"]); snapshot != "" {
			text = snapshot
		}
		plan["markdown"], item["markdown"], item["streaming"] = text, text, !done
		if !done {
			plan["status"] = "draft"
		}
	}
	item["updatedAt"], item["status"] = Now(), "running"
	if done {
		node["status"], node["completedAt"] = "completed", item["updatedAt"]
		item["status"], item["completedAt"] = "completed", item["updatedAt"]
	}
	upsert(p, "plans", plan)
	if err := emit(tx, threadID, "node.updated", node); err != nil {
		return err
	}
	if err := emit(tx, threadID, "plan.updated", plan); err != nil {
		return err
	}
	return putItem(tx, p, item)
}
