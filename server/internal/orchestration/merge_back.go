package orchestration

import (
	"errors"
	"fmt"

	"t3lite.local/server/internal/store"
)

func (e *Engine) mergeBack(tx *store.Tx, cmd Object) (any, error) {
	sourceID, targetID := Text(cmd["sourceThreadId"]), Text(cmd["targetThreadId"])
	creation, err := transferCreationFields(cmd)
	if err != nil {
		return nil, err
	}
	source, err := tx.Get("thread", sourceID)
	if err != nil {
		return nil, err
	}
	target, err := tx.Get("thread", targetID)
	if err != nil {
		return nil, err
	}
	child, parent := Obj(source["thread"]), Obj(target["thread"])
	lineage := Obj(child["lineage"])
	if lineage["relationshipToParent"] != "fork" || lineage["parentThreadId"] != targetID || child["id"] != sourceID || parent["id"] != targetID {
		return nil, fmt.Errorf("thread %s is not a fork of %s", sourceID, targetID)
	}
	projectID := Text(parent["projectId"])
	if projectID == "" || child["projectId"] != projectID {
		return nil, errors.New("merge-back threads must belong to the same project")
	}
	project, err := tx.Get("project", projectID)
	if err != nil {
		return nil, err
	}
	if project["deletedAt"] != nil || child["deletedAt"] != nil || parent["deletedAt"] != nil || parent["archivedAt"] != nil {
		return nil, errors.New("cannot merge back from a deleted thread or into an archived or deleted thread or project")
	}
	for _, v := range Arr(target["runs"]) {
		if isLive(Text(Obj(v)["status"])) {
			return nil, errors.New("finish or stop the target thread's active work and clear its queue before merging back")
		}
	}
	var pending []Object
	for _, v := range Arr(target["contextTransfers"]) {
		transfer := Obj(v)
		if transfer["type"] != "merge_back" || transfer["status"] != "pending" || transfer["targetThreadId"] != targetID {
			continue
		}
		if transfer["sourceThreadId"] != sourceID {
			return nil, errors.New("target already has pending context from another side chat or fork; send a message there first")
		}
		pending = append(pending, transfer)
	}
	run := runForSourcePoint(source, Obj(cmd["sourcePoint"]))
	if run == nil || run["threadId"] != sourceID {
		return nil, errors.New("no stable source run was found for merge-back")
	}
	// Go also uses waiting for a live tool call, not just a provider-finished turn.
	if run["status"] != "completed" && !(run["status"] == "waiting" && run["completedAt"] != nil) {
		return nil, errors.New("merge-back requires a provider-finished source run")
	}
	var fork Object
	for _, v := range Arr(source["contextTransfers"]) {
		transfer := Obj(v)
		if transfer["type"] == "fork" && transfer["sourceThreadId"] == targetID && transfer["targetThreadId"] == sourceID {
			fork = transfer
		}
	}
	if fork == nil || Obj(fork["sourcePoint"])["threadId"] != targetID {
		return nil, errors.New("no matching fork transfer exists between the threads")
	}

	now, transferID := creation["createdAt"], ID()
	transfer := Object{
		"id": transferID, "type": "merge_back", "sourceThreadId": sourceID, "targetThreadId": targetID,
		"sourcePoint": contextSourcePointForRun(source, run), "basePoint": fork["sourcePoint"],
		"sourceProviderInstanceId": run["providerInstanceId"], "targetProviderInstanceId": Obj(parent["modelSelection"])["instanceId"],
		"targetRunId": nil, "status": "pending", "resolution": nil, "createdBy": creation["createdBy"],
		"error": nil, "createdAt": now, "updatedAt": now, "consumedAt": nil,
	}
	if id := Text(run["providerThreadId"]); id == "" || find(source, "providerThreads", id) == nil {
		transfer["error"] = "Source merge-back run has no provider thread."
	}
	emitTransfer := func(kind string, payload Object) error {
		_, err := tx.Emit(targetID, "domain", Object{
			"id": ID(), "threadId": targetID, "providerInstanceId": run["providerInstanceId"],
			"occurredAt": now, "type": kind, "payload": payload,
		})
		return err
	}
	for _, old := range pending {
		old["status"], old["updatedAt"] = "superseded", now
		old["error"] = fmt.Sprintf("Superseded by merge-back transfer %s.", transferID)
		if err := emitTransfer("context-transfer.updated", old); err != nil {
			return nil, err
		}
	}
	if err := captureMergeHandoff(source, target, transfer); err != nil {
		return nil, err
	}
	upsert(target, "contextTransfers", transfer)
	if err := emitTransfer("context-transfer.created", transfer); err != nil {
		return nil, err
	}
	if err := persist(tx, target); err != nil {
		return nil, err
	}
	return Object{"sequence": tx.Sequence()}, nil
}
