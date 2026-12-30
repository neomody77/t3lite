package host

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"t3lite.local/server/internal/orchestration"
	"t3lite.local/server/internal/store"
)

func TestLatestFirstSubscriptionProtocol(t *testing.T) {
	s, ctx, token := boundedFixtureServer(t)
	const id = "latest-first-fixture"
	const turns = 15
	seedBoundedHostThread(t, s, ctx, id, turns)
	for _, limit := range []int{4, 1, 4, 1} {
		t.Run(fmt.Sprintf("turns-%d", limit), func(t *testing.T) {
			conn, wsCtx := shellSocket(t, s)
			shellWrite(t, wsCtx, conn, Object{"_tag": "Request", "id": "latest", "tag": "orchestration.subscribeThread", "headers": []any{}, "payload": Object{
				"threadId":                id,
				"requestCompletionMarker": true,
				"acceptBoundedSnapshot":   true,
				"acceptDeferredWork":      true,
				"acceptCompactTurnItems":  true,
				"acceptDedupedBodies":     true,
				"acceptCompactIds":        true,
				"initialMaxUserTurns":     limit,
				"initialMaxBytes":         limit * 65536,
			}})
			frame := shellRead(t, wsCtx, conn)
			values := orchestration.Arr(frame["values"])
			if frame["_tag"] != "Chunk" || len(values) != 2 || orchestration.Obj(values[0])["kind"] != "snapshot" || orchestration.Obj(values[1])["kind"] != "synchronized" {
				t.Fatalf("unexpected first frame %v, %d items", frame["_tag"], len(values))
			}
			snapshot := orchestration.Obj(values[0])
			raw, err := json.Marshal(snapshot)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("snapshot JSON %d bytes, more=%v", len(raw), snapshot["hasMoreHistory"])
			body := string(raw)
			for turn := 1; turn <= turns; turn++ {
				for _, prefix := range []string{"Host user prompt", "Host assistant reply"} {
					text := fmt.Sprintf("%s %02d", prefix, turn)
					if strings.Contains(body, text) != (turn > turns-limit) {
						t.Errorf("unexpected snapshot membership for %q", text)
					}
				}
			}
			shellWrite(t, wsCtx, conn, Object{"_tag": "Ack", "requestId": "latest"})
			cursor := orchestration.Text(snapshot["historyCursor"])
			if cursor == "" || snapshot["hasMoreHistory"] != true {
				t.Fatal("missing history continuation")
			}
			seen := map[string]int{}
			for pages := 0; ; pages++ {
				if pages >= turns {
					t.Fatal("history did not terminate")
				}
				status, page := doOrchestrationGET(t, s, token, "/api/orchestration/threads/"+id+"/history?view=conversation&cursor="+url.QueryEscape(cursor))
				if status != 200 {
					t.Fatalf("history HTTP %d", status)
				}
				for _, v := range orchestration.Arr(page["items"]) {
					seen[orchestration.Text(orchestration.Obj(v)["sourceItemId"])]++
				}
				if page["hasMoreHistory"] == false {
					break
				}
				cursor = orchestration.Text(page["nextCursor"])
				if cursor == "" {
					t.Fatal("missing next cursor")
				}
			}
			for turn := 1; turn <= turns; turn++ {
				want := 1
				if turn > turns-limit {
					want = 0
				}
				for _, role := range []string{"user", "asst"} {
					item := fmt.Sprintf("item-msg-%s-%02d", role, turn)
					if got := seen[item]; got != want {
						t.Fatalf("history item %s occurred %d times, want %d", item, got, want)
					}
				}
			}
		})
	}
	t.Run("reconnect", func(t *testing.T) {
		status, opened := doOrchestrationGET(t, s, token, "/api/orchestration/threads/"+id+"/bounded?maxUserTurns=1&maxBytes=65536&deferWork=1")
		if status != 200 {
			t.Fatalf("initial HTTP status %d", status)
		}
		initialSequence := opened["snapshotSequence"].(float64)
		updateTitle := func(title string, command string) float64 {
			t.Helper()
			result, err := s.Engine.Dispatch(ctx, Object{"type": "thread.metadata.update", "threadId": id, "commandId": command, "title": title})
			if err != nil {
				t.Fatal(err)
			}
			return float64(orchestration.Obj(result)["sequence"].(int64))
		}
		// Exceed the new byte budget, not the legacy event-count or 1 MiB limits.
		for i := 0; i < 9; i++ {
			updateTitle(fmt.Sprintf("%d-%s", i, strings.Repeat("x", 8192)), fmt.Sprintf("offline-%d", i))
		}
		latest := updateTitle("Back online", "offline-final")
		for _, after := range []float64{initialSequence, latest} {
			conn, wsCtx := shellSocket(t, s)
			shellWrite(t, wsCtx, conn, Object{"_tag": "Request", "id": "reconnect", "tag": "orchestration.subscribeThread", "headers": []any{}, "payload": Object{
				"threadId": id, "afterSequence": after, "acceptBoundedSnapshot": true, "requestCompletionMarker": true,
				"initialMaxUserTurns": 1, "initialMaxBytes": 65536, "acceptDeferredWork": true,
			}})
			values := orchestration.Arr(shellRead(t, wsCtx, conn)["values"])
			if after != latest {
				if len(values) != 2 {
					t.Fatalf("stale resume got %d items, want snapshot + synchronized", len(values))
				}
				snapshot := orchestration.Obj(values[0])
				if snapshot["kind"] != "snapshot" || snapshot["snapshotSequence"] != latest || orchestration.Obj(orchestration.Obj(snapshot["projection"])["thread"])["title"] != "Back online" {
					t.Fatal("stale cursor did not refresh through most recent change")
				}
				values = values[1:]
			}
			if len(values) != 1 || orchestration.Obj(values[0])["kind"] != "synchronized" {
				t.Fatal("missing synchronization marker or duplicate replay")
			}
			if after == latest {
				seq := updateTitle("Live after reconnect", "live-after-reconnect")
				shellWrite(t, wsCtx, conn, Object{"_tag": "Ack", "requestId": "reconnect"})
				live := orchestration.Arr(shellRead(t, wsCtx, conn)["values"])
				if len(live) != 1 {
					t.Fatalf("got %d live items, want one", len(live))
				}
				item := orchestration.Obj(live[0])
				payload := orchestration.Obj(orchestration.Obj(item["event"])["payload"])
				if item["sequence"] != seq || payload["title"] != "Live after reconnect" {
					t.Fatal("missed the first live edit while ACK was outstanding")
				}
			}
		}
	})
}

