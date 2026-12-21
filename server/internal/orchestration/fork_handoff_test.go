package orchestration

import (
	"context"
	"strings"
	"testing"

	"t3lite.local/server/internal/store"
)

func handoffSource() Object {
	p := Object{"thread": Object{"id": "parent"}, "nativeResumeId": "parent-session"}
	for i, id := range []string{"old", "boundary", "later"} {
		upsert(p, "runs", Object{"id": id, "ordinal": i + 1, "status": "completed"})
		for _, role := range []string{"user", "assistant"} {
			mid := id + "-" + role
			upsert(p, "messages", Object{"threadId": "parent", "id": mid, "role": role, "runId": id, "text": mid, "context": "private-context"})
			upsert(p, "turnItems", Object{"threadId": "parent", "id": mid, "messageId": mid, "type": role + "_message", "runId": id, "text": mid, "status": "completed", "attachments": []any{"private-attachment"}})
		}
	}
	return p
}

func TestForkHandoffFirstWorkerRun(t *testing.T) {
	for _, side := range []bool{false, true} {
		t.Run(map[bool]string{true: "side_chat", false: "ordinary"}[side], func(t *testing.T) {
			requests := make(chan RunRequest, 2)
			e, ctx := fixtureEngine(t, func(_ context.Context, req RunRequest, _ func(RunEvent) error) error {
				requests <- req
				return nil
			})
			parent := handoffSource()
			items := Arr(parent["turnItems"])
			items[1], items[2] = items[2], items[1]
			_, err := e.Store.Update(ctx, "", nil, func(tx *store.Tx) (any, error) {
				p, err := tx.Get("thread", "thread")
				if err != nil {
					return nil, err
				}
				Obj(Obj(p["thread"])["lineage"])["sideChat"] = side
				p["contextTransfers"] = []any{Object{"id": "transfer", "type": "fork", "targetThreadId": "thread", "status": "pending"}}
				if err := captureForkHandoff(parent, p, "boundary", side); err != nil {
					return nil, err
				}
				p["nativeResumeId"] = parent["nativeResumeId"]
				return nil, tx.Put("thread", "thread", p)
			})
			if err != nil {
				t.Fatal(err)
			}
			find(parent, "turnItems", "old-user")["text"] = "edited"
			wake, unsub := e.Store.Subscribe()
			defer unsub()
			for i, id := range []string{"first", "second"} {
				if _, err := e.Dispatch(ctx, sendCommand("send-"+id, id)); err != nil {
					t.Fatal(err)
				}
				p := waitProjection(t, ctx, e, wake, func(p Object) bool {
					runs := Arr(p["runs"])
					return len(runs) > i && Obj(runs[i])["completedAt"] != nil
				})
				transfer := find(p, "contextTransfers", "transfer")
				if transfer["status"] != "consumed" || transfer["targetRunId"] != Obj(Arr(p["runs"])[0])["id"] || find(p, "messages", id)["text"] != "你好" {
					t.Fatalf("incorrect transfer or persisted prompt: %v", transfer)
				}
			}
			first, next := <-requests, <-requests
			if first.ResumeID != "" || first.Fork != nil || !first.FreshContext || !strings.Contains(first.Prompt, "old-user") || !strings.Contains(first.Prompt, "boundary-assistant") || next.Prompt != "你好" {
				t.Fatalf("wrong first or second prompt: %q, %q", first.Prompt, next.Prompt)
			}
			if answer, question := strings.Index(first.Prompt, "old-assistant"), strings.Index(first.Prompt, "boundary-user"); answer < 0 || answer >= question {
				t.Fatal("queued question appeared before prior answer")
			}
			for _, secret := range []string{"later", "private", "edited", "parent-session"} {
				if strings.Contains(first.Prompt, secret) {
					t.Fatalf("unexpected %q in handoff", secret)
				}
			}
		})
	}
}

