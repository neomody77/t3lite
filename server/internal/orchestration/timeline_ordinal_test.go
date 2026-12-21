package orchestration

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"t3lite.local/server/internal/store"
)

func TestTimelineOrdinalRepairOriginalClientReplay(t *testing.T) {
	e, ctx := coreEngineFixture(t)
	p := coreProjection(t, e)
	items := []any{}
	rows := []any{}
	originalEvents := []any{}
	before := coreProjection(t, e)
	kinds := []string{"user_message", "system_notice", "user_message", "assistant_message", "dynamic_tool", "run_interrupt_request"}
	for index, kind := range kinds {
		item := newItem(p, "ordinal-fixture-"+kind+string(rune('a'+index)), "thread", "", "", kind)
		item["runId"], item["nodeId"] = nil, nil
		item["ordinal"] = index
		if index == 0 {
			item["ordinal"] = 1000001
		}
		if index == 1 {
			item["ordinal"] = 2000023
		}
		switch kind {
		case "user_message":
			item["createdBy"], item["creationSource"] = "user", "web"
			item["messageId"], item["text"], item["inputIntent"], item["attachments"] = "message-"+Text(item["id"]), "fixture user", "turn_start", []any{}
		case "assistant_message":
			item["messageId"], item["text"], item["streaming"] = "message-"+Text(item["id"]), "fixture answer", false
		case "dynamic_tool":
			item["toolName"], item["input"], item["output"] = "fixture", Object{}, Object{}
		default:
			item["message"] = "fixture control"
		}
		items = append(items, item)
		rows = append(rows, Object{"position": index, "visibility": "local", "sourceThreadId": "thread", "sourceItemId": item["id"], "item": item})
		if index == 1 {
			before["turnItems"], before["visibleTurnItems"] = append([]any{}, items...), append([]any{}, rows...)
		}
	}
	p["turnItems"], p["visibleTurnItems"] = items, rows
	_, err := e.Store.Update(ctx, "", nil, func(tx *store.Tx) (any, error) {
		if err := tx.Put("thread", "thread", p); err != nil {
			return nil, err
		}
		if err := tx.Put("node.retained.threads", "thread", p["thread"]); err != nil {
			return nil, err
		}
		for index, value := range items {
			item := Obj(value)
			if index < 2 {
				if err := tx.Put("node.retained.turn_items", Text(item["id"]), item); err != nil {
					return nil, err
				}
			} else {
				event := Object{"id": "creation:" + Text(item["id"]), "threadId": "thread", "occurredAt": Now(), "type": "turn-item.updated", "payload": item}
				seq, err := tx.Emit("thread", "domain", event)
				if err != nil {
					return nil, err
				}
				originalEvents = append(originalEvents, Object{"kind": "event", "sequence": seq, "event": event})
			}
		}
		return nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	dry, err := e.Store.RepairTimelineOrdinals(ctx, "thread", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Store.RepairTimelineOrdinals(ctx, "thread", true); err != nil {
		t.Fatal(err)
	}
	after := coreProjection(t, e)
	events, err := e.Store.Events(ctx, dry.SnapshotSequence, "thread", 100)
	if err != nil {
		t.Fatal(err)
	}
	repairEvents := []any{}
	for _, event := range events {
		repairEvents = append(repairEvents, Object{"kind": "event", "sequence": event.Sequence, "event": event.Body})
	}
	future := newItem(after, "future-assistant", "thread", "", "", "assistant_message")
	future["runId"], future["nodeId"], future["messageId"], future["text"], future["streaming"] = nil, nil, "future-message", "future fixture", false
	proof := Object{"before": before, "after": after, "originalEvents": originalEvents, "repairEvents": repairEvents, "futureEvent": Object{"kind": "event", "sequence": events[len(events)-1].Sequence + 1, "event": Object{"id": "future-event", "threadId": "thread", "occurredAt": Now(), "type": "turn-item.updated", "payload": future}}}
	raw, err := json.Marshal(proof)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "timeline-proof.json")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	_, file, _, _ := runtime.Caller(0)
	cmd := exec.Command("node", filepath.Join(filepath.Dir(file), "testdata", "timeline-ordinal-oracle.mjs"), path)
	cmd.Dir = filepath.Clean(filepath.Join(filepath.Dir(file), "../../..", "clients", "web"))
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("original client replay oracle: %v\n%s", err, output)
	}
}

func TestNewTurnItemAfterSparseMigratedOrdinals(t *testing.T) {
	p := Object{"turnItems": []any{
		Object{"id": "imported-user", "ordinal": 1000001, "type": "user_message"},
		Object{"id": "imported-control", "ordinal": float64(2000023), "type": "run_interrupt_result"},
	}}
	for _, kind := range []string{"user_message", "assistant_message", "dynamic_tool", "run_interrupt_request"} {
		item := newItem(p, kind, "thread", "run", "node", kind)
		if got := integer(item["ordinal"]); got != 2000024 {
			t.Fatalf("%s ordinal=%d, want 2000024 after imported sparse history", kind, got)
		}
	}
	empty := newItem(Object{}, "first", "thread", "run", "node", "user_message")
	if integer(empty["ordinal"]) != 0 {
		t.Fatal("new thread must start at ordinal zero")
	}
}
