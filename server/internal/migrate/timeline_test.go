package migrate

import (
	"reflect"
	"testing"
)

func TestForkVisibilityPreservesHistoryAcrossLaterRollbacks(t *testing.T) {
	// Fork history follows the source run's ordinal at fork time, even if the source is later rewound.
	makeState := func(rolledAt string) (map[string]object, object) {
		source := object{
			"thread": object{"id": "source", "forkedFrom": nil, "lineage": object{}, "historyOrigin": "native"},
			"runs": []object{
				{"id": "first", "ordinal": 1, "status": "completed", "startedAt": stamp},
				{"id": "second", "ordinal": 2, "status": "rolled_back", "startedAt": stamp, "completedAt": rolledAt},
			}, "attempts": []object{}, "turnItems": []object{
				{"id": "one", "type": "assistant_message", "threadId": "source", "runId": "first"},
				{"id": "two", "type": "assistant_message", "threadId": "source", "runId": "second"},
			},
		}
		child := object{
			"thread": object{"id": "child", "createdAt": "2026-01-03T00:00:00Z", "forkedFrom": object{"type": "run", "threadId": "source", "runId": "second"}, "lineage": object{}},
			"runs":   []object{{"id": "child-run", "ordinal": 1, "status": "completed"}}, "attempts": []object{},
			"turnItems": []object{{"id": "child-item", "type": "assistant_message", "threadId": "child", "runId": "child-run"}},
		}
		return map[string]object{"source": source, "child": child}, child
	}
	ids := func(rows []object) []string {
		out := []string{}
		for _, r := range rows {
			out = append(out, text(obj(r["item"])["id"]))
		}
		return out
	}
	for _, scenario := range []struct {
		name, rolledAt string
		want           []string
	}{
		{"rollback-after-fork", "2026-01-04T00:00:00Z", []string{"one", "two", "turn-item:fork:child", "child-item"}},
		{"rollback-before-fork", "2026-01-02T00:00:00Z", []string{"one", "turn-item:fork:child", "child-item"}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			state, _ := makeState(scenario.rolledAt)
			rows, err := visibleItems("child", state, map[string]bool{})
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(ids(rows), scenario.want) {
				t.Fatalf("history changed: %v", ids(rows))
			}
			for i, r := range rows {
				if r["position"] != i {
					t.Fatal("timeline positions not renumbered")
				}
			}
		})
	}
	state, child := makeState("2026-01-04T00:00:00Z")
	obj(obj(child["thread"])["lineage"])["sideChat"] = true
	rows, err := visibleItems("child", state, map[string]bool{})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(ids(rows), []string{"child-item"}) {
		t.Fatal("side chat inherited parent history")
	}
	delete(obj(obj(child["thread"])["lineage"]), "sideChat")
	state["nested"] = object{
		"thread": object{"id": "nested", "createdAt": "2026-01-05T00:00:00Z", "forkedFrom": object{"type": "run", "threadId": "child", "runId": "child-run"}, "lineage": object{}},
		"runs":   []object{}, "attempts": []object{}, "turnItems": []object{},
	}
	rows, err = visibleItems("nested", state, map[string]bool{})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"one", "two", "turn-item:fork:child", "child-item", "turn-item:fork:nested"}
	if !reflect.DeepEqual(ids(rows), want) {
		t.Fatalf("nested fork lost ancestry: %v", ids(rows))
	}
}

func TestTimelineVisibilityKeepsPairedInterruptAndDeliveredQueuedInput(t *testing.T) {
	item := object{"type": "run_interrupt_result", "runId": "run", "nodeId": "node"}
	attempts := []object{{"runId": "run", "rootNodeId": "node", "status": "superseded"}}
	if itemVisible(item, nil, attempts, []object{item}, false) {
		t.Fatal("legacy superseded interrupt visible")
	}
	if !itemVisible(item, nil, attempts, []object{item, {"type": "run_interrupt_request", "runId": "run"}}, false) {
		t.Fatal("paired stop-and-steer result hidden")
	}
	queued := object{"type": "user_message", "runId": "run", "inputIntent": "queued_turn"}
	if itemVisible(queued, []object{{"id": "run", "status": "cancelled", "startedAt": nil}}, nil, nil, false) {
		t.Fatal("undelivered queued input visible")
	}
	if !itemVisible(queued, []object{{"id": "run", "status": "cancelled", "startedAt": stamp}}, nil, nil, false) {
		t.Fatal("delivered queued input hidden")
	}
}
