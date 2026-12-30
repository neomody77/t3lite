package orchestration

import (
	"bytes"
	"encoding/json"
	"fmt"
	"testing"

	"t3lite.local/server/internal/store"
)

// Guard #5: ensure intermediate native subagent progress ticks do not duplicate
// the full rolling activitySteps array verbatim across both subagent.updated and
// turn-item.updated, while keeping terminal snapshots/exports complete.
func TestNativeSubagentProgressDoesNotDuplicateActivitySteps(t *testing.T) {
	e, ctx := searchFixture(t)
	run := Object{"threadId": "thread", "id": "run", "rootNodeId": "root", "providerInstanceId": "claudeAgent", "status": "running"}

	emitStep := func(eventType string, i int) []store.Event {
		t.Helper()
		var before int64
		if err := e.Store.View(ctx, func(tx *store.Tx) error {
			before = tx.Sequence()
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		_, err := e.Store.Update(ctx, ID(), Object{}, func(tx *store.Tx) (any, error) {
			p, err := tx.Get("thread", "thread")
			if err != nil {
				return nil, err
			}
			ev := RunEvent{
				Type: eventType,
				Data: Object{
					"driver":   "claudeAgent",
					"title":    "Inspect",
					"prompt":   "Read sample",
					"progress": fmt.Sprintf("step-%d", i),
					"step": Object{
						"kind":        "tool",
						"label":       "Bash",
						"status":      "completed",
						"callOrdinal": i,
						"detail": Object{
							"command": fmt.Sprintf("check-%d", i),
							"output":  string(bytes.Repeat([]byte("x"), 1500)),
						},
					},
				},
			}
			if eventType == "subagent.completed" {
				ev.Data["status"] = "completed"
				ev.Data["result"] = "done"
			}
			if err := recordNativeChild(tx, p, run, ev, "native-budget", true); err != nil {
				return nil, err
			}
			return nil, persist(tx, p)
		})
		if err != nil {
			t.Fatal(err)
		}
		events, err := e.Store.Events(ctx, before, "thread", 100)
		if err != nil {
			t.Fatal(err)
		}
		return events
	}

	emitStep("subagent.started", 1)

	for i := 2; i <= 12; i++ {
		events := emitStep("subagent.progress", i)
		var subPayload, itemPayload Object
		for _, ev := range events {
			switch Text(ev.Body["type"]) {
			case "subagent.updated":
				subPayload = Obj(ev.Body["payload"])
			case "turn-item.updated":
				itemPayload = Obj(ev.Body["payload"])
			}
		}
		if subPayload == nil || itemPayload == nil {
			t.Fatalf("tick %d: expected both subagent.updated and turn-item.updated", i)
		}
		subSteps := Arr(subPayload["activitySteps"])
		if len(subSteps) != i {
			t.Fatalf("tick %d: expected %d activitySteps on subagent.updated, got %d", i, i, len(subSteps))
		}
		if _, dup := itemPayload["activitySteps"]; dup {
			t.Fatalf("tick %d: turn-item.updated must not duplicate activitySteps during progress", i)
		}
		subBytes, err := json.Marshal(subPayload)
		if err != nil {
			t.Fatal(err)
		}
		itemBytes, err := json.Marshal(itemPayload)
		if err != nil {
			t.Fatal(err)
		}
		// Without duplication, the card update should stay well below the subagent
		// update size (no rolling activitySteps payload copied across both events).
		if maxAllowed := len(subBytes)/2 + 1024; len(itemBytes) > maxAllowed {
			t.Fatalf("tick %d: turn-item.updated payload too large (%d > %d; subagent=%d)", i, len(itemBytes), maxAllowed, len(subBytes))
		}
	}

	// Completion restores activitySteps on the card for terminal snapshots and exports.
	doneEvents := emitStep("subagent.completed", 13)
	var doneSub, doneItem Object
	for _, ev := range doneEvents {
		switch Text(ev.Body["type"]) {
		case "subagent.updated":
			doneSub = Obj(ev.Body["payload"])
		case "turn-item.updated":
			doneItem = Obj(ev.Body["payload"])
		}
	}
	if len(Arr(doneSub["activitySteps"])) == 0 || len(Arr(doneItem["activitySteps"])) != len(Arr(doneSub["activitySteps"])) {
		t.Fatalf("terminal event should carry matching activitySteps: sub=%d item=%d", len(Arr(doneSub["activitySteps"])), len(Arr(doneItem["activitySteps"])))
	}
}
