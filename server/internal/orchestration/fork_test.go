package orchestration

import (
	"errors"
	"reflect"
	"testing"

	"t3lite.local/server/internal/store"
)

func forkCommand(target string, point Object) Object {
	return Object{"type": "thread.fork", "commandId": "fork-" + target, "sourceThreadId": "thread", "targetThreadId": target, "sourcePoint": point}
}

func seedForkHistory(p Object) error {
	source := Obj(p["thread"])
	source["worktreePath"], source["branch"], source["runtimeMode"], source["interactionMode"] = "/fixture/tree", "branch", "approval-required", "plan"
	source["guestShare"], source["pinnedAt"], source["titleRenamed"], source["activeProviderThreadId"] = Object{"id": "guest"}, Now(), true, "active"
	source["pullRequests"] = []any{Object{"url": "link", "watch": true}}
	source["delegatedFrom"], source["workflowRun"] = Object{}, Object{}
	p["runs"] = []any{
		Object{"id": "first", "threadId": "thread", "ordinal": 1, "status": "completed", "providerInstanceId": "original", "checkpointId": "cp", "providerThreadId": "pt", "activeAttemptId": "a"},
		Object{"id": "reverted", "threadId": "thread", "ordinal": 2, "status": "rolled_back", "completedAt": Now()},
		Object{"id": "second", "threadId": "thread", "ordinal": 3, "status": "completed"},
		Object{"id": "running", "threadId": "thread", "ordinal": 4, "status": "running"},
	}
	p["checkpoints"] = []any{Object{"id": "cp", "runId": "first"}}
	p["providerThreads"] = []any{Object{"id": "pt", "nativeThreadRef": Object{"strength": "strong", "id": "native"}}}
	p["providerTurns"] = []any{
		Object{"id": "pt2", "ordinal": 2, "runAttemptId": "a", "nativeTurnRef": Object{"id": "latest"}, "tokenUsage": Object{"inputTokens": 42}},
		Object{"id": "pt1", "ordinal": 1, "runAttemptId": "a", "nativeTurnRef": Object{"id": "old"}},
	}
	for i, v := range Arr(p["runs"]) {
		id := Text(Obj(v)["id"])
		upsert(p, "messages", Object{"id": "message-" + id, "threadId": "thread", "runId": id, "role": "user", "text": id})
		upsert(p, "turnItems", Object{"id": "item-" + id, "threadId": "thread", "ordinal": i + 1, "runId": id, "type": "user_message", "messageId": "message-" + id, "text": id, "status": "completed"})
	}
	return nil
}

func TestForkHistoricalProjectionAndReplay(t *testing.T) {
	e, ctx := coreEngineFixture(t)
	coreUpdate(t, e, seedForkHistory)
	before := coreProjection(t, e)
	cmd := forkCommand("child", Object{"type": "checkpoint", "checkpointId": "cp"})
	cmd["createdBy"], cmd["creationSource"], cmd["createdAt"] = "agent", "mcp", "2026-02-01T00:00:00Z"
	cmd["runtimeMode"], cmd["projectId"], cmd["worktreePath"] = "full-access", "other", "/other"
	result, err := e.Dispatch(ctx, cmd)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := e.Dispatch(ctx, cmd); err != nil || integer(Obj(result)["sequence"]) != integer(Obj(again)["sequence"]) {
		t.Fatalf("receipt replay: %v %v %v", result, again, err)
	}
	if !reflect.DeepEqual(before, coreProjection(t, e)) {
		t.Fatal("fork mutated source")
	}
	detail, err := e.GetThread(ctx, "child")
	if err != nil {
		t.Fatal(err)
	}
	child := Obj(detail["projection"])
	thread := Obj(child["thread"])
	for k, want := range (Object{
		"id": "child", "title": "Core fork", "titleRenamed": false, "projectId": "project", "runtimeMode": "approval-required", "interactionMode": "plan",
		"worktreePath": "/fixture/tree", "branch": "branch", "providerInstanceId": "codex", "createdBy": "agent", "creationSource": "mcp", "createdAt": cmd["createdAt"],
		"activeProviderThreadId": nil, "guestShare": nil, "pinnedAt": nil, "workflowRun": nil, "delegatedFrom": nil,
		"pullRequests": []any{Object{"url": "link"}},
		"lineage":      Object{"relationshipToParent": "fork", "rootThreadId": "thread", "parentThreadId": "thread"},
		"forkedFrom":   Object{"type": "run", "threadId": "thread", "runId": "first"},
	}) {
		if !reflect.DeepEqual(thread[k], want) {
			t.Errorf("%s: got %v want %v", k, thread[k], want)
		}
	}
	for _, key := range projectionKeys {
		if key != "contextTransfers" && key != "visibleTurnItems" && len(Arr(child[key])) != 0 {
			t.Errorf("copied local %s", key)
		}
	}
	rows := Arr(child["visibleTurnItems"])
	if len(rows) != 2 || Obj(rows[0])["sourceItemId"] != "item-first" || Obj(rows[0])["visibility"] != "inherited" || Obj(rows[1])["visibility"] != "synthetic" || Obj(Obj(rows[1])["item"])["type"] != "fork" {
		t.Fatalf("unexpected timeline: %v", rows)
	}
	transfer := Obj(Arr(child["contextTransfers"])[0])
	point := Obj(transfer["sourcePoint"])
	if transfer["status"] != "pending" || transfer["sourceProviderInstanceId"] != "original" || transfer["error"] != nil || point["checkpointId"] != "cp" || point["runId"] != "first" || Obj(point["providerTurnRef"])["id"] != "latest" || integer(Obj(transfer["sourceTokenUsage"])["inputTokens"]) != 42 {
		t.Fatalf("unexpected transfer: %v", transfer)
	}
	events, err := e.Store.Events(ctx, 0, "child", 10)
	if err != nil || len(events) != 2 || events[0].Body["type"] != "thread.created" || events[1].Body["type"] != "context-transfer.created" {
		t.Fatalf("unexpected events: %v %v", events, err)
	}
}