func TestMobileForkLongThreadKeepsTimelineAndBoundsContext(t *testing.T) {
	e, ctx := coreEngineFixture(t)
	coreUpdate(t, e, func(p Object) error {
		source := handoffSource()
		for _, key := range []string{"runs", "messages", "turnItems"} {
			p[key] = source[key]
			for _, v := range Arr(p[key]) {
				row := Obj(v)
				row["threadId"] = "thread"
				if key != "runs" {
					row["text"] = Text(row["id"]) + strings.Repeat("汉", 5500)
				}
			}
		}
		return nil
	})
	cmd := forkCommand("mobile-branch", Object{"type": "run", "runId": "boundary"})
	cmd["createdBy"], cmd["creationSource"], cmd["title"] = "user", "mobile", "Test fork"
	if _, err := e.Dispatch(ctx, cmd); err != nil {
		t.Fatal(err)
	}
	detail, err := e.GetThread(ctx, "mobile-branch")
	if err != nil {
		t.Fatal(err)
	}
	p := Obj(detail["projection"])
	if len(Arr(p["visibleTurnItems"])) != 5 {
		t.Fatal("timeline lost inherited messages or included later rows")
	}
	raw := Text(p["forkHandoff"])
	w, err := readHandoff(raw)
	if err != nil || len(raw) > maxForkHandoffBytes || w.Omitted != 1 || len(w.Messages) != 3 {
		t.Fatalf("window: %d bytes, %d messages, omitted %d, err=%v", len(raw), len(w.Messages), w.Omitted, err)
	}
	for i, id := range []string{"old-user", "boundary-user", "boundary-assistant"} {
		if w.Messages[i].Text != id+strings.Repeat("汉", 5500) {
			t.Fatalf("wrong or partial message %d", i)
		}
	}
}

func TestLegacyHandoffWindow(t *testing.T) {
	w, err := readHandoff(`[{"role":"user","text":"prior release"}]`)
	if err != nil || len(w.Messages) != 1 || w.Messages[0].Text != "prior release" || w.Omitted != 0 {
		t.Fatal("cannot read existing fork", err)
	}
}

func TestForkHandoffNestedVisibilityAndLimits(t *testing.T) {
	ancestor := handoffSource()
	parent := handoffSource()
	if err := captureForkHandoff(ancestor, parent, "old", false); err != nil {
		t.Fatal(err)
	}
	find(parent, "runs", "old")["status"] = "rolled_back"
	find(parent, "messages", "boundary-user")["private"] = true
	find(parent, "turnItems", "boundary-assistant")["hidden"] = true
	child := Object{}
	if err := captureForkHandoff(parent, child, "later", false); err != nil {
		t.Fatal(err)
	}
	history := Text(child["forkHandoff"])
	if strings.Count(history, "old-user") != 1 || strings.Contains(history, "boundary") || !strings.Contains(history, "later-assistant") {
		t.Fatalf("unexpected nested history: %s", history)
	}
	Obj(parent["thread"])["lineage"] = Object{"sideChat": true}
	if err := captureForkHandoff(parent, child, "later", false); err != nil || strings.Contains(Text(child["forkHandoff"]), "old-user") {
		t.Fatalf("side chat leaked its own inherited history: %v", err)
	}
	for _, status := range []string{"running", "queued", "waiting", "rolled_back"} {
		find(parent, "runs", "later")["status"] = status
		if err := captureForkHandoff(parent, Object{}, "later", false); err == nil {
			t.Fatalf("accepted %s boundary", status)
		}
	}
	find(parent, "runs", "later")["status"] = "completed"
	find(parent, "turnItems", "later-user")["text"] = strings.Repeat("<", maxForkHandoffBytes/2)
	if err := captureForkHandoff(parent, child, "later", false); err != nil {
		t.Fatal(err)
	}
	bounded := Text(child["forkHandoff"])
	if len(bounded) > maxForkHandoffBytes || !strings.Contains(bounded, `"omittedItems":1`) || !strings.Contains(bounded, "later-assistant") || strings.Contains(bounded, `<`) {
		t.Fatal("oversized item was not omitted intact with coverage metadata")
	}
}
