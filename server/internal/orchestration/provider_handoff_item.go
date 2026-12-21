package orchestration

import "t3lite.local/server/internal/store"

// recordProviderHandoff records preparation, not provider acceptance. The worker
// publishes the linked run in its subsequent run.updated event in the same tx.
func recordProviderHandoff(tx *store.Tx, p, run, handoff Object) error {
	if tx == nil || len(Arr(handoff["messages"])) == 0 {
		return nil
	}
	threadID, runID := Text(Obj(p["thread"])["id"]), Text(run["id"])
	id := "provider-handoff:" + runID
	if find(p, "contextHandoffs", id) != nil {
		run["contextHandoffId"] = id
		return nil
	}

	target := Text(handoff["targetInstanceId"])
	toThread := Text(run["providerThreadId"])
	if toThread == "" {
		active := find(p, "providerThreads", Text(Obj(p["thread"])["activeProviderThreadId"]))
		if active["providerInstanceId"] == target {
			toThread = Text(active["id"])
		}
	}
	if toThread == "" {
		// Same run-scoped ID as recordSession before a native ID is available.
		toThread = "provider-thread:" + runID
	}

	strategy := "manual_context"
	floor := max(1, contextBoundaryOrdinal(p))
	if after := integer(handoff["afterOrdinal"]); after > 0 {
		strategy = "delta_since_target_last_seen"
		floor = max(floor, after+1)
	}
	from, to := 0, 0
	threads, instances, selections := []any{}, []any{}, []any{}
	seenThreads, seenInstances, seenModels := map[string]bool{}, map[string]bool{}, map[[2]string]bool{}
	for _, value := range Arr(p["runs"]) {
		prior := Obj(value)
		ordinal := integer(prior["ordinal"])
		if ordinal < floor || ordinal >= integer(run["ordinal"]) || prior["startedAt"] == nil || prior["status"] == "cancelled" || !handoffVisible(prior) || !handoffTerminal(prior) {
			continue
		}
		if from == 0 || ordinal < from {
			from = ordinal
		}
		to = max(to, ordinal)
		if thread := Text(prior["providerThreadId"]); thread != "" && !seenThreads[thread] {
			threads = append(threads, thread)
			seenThreads[thread] = true
		}
		instance := Text(prior["providerInstanceId"])
		if instance == "" {
			continue
		}
		if !seenInstances[instance] {
			instances = append(instances, instance)
			seenInstances[instance] = true
		}
		selection := Obj(prior["modelSelection"])
		model := Text(selection["model"])
		key := [2]string{instance, model}
		if selection["instanceId"] == instance && model != "" && !seenModels[key] {
			// Options may contain private configuration. Only endpoints are public.
			selections = append(selections, Object{"instanceId": instance, "model": model})
			seenModels[key] = true
		}
	}
	if from == 0 {
		// Imported history can predate the first locally recorded run.
		from, to = floor, floor
	}
	if source := Text(handoff["sourceInstanceId"]); len(instances) == 0 && source != "" {
		instances = append(instances, source)
	}

	now := Now()
	context := Object{
		"id": id, "threadId": threadID, "targetRunId": runID,
		"fromProviderThreadIds": threads, "toProviderThreadId": toThread,
		"coveredRunOrdinals": Object{"from": from, "to": to},
		"strategy":           strategy, "status": "ready", "summaryMessageId": nil, "summaryText": "",
		"createdByProviderInstanceId": nil, "createdAt": now, "updatedAt": now,
	}
	upsert(p, "contextHandoffs", context)
	if err := emit(tx, threadID, "context-handoff.updated", context); err != nil {
		return err
	}
	item := newItem(p, "handoff:"+runID, threadID, runID, Text(run["rootNodeId"]), "handoff")
	item["title"], item["completedAt"] = "Provider handoff", item["startedAt"]
	item["contextHandoffId"], item["strategy"] = id, strategy
	item["providerThreadId"], item["toProviderThreadId"] = toThread, toThread
	item["fromProviderThreadIds"], item["fromProviderInstanceIds"] = threads, instances
	item["fromModelSelections"], item["toProviderInstanceId"] = selections, target
	if model := Text(Obj(run["modelSelection"])["model"]); model != "" {
		item["toModel"] = model
	}
	if err := putItem(tx, p, item); err != nil {
		return err
	}
	run["contextHandoffId"] = id
	return nil
}
