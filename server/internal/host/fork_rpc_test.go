package host

import (
	"bytes"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"

	"t3lite.local/server/internal/orchestration"
	"t3lite.local/server/internal/store"
)

func TestMobileForkRPCIdleSideChat(t *testing.T) {
	s, _ := shellResumeFixture(t)
	conn, ctx := shellSocket(t, s)
	shellWrite(t, ctx, conn, Object{"_tag": "Request", "id": "shell", "tag": "orchestration.subscribeShell",
		"payload": Object{"requestCompletionMarker": true}, "headers": []any{}})
	var items []Object
	consume := func(frame Object) Object {
		t.Helper()
		if frame["requestId"] != "shell" {
			t.Fatalf("unexpected response: %v", frame)
		}
		item := shellChunk(t, frame)
		items = append(items, item)
		shellWrite(t, ctx, conn, Object{"_tag": "Ack", "requestId": "shell"})
		return item
	}
	for _, kind := range []string{"snapshot", "synchronized"} {
		if item := consume(shellRead(t, ctx, conn)); item["kind"] != kind {
			t.Fatalf("expected %s, got %v", kind, item["kind"])
		}
	}

	fork := Object{
		"type": "thread.fork", "commandId": "fork-side-chat", "createdBy": "user", "creationSource": "mobile",
		"sourceThreadId": "shell-thread", "targetThreadId": "side-chat", "sourcePoint": Object{"type": "latest_stable"},
		"sideChat": true, "title": "Side chat",
	}
	shellWrite(t, ctx, conn, Object{"_tag": "Request", "id": "fork", "tag": "orchestration.dispatchCommand", "payload": fork, "headers": []any{}})
	var exited, updated, synced bool
	for !exited || !synced {
		frame := shellRead(t, ctx, conn)
		if frame["requestId"] == "fork" {
			if frame["_tag"] != "Exit" || orchestration.Obj(frame["exit"])["_tag"] != "Success" {
				t.Fatalf("fork response: %v", frame)
			}
			exited = true
			continue
		}
		item := consume(frame)
		if item["kind"] == "thread.updated" && orchestration.Obj(item["thread"])["id"] == "side-chat" {
			updated = true
		}
		synced = item["kind"] == "synchronized"
	}
	if !updated {
		t.Fatal("shell synchronized without thread.updated for side-chat")
	}
	detail, err := s.Engine.GetThread(ctx, "side-chat")
	if err != nil {
		t.Fatal(err)
	}
	projection := orchestration.Obj(detail["projection"])
	for _, key := range []string{"runs", "messages", "visibleTurnItems"} {
		if len(orchestration.Arr(projection[key])) != 0 {
			t.Fatalf("idle side chat has %s", key)
		}
	}
	raw, err := json.Marshal(Object{"items": items, "snapshot": shellHTTP(t, s, "")})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("node", "../../server/internal/host/testdata/side-chat-oracle.mjs")
	cmd.Dir = "../../../clients/web"
	cmd.Stdin = bytes.NewReader(raw)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("side chat shell codec/reducer: %v\n%.3000s", err, output)
	}
}

func TestMobileForkRPC(t *testing.T) {
	s, _ := shellResumeFixture(t)
	const source = "shell-thread"
	if _, err := s.Store.Update(t.Context(), "", Object{}, func(tx *store.Tx) (any, error) {
		p, err := tx.Get("thread", source)
		if err != nil {
			return nil, err
		}
		var runs, items, messages []any
		for i, id := range []string{"first", "second"} {
			runs = append(runs, Object{"id": id, "threadId": source, "ordinal": i + 1, "status": "completed"})
			text := id + strings.Repeat("汉", 12000)
			messages = append(messages, Object{"id": id, "threadId": source, "runId": id, "role": "assistant", "text": text})
			items = append(items, Object{"id": "item-" + id, "threadId": source, "ordinal": i + 1, "runId": id, "type": "assistant_message", "messageId": id, "text": text, "status": "completed"})
		}
		p["runs"], p["turnItems"], p["messages"] = runs, items, messages
		return nil, tx.Put("thread", source, p)
	}); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		target string
		point  Object
		wantID string
	}{
		{"historical", Object{"type": "run", "runId": "first"}, "first"},
		{"long-fork", Object{"type": "run", "runId": "second"}, "second"},
		{"side-chat", Object{"type": "latest_stable"}, "second"},
	} {
		t.Run(tc.target, func(t *testing.T) {
			conn, ctx := shellSocket(t, s)
			cmd := Object{
				"type": "thread.fork", "commandId": "fork-" + tc.target,
				"createdBy": "user", "creationSource": "mobile",
				"sourceThreadId": source, "targetThreadId": tc.target, "sourcePoint": tc.point,
			}
			if tc.target == "side-chat" {
				cmd["sideChat"], cmd["title"] = true, "Side chat"
			} else {
				cmd["title"] = "before fork"
			}
			shellWrite(t, ctx, conn, Object{"_tag": "Request", "id": tc.target, "tag": "orchestration.dispatchCommand", "payload": cmd, "headers": []any{}})
			frame := shellRead(t, ctx, conn)
			exit := orchestration.Obj(frame["exit"])
			seq, ok := orchestration.Obj(exit["value"])["sequence"].(float64)
			if frame["_tag"] != "Exit" || frame["requestId"] != tc.target || exit["_tag"] != "Success" || !ok || seq <= 0 {
				t.Fatalf("fork response: %v", frame)
			}
			snapshot, err := s.Engine.GetThread(ctx, tc.target)
			if err != nil {
				t.Fatal(err)
			}
			p := orchestration.Obj(snapshot["projection"])
			from := orchestration.Obj(orchestration.Obj(p["thread"])["forkedFrom"])
			if from["threadId"] != source || from["runId"] != tc.wantID {
				t.Fatalf("forkedFrom: %v", from)
			}
			rows := orchestration.Arr(p["visibleTurnItems"])
			if tc.target == "historical" && (len(rows) != 2 || orchestration.Obj(rows[0])["sourceItemId"] != "item-first" || orchestration.Obj(rows[1])["visibility"] != "synthetic") {
				t.Fatal("wrong historical timeline")
			}
			if tc.wantID == "second" {
				raw := orchestration.Text(p["forkHandoff"])
				if !strings.Contains(raw, `"omittedItems":1`) || !strings.Contains(raw, "second") || strings.Contains(raw, "first") {
					t.Fatal("expected bounded context from the latest reply")
				}
			}
		})
	}
}
