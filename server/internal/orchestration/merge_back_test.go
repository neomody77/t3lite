package orchestration

import (
	"context"
	"strings"
	"testing"

	"t3lite.local/server/internal/store"
)

func mergeBackFixture(t *testing.T, change func(source, target Object)) (*Engine, context.Context, Object) {
	t.Helper()
	e, ctx := coreEngineFixture(t)
	_, err := e.Store.Update(ctx, "", nil, func(tx *store.Tx) (any, error) {
		target, err := tx.Get("thread", "thread")
		if err != nil {
			return nil, err
		}
		source := Object{
			"thread":           Object{"id": "child", "title": "Child", "projectId": "project", "lineage": Object{"relationshipToParent": "fork", "parentThreadId": "thread"}},
			"contextTransfers": []any{Object{"type": "fork", "sourceThreadId": "thread", "targetThreadId": "child", "sourcePoint": Object{"threadId": "thread", "runId": "base"}}},
			"runs":             []any{Object{"id": "run", "threadId": "child", "ordinal": 1, "status": "completed", "providerInstanceId": "claude-local", "providerThreadId": "provider", "checkpointId": "cp"}},
			"checkpoints":      []any{Object{"id": "cp", "runId": "run"}},
			"providerThreads":  []any{Object{"id": "provider", "nativeThreadRef": "native"}},
			"messages":         []any{Object{"id": "reply", "threadId": "child", "runId": "run", "role": "assistant", "text": "Child result"}},
			"turnItems":        []any{Object{"id": "item", "threadId": "child", "runId": "run", "messageId": "reply", "type": "assistant_message", "status": "completed", "text": "Child result"}},
		}
		if change != nil {
			change(source, target)
		}
		if err := persist(tx, source); err != nil {
			return nil, err
		}
		return nil, persist(tx, target)
	})
	if err != nil {
		t.Fatal(err)
	}
	return e, ctx, Object{"type": "thread.merge_back", "commandId": "merge", "sourceThreadId": "child", "targetThreadId": "thread", "sourcePoint": Object{"type": "latest_stable"}, "createdBy": "user", "creationSource": "mobile"}
}

func TestMergeBackSupersedesOnlyPendingTransferAndReplaysReceipt(t *testing.T) {
	e, ctx, cmd := mergeBackFixture(t, nil)
	for range 2 {
		if _, err := e.Dispatch(ctx, cmd); err != nil {
			t.Fatal(err)
		}
	}
	cmd["commandId"], cmd["sourcePoint"] = "again", Object{"type": "checkpoint", "checkpointId": "cp"}
	if _, err := e.Dispatch(ctx, cmd); err != nil {
		t.Fatal(err)
	}
	p := coreProjection(t, e)
	transfers := Arr(p["contextTransfers"])
	if len(transfers) != 2 || Obj(transfers[0])["status"] != "superseded" || len(Arr(p["runs"])) != 0 || len(Arr(p["messages"])) != 0 {
		t.Fatalf("expected only a replacement transfer, got %v", p)
	}
	pending := Obj(transfers[1])
	point := Obj(pending["sourcePoint"])
	if pending["status"] != "pending" || pending["targetRunId"] != nil || pending["error"] != nil ||
		pending["sourceProviderInstanceId"] != "claude-local" || pending["targetProviderInstanceId"] != "codex" {
		t.Fatalf("unexpected merge-back: %v", pending)
	}
	if Obj(pending["basePoint"])["runId"] != "base" || point["threadId"] != "child" || point["runId"] != "run" ||
		point["checkpointId"] != "cp" || point["providerThreadRef"] != "native" {
		t.Fatalf("unexpected merge-back points: %v", pending)
	}
	events, err := e.Store.Events(ctx, 0, "thread", 10)
	if err != nil || len(events) != 4 || events[1].Body["type"] != "context-transfer.created" || events[2].Body["type"] != "context-transfer.updated" || events[3].Body["type"] != "context-transfer.created" || Obj(events[3].Body["payload"])["id"] != pending["id"] {
		t.Fatalf("unexpected parent events: %v, %v", events, err)
	}

	coreSend(t, e, ctx, "next", "Continue", false)
	runID := Text(find(coreProjection(t, e), "messages", "next")["runId"])
	req, started, err := e.prepareRun(ctx, "thread", runID)
	if err != nil || !started || !strings.Contains(req.Prompt, "Continue") || strings.Count(req.Prompt, "Child result") != 1 {
		t.Fatalf("next prompt did not receive exactly one handoff: %q, %v", req.Prompt, err)
	}
	p = coreProjection(t, e)
	consumed := find(p, "contextTransfers", Text(pending["id"]))
	if consumed["status"] != "consumed" || consumed["targetRunId"] != runID || find(p, "messages", "next")["text"] != "Continue" {
		t.Fatalf("expected handoff consumption without rewriting user text: %v", p)
	}
}

