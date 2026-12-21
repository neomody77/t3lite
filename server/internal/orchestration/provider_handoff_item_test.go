package orchestration

import (
	"encoding/json"
	"strings"
	"testing"

	"t3lite.local/server/internal/store"
)

func TestRecordProviderHandoff(t *testing.T) {
	for _, strategy := range []string{"manual_context", "delta_since_target_last_seen"} {
		t.Run(strategy, func(t *testing.T) {
			db, err := store.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			handoff := Object{"sourceInstanceId": "source", "targetInstanceId": "target", "messages": []any{Object{"role": "user", "text": "PRIVATE history"}}, "omittedItems": 3, "afterOrdinal": 0}
			source := Object{"id": "old", "ordinal": 2, "status": "completed", "startedAt": Now(), "providerThreadId": "from", "providerInstanceId": "source", "modelSelection": Object{"instanceId": "source", "model": "before", "options": []any{Object{"id": "token", "value": "PRIVATE option"}}}}
			run := Object{"id": "new", "rootNodeId": "node", "ordinal": 3, "providerInstanceId": "target", "modelSelection": Object{"instanceId": "target", "model": "after"}}
			thread := Object{"id": "thread"}
			p := Object{"thread": thread, "runs": []any{source, run}}
			wantThread := "provider-thread:new"
			if strategy == "delta_since_target_last_seen" {
				handoff["afterOrdinal"] = float64(1)
				wantThread = "resumed"
				thread["activeProviderThreadId"] = wantThread
				p["providerThreads"] = []any{Object{"id": wantThread, "providerInstanceId": "target"}}
				p["runs"] = append(Arr(p["runs"]), Object{"id": "previous", "ordinal": 1, "status": "completed", "startedAt": Now(), "providerThreadId": "PRIVATE previous", "providerInstanceId": "target"})
			}
			if err := recordProviderHandoff(nil, p, run, handoff); err != nil {
				t.Fatal(err)
			}
			_, err = db.Update(t.Context(), "", nil, func(tx *store.Tx) (any, error) {
				if err := recordProviderHandoff(tx, p, run, handoff); err != nil {
					return nil, err
				}
				return nil, recordProviderHandoff(tx, p, run, handoff)
			})
			if err != nil {
				t.Fatal(err)
			}
			events, err := db.Events(t.Context(), 0, "thread", 10)
			if err != nil || len(events) != 2 || events[0].Body["type"] != "context-handoff.updated" || events[1].Body["type"] != "turn-item.updated" {
				t.Fatalf("expected two ordered events, got %d, %v", len(events), err)
			}
			if len(Arr(p["contextHandoffs"])) != 1 || len(Arr(p["turnItems"])) != 1 || len(Arr(p["visibleTurnItems"])) != 1 {
				t.Fatal("missing or duplicate timeline metadata")
			}
			h := Obj(events[0].Body["payload"])
			item := Obj(events[1].Body["payload"])
			if h["id"] != run["contextHandoffId"] || h["id"] != item["contextHandoffId"] || h["strategy"] != strategy || item["strategy"] != strategy || h["toProviderThreadId"] != wantThread || item["toProviderThreadId"] != wantThread || h["summaryText"] != "" || h["history"] != nil || item["summary"] != nil {
				t.Fatal("incorrect handoff linkage or summary")
			}
			coverage := Obj(h["coveredRunOrdinals"])
			models := Arr(item["fromModelSelections"])
			if integer(coverage["from"]) != 2 || integer(coverage["to"]) != 2 || len(models) != 1 || Obj(models[0])["model"] != "before" || item["toModel"] != "after" {
				t.Fatal("incorrect handoff coverage or endpoints")
			}
			fixtures := failureStreamFixtures("provider-handoff", events)
			encoded, err := json.Marshal(fixtures)
			if err != nil || strings.Contains(string(encoded), "PRIVATE") {
				t.Fatal("handoff event leaked private data or failed to encode")
			}
			// Reuse the original TypeScript OrchestrationV2ThreadStreamItem round-trip oracle.
			failureOracle(t, fixtures)
		})
	}
}