func TestForkLatestStableAndNestedTimeline(t *testing.T) {
	e, ctx := coreEngineFixture(t)
	coreUpdate(t, e, seedForkHistory)
	cmd := forkCommand("child", Object{"type": "latest_stable"})
	if _, err := e.Dispatch(ctx, cmd); err != nil {
		t.Fatal(err)
	}
	_, err := e.Store.Update(ctx, "", nil, func(tx *store.Tx) (any, error) {
		child, err := tx.Get("thread", "child")
		if err != nil {
			return nil, err
		}
		upsert(child, "runs", Object{"id": "own", "threadId": "child", "ordinal": 1, "status": "completed"})
		item := newItem(child, "own-item", "child", "own", "node", "assistant_message")
		if err := putItem(tx, child, item); err != nil {
			return nil, err
		}
		return nil, persist(tx, child)
	})
	if err != nil {
		t.Fatal(err)
	}
	nested := forkCommand("nested", Object{"type": "run", "runId": "own"})
	nested["sourceThreadId"] = "child"
	if _, err := e.Dispatch(ctx, nested); err != nil {
		t.Fatal(err)
	}
	detail, err := e.GetThread(ctx, "nested")
	if err != nil {
		t.Fatal(err)
	}
	p := Obj(detail["projection"])
	lineage := Obj(Obj(p["thread"])["lineage"])
	if lineage["parentThreadId"] != "child" || lineage["rootThreadId"] != "thread" {
		t.Fatalf("nested lineage: %v", lineage)
	}
	var ids []string
	for i, v := range Arr(p["visibleTurnItems"]) {
		if integer(Obj(v)["position"]) != i {
			t.Fatal("non-contiguous positions")
		}
		ids = append(ids, Text(Obj(v)["sourceItemId"]))
	}
	if !reflect.DeepEqual(ids, []string{"item-first", "item-second", "turn-item:fork:child", "own-item", "turn-item:fork:nested"}) {
		t.Fatalf("nested timeline: %v", ids)
	}
}

func TestForkSideChatStableSourceAndTargetCollision(t *testing.T) {
	e, ctx := coreEngineFixture(t)
	coreUpdate(t, e, func(p Object) error {
		if err := seedForkHistory(p); err != nil {
			return err
		}
		delete(Obj(p["thread"]), "delegatedFrom")
		return nil
	})
	cmd := forkCommand("child", Object{"type": "latest_stable"})
	cmd["sideChat"] = true
	if _, err := e.Dispatch(ctx, cmd); err != nil {
		t.Fatal(err)
	}
	cmd["commandId"] = "collision"
	if _, err := e.Dispatch(ctx, cmd); err == nil {
		t.Fatal("allowed existing target")
	}
	detail, err := e.GetThread(ctx, "child")
	if err != nil {
		t.Fatal(err)
	}
	p := Obj(detail["projection"])
	thread := Obj(p["thread"])
	if Obj(thread["forkedFrom"])["runId"] != "second" || Obj(thread["lineage"])["sideChat"] != true || len(Arr(p["visibleTurnItems"])) != 0 {
		t.Fatalf("expected latest completed run and no inherited timeline: %v", p)
	}
}