func TestMergeBackExplicitWaitingRunWithoutProviderThread(t *testing.T) {
	e, ctx, cmd := mergeBackFixture(t, func(source, target Object) {
		run := find(source, "runs", "run")
		run["status"], run["completedAt"] = "waiting", Now()
		source["providerThreads"] = nil
	})
	cmd["sourcePoint"] = Object{"type": "run", "runId": "run"}
	if _, err := e.Dispatch(ctx, cmd); err != nil {
		t.Fatal(err)
	}
	transfers := Arr(coreProjection(t, e)["contextTransfers"])
	if len(transfers) != 1 || Obj(transfers[0])["status"] != "pending" || Obj(transfers[0])["error"] == nil {
		t.Fatalf("expected a pending transfer with missing provider diagnostic: %v", transfers)
	}
}

func TestMergeBackRefusesInvalidSourceOrTarget(t *testing.T) {
	for name, change := range map[string]func(Object, Object){
		"wrong parent":      func(s, _ Object) { Obj(Obj(s["thread"])["lineage"])["parentThreadId"] = "other" },
		"not fork":          func(s, _ Object) { Obj(Obj(s["thread"])["lineage"])["relationshipToParent"] = "child" },
		"wrong project":     func(s, _ Object) { Obj(s["thread"])["projectId"] = "other" },
		"no fork transfer":  func(s, _ Object) { s["contextTransfers"] = nil },
		"deleted source":    func(s, _ Object) { Obj(s["thread"])["deletedAt"] = Now() },
		"archived target":   func(_, p Object) { Obj(p["thread"])["archivedAt"] = Now() },
		"deleted target":    func(_, p Object) { Obj(p["thread"])["deletedAt"] = Now() },
		"busy target":       func(_, p Object) { p["runs"] = []any{Object{"status": "waiting"}} },
		"queued target":     func(_, p Object) { p["runs"] = []any{Object{"status": "queued"}} },
		"unfinished source": func(s, _ Object) { find(s, "runs", "run")["status"] = "running" },
		"tool approval":     func(s, _ Object) { find(s, "runs", "run")["status"] = "waiting" },
		"foreign run":       func(s, _ Object) { find(s, "runs", "run")["threadId"] = "other" },
		"another pending source": func(_, p Object) {
			p["contextTransfers"] = []any{Object{"type": "merge_back", "sourceThreadId": "other", "targetThreadId": "thread", "status": "pending"}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			e, ctx, cmd := mergeBackFixture(t, change)
			cmd["sourcePoint"] = Object{"type": "run", "runId": "run"}
			if _, err := e.Dispatch(ctx, cmd); err == nil {
				t.Fatal("unexpectedly accepted merge-back")
			}
			if events, err := e.Store.Events(ctx, 0, "thread", 10); err != nil || len(events) != 1 {
				t.Fatalf("rejected merge-back changed target events: %v, %v", events, err)
			}
		})
	}
}