func TestThreadStreamAckCatchupSwitchAndPrune(t *testing.T) {
	s, _ := shellResumeFixture(t)
	conn, ctx := shellSocket(t, s)
	conn.SetReadLimit(maxThreadLiveBatchBytes + 4096)
	if _, err := s.Engine.Dispatch(ctx, Object{"type": "thread.create", "commandId": "switch", "threadId": "switch", "projectId": "shell-project", "title": "second", "modelSelection": Object{"instanceId": "fixture", "model": "offline"}}); err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{"shell-thread", "switch", "shell-thread"} {
		req := fmt.Sprint(i)
		ack := func() { shellWrite(t, ctx, conn, Object{"_tag": "Ack", "requestId": req}) }
		read := func() []any {
			frame := shellRead(t, ctx, conn)
			if frame["_tag"] != "Chunk" || frame["requestId"] != req {
				t.Fatalf("unexpected frame %v", frame)
			}
			return orchestration.Arr(frame["values"])
		}
		shellWrite(t, ctx, conn, Object{"_tag": "Request", "id": req, "tag": "orchestration.subscribeThread", "headers": []any{}, "payload": Object{"threadId": id, "requestCompletionMarker": true, "acceptBoundedSnapshot": true, "initialMaxUserTurns": 1}})
		first := read()
		if len(first) != 2 || orchestration.Obj(first[0])["kind"] != "snapshot" || orchestration.Obj(first[1])["kind"] != "synchronized" {
			t.Fatal("missing cold sync")
		}
		if i == 2 {
			last := seedShellEvents(t, s, 600)
			if n, err := s.Store.PruneEvents(ctx, 256, int(last)); err != nil || n == 0 {
				t.Fatalf("prune %d: %v", n, err)
			}
			ack()
			frame := read()
			if len(frame) != 1 || orchestration.Obj(frame[0])["kind"] != "snapshot" || orchestration.Obj(frame[0])["snapshotSequence"] != float64(last) {
				t.Fatal("pruned gap did not refresh snapshot")
			}
		} else if i == 0 {
			last := seedShellEvents(t, s, 530)
			for _, seq := range []int64{last - 18, last} {
				ack()
				frame := read()
				if len(frame) == 0 || orchestration.Obj(frame[len(frame)-1])["sequence"] != float64(seq) {
					t.Fatalf("missing batch through %d", seq)
				}
			}
		}
		for j := 0; j < 3; j++ {
			msg := fmt.Sprintf("after-sync-%d-%d", i, j)
			if _, err := s.Engine.Dispatch(ctx, Object{"type": "message.dispatch", "commandId": msg, "threadId": id, "messageId": msg, "text": msg, "attachments": []any{}, "dispatchMode": Object{"type": "defer_start"}}); err != nil {
				t.Fatal(err)
			}
			ack()
			seen := false
			for _, v := range read() {
				event := orchestration.Obj(orchestration.Obj(v)["event"])
				if event["threadId"] != id {
					t.Fatal("wrong live thread")
				}
				if event["type"] == "turn-item.updated" && orchestration.Obj(event["payload"])["text"] == msg {
					seen = true
				}
			}
			if !seen {
				t.Fatalf("missing %s", msg)
			}
		}
		for round := 1; round <= 4; round++ {
			var latest string
			_, err := s.Store.Update(ctx, "", nil, func(tx *store.Tx) (any, error) {
				for step := 1; step <= 16; step++ {
					latest = strings.Repeat("x", (round-1)*16+step)
					item := Object{"threadId": id, "id": "answer-" + req, "runId": "run-" + req, "type": "assistant_message", "status": "running", "streaming": true, "text": latest}
					if _, err := tx.Emit(id, "domain", Object{"threadId": id, "type": "turn-item.updated", "runId": item["runId"], "payload": item}); err != nil {
						return nil, err
					}
				}
				return nil, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			ack()
			frame := read()
			if len(frame) != 1 || orchestration.Obj(orchestration.Obj(orchestration.Obj(frame[0])["event"])["payload"])["text"] != latest {
				t.Fatalf("missing streaming answer in round %d", round)
			}
		}
		shellWrite(t, ctx, conn, Object{"_tag": "Interrupt", "requestId": req})
		if frame := shellRead(t, ctx, conn); frame["_tag"] != "Exit" {
			t.Fatal(frame)
		}
	}
}

func TestThreadStreamRetainedDeletionAfterPrune(t *testing.T) {
	s, base := shellResumeFixture(t)
	conn, ctx := shellSocket(t, s)
	shellWrite(t, ctx, conn, Object{"_tag": "Request", "id": "del", "tag": "orchestration.subscribeThread", "headers": []any{}, "payload": Object{"threadId": "shell-thread", "requestCompletionMarker": true, "acceptBoundedSnapshot": true}})
	if first := shellRead(t, ctx, conn); len(orchestration.Arr(first["values"])) != 2 {
		t.Fatal(first)
	}
	last := seedShellEvents(t, s, 600)
	if _, err := s.Engine.Dispatch(ctx, Object{"type": "thread.delete", "commandId": "delete", "threadId": "shell-thread"}); err != nil {
		t.Fatal(err)
	}
	if n, err := s.Store.PruneEvents(ctx, 256, int(last)); err != nil || n <= base {
		t.Fatalf("prune %d %v", n, err)
	}
	shellWrite(t, ctx, conn, Object{"_tag": "Ack", "requestId": "del"})
	values := orchestration.Arr(shellRead(t, ctx, conn)["values"])
	if len(values) != 1 || orchestration.Obj(orchestration.Obj(values[0])["event"])["type"] != "thread.deleted" {
		t.Fatal("live deletion lost")
	}
	items, _, err := s.loadThreadInitialBatch(ctx, "shell-thread", true, base, true, orchestration.BoundedThreadOptions{})
	if err != nil || len(items) != 1 || orchestration.Obj(items[0]["event"])["type"] != "thread.deleted" {
		t.Fatalf("resume deletion lost %v", err)
	}
}
