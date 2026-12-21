package migrate

import (
	"errors"
	"time"
)

// Mirrors orchestrationV2Timeline visibility, including superseded steer interruptions.
func itemVisible(item object, runs, attempts, items []object, inherited bool) bool {
	runID := text(item["runId"])
	cancelled := map[string]bool{}
	if inherited {
		for _, a := range attempts {
			if a["status"] == "cancelled" {
				cancelled[text(a["runId"])] = true
			}
		}
	}
	for _, run := range runs {
		if text(run["id"]) != runID || runID == "" {
			continue
		}
		status := text(run["status"])
		if status == "rolled_back" && inherited {
			if cancelled[runID] {
				status = "cancelled"
			} else {
				continue
			}
		}
		if status == "rolled_back" {
			return false
		}
		held := status == "queued" || (status == "cancelled" && run["startedAt"] == nil)
		if held && item["type"] == "user_message" && item["inputIntent"] == "queued_turn" {
			return false
		}
	}
	if item["type"] == "run_interrupt_result" && runID != "" && text(item["nodeId"]) != "" {
		superseded := false
		for _, attempt := range attempts {
			if attempt["runId"] == runID && attempt["rootNodeId"] == item["nodeId"] && attempt["status"] == "superseded" {
				superseded = true
				break
			}
		}
		if superseded {
			for _, candidate := range items {
				if candidate["type"] == "run_interrupt_request" && candidate["runId"] == runID {
					return true
				}
			}
			return false
		}
	}
	return true
}

func projected(item object, visibility string) object {
	return object{"visibility": visibility, "sourceThreadId": item["threadId"], "sourceItemId": item["id"], "item": item}
}
func numberPositions(rows []object) []object {
	for i, row := range rows {
		row["position"] = i
	}
	return rows
}

func visibleItems(id string, all map[string]object, seen map[string]bool) ([]object, error) {
	p := all[id]
	if p == nil {
		return nil, errors.New("fork source thread is missing")
	}
	thread := obj(p["thread"])
	items := objs(p["turnItems"])
	runs := objs(p["runs"])
	attempts := objs(p["attempts"])
	local := []object{}
	for _, item := range items {
		if itemVisible(item, runs, attempts, items, false) {
			local = append(local, projected(item, "local"))
		}
	}
	fork := obj(thread["forkedFrom"])
	lineage := obj(thread["lineage"])
	if fork["type"] != "run" || lineage["sideChat"] == true || seen[text(fork["threadId"])] {
		return numberPositions(local), nil
	}
	sourceID := text(fork["threadId"])
	source := all[sourceID]
	if source == nil {
		return nil, errors.New("fork source thread is missing")
	}
	next := map[string]bool{}
	for k, v := range seen {
		next[k] = v
	}
	next[id] = true
	sourceVisible, err := visibleItems(sourceID, all, next)
	if err != nil {
		return nil, err
	}
	inherited := []object{}
	var sourceRun object
	for _, r := range objs(source["runs"]) {
		if r["id"] == fork["runId"] {
			sourceRun = r
			break
		}
	}
	if sourceRun != nil {
		sourceThread := obj(source["thread"])
		for _, row := range sourceVisible {
			item := obj(row["item"])
			if item["threadId"] != sourceThread["id"] || item["type"] == "fork" {
				copy := object{}
				for k, v := range row {
					copy[k] = v
				}
				copy["visibility"] = "inherited"
				inherited = append(inherited, copy)
			}
		}
		ordinals := map[string]float64{}
		forkAt, _ := time.Parse(time.RFC3339Nano, text(thread["createdAt"]))
		sourceRuns := objs(source["runs"])
		sourceAttempts := objs(source["attempts"])
		sourceItems := objs(source["turnItems"])
		for _, r := range sourceRuns {
			if r["status"] == "rolled_back" && r["completedAt"] != nil {
				rolledAt, _ := time.Parse(time.RFC3339Nano, text(r["completedAt"]))
				if rolledAt.Before(forkAt) {
					continue
				}
			}
			ordinals[text(r["id"])] = number(r["ordinal"])
		}
		for _, item := range sourceItems {
			if !itemVisible(item, sourceRuns, sourceAttempts, sourceItems, true) {
				continue
			}
			runID := text(item["runId"])
			ordinal, exists := ordinals[runID]
			before := (runID == "" && sourceThread["historyOrigin"] == "v1_import") || (exists && ordinal <= number(sourceRun["ordinal"]))
			if before {
				inherited = append(inherited, projected(item, "inherited"))
			}
		}
	}
	marker := object{
		"id": "turn-item:fork:" + id, "threadId": id, "runId": nil, "nodeId": nil, "providerThreadId": nil, "providerTurnId": nil,
		"nativeItemRef": nil, "parentItemId": nil, "ordinal": 0, "status": "completed", "title": "Forked from conversation",
		"startedAt": nil, "completedAt": thread["createdAt"], "updatedAt": thread["createdAt"], "type": "fork",
		"source": object{"type": "run", "threadId": sourceID, "runId": fork["runId"]}, "targetThreadId": id,
	}
	inherited = append(inherited, object{"visibility": "synthetic", "sourceThreadId": sourceID, "sourceItemId": marker["id"], "item": marker})
	return numberPositions(append(inherited, local...)), nil
}