func TestForkSideChatWithoutStableRun(t *testing.T) {
	e, ctx := coreEngineFixture(t)
	coreUpdate(t, e, func(p Object) error {
		p["runs"] = []any{Object{"id": "active", "threadId": "thread", "status": "running", "ordinal": 1}}
		return nil
	})
	cmd := forkCommand("child", Object{"type": "latest_stable"})
	if _, err := e.Dispatch(ctx, cmd); err == nil {
		t.Fatal("ordinary fork needs a stable source")
	}
	cmd["sideChat"], cmd["title"] = true, "Side"
	if _, err := e.Dispatch(ctx, cmd); err != nil {
		t.Fatal(err)
	}
	detail, err := e.GetThread(ctx, "child")
	if err != nil {
		t.Fatal(err)
	}
	p := Obj(detail["projection"])
	thread := Obj(p["thread"])
	if thread["forkedFrom"] != nil || thread["title"] != "Side" || Obj(thread["lineage"])["sideChat"] != true || len(Arr(p["visibleTurnItems"])) != 0 || !reflect.DeepEqual(Obj(Arr(p["contextTransfers"])[0])["sourcePoint"], Object{"threadId": "thread"}) {
		t.Fatalf("invalid side chat: %v", p)
	}
	cmd["sourceThreadId"], cmd["targetThreadId"], cmd["commandId"] = "child", "nested", "nested"
	if _, err := e.Dispatch(ctx, cmd); err == nil {
		t.Fatal("allowed a nested side chat")
	}
}

func TestForkSideChatFollowsParentLifecycle(t *testing.T) {
	e, ctx := coreEngineFixture(t)
	coreUpdate(t, e, func(p Object) error {
		p["runs"] = []any{Object{"id": "stable", "threadId": "thread", "ordinal": 1, "status": "completed"}}
		return nil
	})
	for _, child := range []string{"ordinary", "side"} {
		cmd := forkCommand(child, Object{"type": "latest_stable"})
		cmd["sideChat"] = child == "side"
		if _, err := e.Dispatch(ctx, cmd); err != nil {
			t.Fatal(err)
		}
	}
	for _, kind := range []string{"thread.archive", "thread.unarchive", "thread.delete"} {
		if _, err := e.Dispatch(ctx, Object{"type": kind, "threadId": "thread", "commandId": kind}); err != nil {
			t.Fatal(err)
		}
		for _, child := range []string{"ordinary", "side"} {
			detail, err := e.GetThread(ctx, child)
			if err != nil {
				t.Fatal(err)
			}
			thread := Obj(Obj(detail["projection"])["thread"])
			if (thread["archivedAt"] != nil) != (kind == "thread.archive" && child == "side") || (thread["deletedAt"] != nil) != (kind == "thread.delete" && child == "side") {
				t.Fatalf("unexpected %s state for %s", kind, child)
			}
		}
	}
}

func TestForkRejectsInvalidSourceAtomically(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(Object, Object)
	}{
		{"missing run", func(p, c Object) { Obj(c["sourcePoint"])["runId"] = "missing" }},
		{"running", func(p, c Object) { Obj(c["sourcePoint"])["runId"] = "running" }},
		{"rolled back", func(p, c Object) { Obj(c["sourcePoint"])["runId"] = "reverted" }},
		{"wrong thread", func(p, c Object) { find(p, "runs", "first")["threadId"] = "other" }},
		{"orphan checkpoint", func(p, c Object) { c["sourcePoint"] = Object{"type": "checkpoint", "checkpointId": "unknown"} }},
		{"deleted", func(p, c Object) { Obj(p["thread"])["deletedAt"] = Now() }},
		{"runtime", func(p, c Object) { Obj(p["thread"])["runtimeMode"] = "unknown" }},
		{"interaction", func(p, c Object) { Obj(p["thread"])["interactionMode"] = "unknown" }},
		{"delegated", func(p, c Object) { c["sideChat"] = true }},
		{"worktree", func(p, c Object) {
			c["sideChat"] = true
			thread := Obj(p["thread"])
			delete(thread, "delegatedFrom")
			thread["worktreePath"] = nil
			run := find(p, "runs", "running")
			run["status"], run["workspacePreparation"] = "preparing", Object{"type": "worktree"}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			e, ctx := coreEngineFixture(t)
			cmd := forkCommand("child", Object{"type": "run", "runId": "first"})
			coreUpdate(t, e, func(p Object) error {
				if err := seedForkHistory(p); err != nil {
					return err
				}
				test.mutate(p, cmd)
				return nil
			})
			if _, err := e.Dispatch(ctx, cmd); err == nil {
				t.Fatal("invalid fork succeeded")
			}
			if _, err := e.GetThread(ctx, "child"); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("target visible: %v", err)
			}
			if events, err := e.Store.Events(ctx, 0, "child", 10); err != nil || len(events) != 0 {
				t.Fatalf("events after rejection: %v %v", events, err)
			}
		})
	}
}
