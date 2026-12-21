package orchestration

import (
	"strings"

	"t3lite.local/server/internal/store"
)

func bindProviderItem(p, r, row Object, nativeID string) {
	row["providerThreadId"] = r["providerThreadId"]
	row["providerTurnId"] = find(p, "attempts", Text(r["activeAttemptId"]))["providerTurnId"]
	thread := find(p, "providerThreads", Text(r["providerThreadId"]))
	if driver := Text(thread["driver"]); driver != "" && nativeID != "" {
		row["nativeItemRef"] = Object{"driver": driver, "nativeId": nativeID, "strength": "strong"}
	}
}

func eventInteger(v any) (int, bool) {
	switch n := v.(type) {
	case float64:
		return int(n), float64(int(n)) == n
	case int, int64:
		return integer(v), true
	}
	return 0, false
}

func updateToolItem(item Object, event RunEvent) {
	data := event.Data
	done := event.Type == "tool.completed"
	item["updatedAt"], item["status"] = Now(), "running"
	if event.Type == "tool.delta" {
		item["output"] = Text(item["output"]) + Text(data["delta"])
	}
	if data["type"] == "commandExecution" || item["type"] == "command_execution" {
		item["type"] = "command_execution"
		delete(item, "toolName")
		item["input"] = Text(item["input"])
		if command := Text(data["command"]); command != "" {
			item["input"] = command
		}
		if output := Text(data["aggregatedOutput"]); output != "" {
			item["output"] = output
		}
		if code, ok := eventInteger(data["exitCode"]); ok {
			item["exitCode"] = code
		}
	} else {
		for _, key := range []string{"toolName", "name", "type"} {
			if name := Text(data[key]); name != "" {
				item["toolName"] = name
				break
			}
		}
		if value, ok := data["input"]; ok {
			item["input"] = value
		}
		if done {
			item["output"] = data
		}
	}
	if !done {
		return
	}
	item["completedAt"], item["status"] = item["updatedAt"], "completed"
	switch strings.ToLower(Text(data["status"])) {
	case "interrupted", "cancelled", "canceled", "aborted":
		item["status"] = "interrupted"
	case "failed", "error", "declined", "denied":
		item["status"] = "failed"
	default:
		if integer(item["exitCode"]) != 0 || data["success"] == false || data["error"] != nil || Obj(data["result"])["isError"] == true {
			item["status"] = "failed"
		}
	}
}

func recordUsage(tx *store.Tx, p, r, data Object) error {
	thread := find(p, "providerThreads", Text(r["providerThreadId"]))
	if thread == nil {
		return nil
	}
	usage := Object{}
	metrics := data
	used, limit := data["usedTokens"], data["maxTokens"]
	if tokens := Obj(data["tokenUsage"]); len(tokens) > 0 {
		metrics = Obj(tokens["last"])
		used, limit = metrics["totalTokens"], tokens["modelContextWindow"]
		if total, ok := eventInteger(Obj(tokens["total"])["totalTokens"]); ok && total >= 0 {
			usage["totalProcessedTokens"] = total
		}
	} else if data["used"] != nil {
		used, limit = data["used"], data["size"]
	}
	count, ok := eventInteger(used)
	if !ok || count < 0 {
		return nil
	}
	usage["usedTokens"] = count
	if n, ok := eventInteger(limit); ok && n > 0 {
		usage["maxTokens"] = n
	}
	for _, key := range []string{"inputTokens", "cachedInputTokens", "outputTokens", "reasoningOutputTokens"} {
		if n, ok := eventInteger(metrics[key]); ok && n >= 0 {
			usage[key] = n
		}
	}
	thread["contextUsage"], thread["updatedAt"] = usage, Now()
	threadID := Text(Obj(p["thread"])["id"])
	if err := emit(tx, threadID, "provider-thread.updated", thread); err != nil {
		return err
	}
	if turn := find(p, "providerTurns", "provider-turn:"+attemptKey(r)); turn != nil {
		snapshot := Object{"updatedAt": thread["updatedAt"]}
		copyFields(snapshot, usage, "usedTokens", "maxTokens", "inputTokens", "cachedInputTokens", "outputTokens", "reasoningOutputTokens")
		turn["tokenUsage"] = snapshot
		return emit(tx, threadID, "provider-turn.updated", turn)
	}
	return nil
}
