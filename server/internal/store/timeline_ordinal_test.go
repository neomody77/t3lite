package store

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func ordinalFixture(t *testing.T) (*Store, string, Object) {
	t.Helper()
	base := t.TempDir()
	s, err := Open(base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	items := []any{}
	rows := []any{Object{"position": 0, "visibility": "inherited", "sourceThreadId": "ancestor", "sourceItemId": "ancestor-item", "item": Object{"id": "ancestor-item", "ordinal": 7}}}
	for index, kind := range []string{"user_message", "system_notice", "user_message", "assistant_message", "run_interrupt_request"} {
		ordinal := index
		if index == 0 {
			ordinal = 1000001
		}
		if index == 1 {
			ordinal = 2000023
		}
		item := Object{"id": kind + string(rune('a'+index)), "threadId": "thread", "ordinal": ordinal, "type": kind, "text": "retained body", "updatedAt": "2026-12-13T10:00:00Z", "runId": "run", "providerThreadId": "provider-binding"}
		items = append(items, item)
		rowItem := compatClone(item).(map[string]any)
		rowItem["rowOnlyField"] = "preserve visible metadata"
		rows = append(rows, Object{"position": len(rows), "visibility": "local", "sourceThreadId": "thread", "sourceItemId": item["id"], "item": rowItem})
	}
	p := Object{"thread": Object{"id": "thread"}, "turnItems": items, "visibleTurnItems": rows, "messages": []any{Object{"id": "user", "text": "unchanged"}}, "runs": []any{Object{"id": "failed-run", "status": "failed"}, Object{"id": "queued-run", "status": "queued"}}, "providerThreads": []any{Object{"id": "provider-binding", "nativeThreadRef": Object{"nativeId": "native"}}}}
	seedOrdinalFixture(t, s, p, 2)
	return s, base, p
}

func seedOrdinalFixture(t *testing.T, s *Store, p Object, imported int) {
	t.Helper()
	threadID := compatString(compatObject(p["thread"])["id"])
	_, err := s.Update(context.Background(), "", nil, func(tx *Tx) (any, error) {
		if err := tx.Put("thread", threadID, p); err != nil {
			return nil, err
		}
		if err := tx.Put("node.retained.threads", threadID, p["thread"]); err != nil {
			return nil, err
		}
		for index, value := range p["turnItems"].([]any) {
			item := compatObject(value)
			if index < imported {
				if err := tx.Put("node.retained.turn_items", compatString(item["id"]), item); err != nil {
					return nil, err
				}
			} else {
				if _, err := tx.Emit(threadID, "domain", Object{"id": "original-event:" + compatString(item["id"]), "threadId": threadID, "occurredAt": item["updatedAt"], "type": "turn-item.updated", "payload": item}); err != nil {
					return nil, err
				}
			}
		}
		return nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func storedOrdinalProjection(t *testing.T, s *Store, id string) Object {
	t.Helper()
	var p Object
	if err := s.View(context.Background(), func(tx *Tx) error { var err error; p, err = tx.Get("thread", id); return err }); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestTimelineOrdinalRepairPreservesHistoryAndResumes(t *testing.T) {
	s, base, _ := ordinalFixture(t)
	ctx := context.Background()
	before := storedOrdinalProjection(t, s, "thread")
	originalEvents, err := s.Events(ctx, 0, "thread", 100)
	if err != nil {
		t.Fatal(err)
	}
	dry, err := s.RepairTimelineOrdinals(ctx, "thread", false)
	if err != nil || dry.ChangedItems != 3 || dry.Applied {
		t.Fatalf("dry run: %+v %v", dry, err)
	}
	if !reflect.DeepEqual(before, storedOrdinalProjection(t, s, "thread")) {
		t.Fatal("dry run wrote projection")
	}
	applied, err := s.RepairTimelineOrdinals(ctx, "thread", true)
	if err != nil || applied.ChangedItems != 3 || applied.SnapshotSequence != dry.SnapshotSequence+3 {
		t.Fatalf("apply: %+v %v", applied, err)
	}
	after := storedOrdinalProjection(t, s, "thread")
	expected := compatClone(before).(map[string]any)
	for index, value := range expected["turnItems"].([]any) {
		if index >= 2 {
			compatObject(value)["ordinal"] = float64(2000022 + index)
		}
	}
	for index, value := range expected["visibleTurnItems"].([]any) {
		if index >= 3 {
			compatObject(compatObject(value)["item"])["ordinal"] = float64(2000021 + index)
		}
	}
	if !reflect.DeepEqual(after, expected) {
		t.Fatal("repair changed fields beyond the proven Go ordinals")
	}
	events, err := s.Events(ctx, 0, "thread", 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != len(originalEvents)+3 || !reflect.DeepEqual(events[:len(originalEvents)], originalEvents) {
		t.Fatal("original events were altered")
	}
	if err := s.View(ctx, func(tx *Tx) error {
		audits, err := tx.List("timeline-ordinal-audit")
		if err != nil {
			return err
		}
		if len(audits) != 1 {
			t.Fatal("missing repair audit")
		}
		original, err := decode(compatString(audits[0]["originalBody"]))
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(original, before) {
			t.Fatal("audit did not retain original body")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	restarted, err := Open(base)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	again, err := restarted.RepairTimelineOrdinals(ctx, "thread", true)
	if err != nil || again.ChangedItems != 0 || again.SnapshotSequence != applied.SnapshotSequence {
		t.Fatalf("not idempotent across restart: %+v %v", again, err)
	}
}

func TestTimelineOrdinalRepairRejectsUnprovenChanges(t *testing.T) {
	for _, scenario := range []string{"no-import", "imported-regression", "other-ordinal", "creation-mismatch", "other-source", "visible-order"} {
		t.Run(scenario, func(t *testing.T) {
			s, _, _ := ordinalFixture(t)
			_, err := s.Update(context.Background(), "", nil, func(tx *Tx) (any, error) {
				p, err := tx.Get("thread", "thread")
				if err != nil {
					return nil, err
				}
				items := p["turnItems"].([]any)
				switch scenario {
				case "no-import":
					if err := tx.Delete("node.retained.threads", "thread"); err != nil {
						return nil, err
					}
				case "imported-regression":
					compatObject(items[1])["ordinal"] = 1
				case "other-ordinal":
					compatObject(items[2])["ordinal"] = 8
				case "creation-mismatch":
					if _, err := tx.tx.Exec(`UPDATE events SET body=json_set(body,'$.payload.ordinal',77)`); err != nil {
						return nil, err
					}
				case "other-source":
					compatObject(items[2])["threadId"] = "ancestor"
				case "visible-order":
					rows := p["visibleTurnItems"].([]any)
					rows[1], rows[2] = rows[2], rows[1]
				}
				return nil, tx.Put("thread", "thread", p)
			})
			if err != nil {
				t.Fatal(err)
			}
			before := storedOrdinalProjection(t, s, "thread")
			if _, err := s.RepairTimelineOrdinals(context.Background(), "thread", true); err == nil {
				t.Fatal("accepted unproven repair")
			}
			if !reflect.DeepEqual(before, storedOrdinalProjection(t, s, "thread")) {
				t.Fatal("failed validation changed projection")
			}
		})
	}
}

func TestTimelineOrdinalRepairRollsBackOnEventFailure(t *testing.T) {
	s, _, _ := ordinalFixture(t)
	ctx := context.Background()
	before := storedOrdinalProjection(t, s, "thread")
	if _, err := s.db.Exec(`CREATE TRIGGER reject_repair_event BEFORE INSERT ON events WHEN json_extract(NEW.body,'$.id') LIKE 'timeline-ordinal-v1:%' BEGIN SELECT RAISE(ABORT,'fixture event failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RepairTimelineOrdinals(ctx, "thread", true); err == nil {
		t.Fatal("repair should fail")
	}
	if !reflect.DeepEqual(before, storedOrdinalProjection(t, s, "thread")) {
		t.Fatal("partial projection committed")
	}
	if err := s.View(ctx, func(tx *Tx) error {
		audits, err := tx.List("timeline-ordinal-audit")
		if len(audits) != 0 {
			t.Fatal("partial audit committed")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DROP TRIGGER reject_repair_event`); err != nil {
		t.Fatal(err)
	}
	if report, err := s.RepairTimelineOrdinals(ctx, "thread", true); err != nil || report.ChangedItems != 3 {
		t.Fatalf("retry: %+v %v", report, err)
	}
}

func TestTimelineOrdinalRepairCapturedFixture(t *testing.T) {
	source := os.Getenv("T3_TIMELINE_FIXTURE")
	if source == "" {
		return
	}
	raw, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	var snapshot Object
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		t.Fatal(err)
	}
	p := compatObject(snapshot["projection"])
	threadID := compatString(compatObject(p["thread"])["id"])
	imported := 0
	for _, value := range p["turnItems"].([]any) {
		if turnItemOrdinal(compatObject(value)) < 1000000 {
			break
		}
		imported++
	}
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	seedOrdinalFixture(t, s, p, imported)
	beforeEvents, err := s.Events(context.Background(), 0, threadID, 10000)
	if err != nil {
		t.Fatal(err)
	}
	report, err := s.RepairTimelineOrdinals(context.Background(), threadID, true)
	if err != nil {
		t.Fatal(err)
	}
	if report.ChangedItems != 24 {
		t.Fatalf("captured fixture repairs=%d, want 24", report.ChangedItems)
	}
	repaired := storedOrdinalProjection(t, s, threadID)
	events, err := s.Events(context.Background(), int64(len(beforeEvents)), threadID, 10000)
	if err != nil {
		t.Fatal(err)
	}
	typed := []any{}
	for _, event := range events {
		typed = append(typed, Object{"kind": "event", "sequence": event.Sequence, "event": event.Body})
	}
	evidence := os.Getenv("T3_TIMELINE_EVIDENCE")
	if evidence == "" {
		t.Fatal("fixture execution requires external evidence directory")
	}
	for name, value := range map[string]any{"repair-snapshot.json": Object{"snapshotSequence": report.SnapshotSequence, "projection": repaired}, "repair-events.json": typed, "repair-report.json": report} {
		output, err := json.MarshalIndent(value, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(evidence, name), output, 0600); err != nil {
			t.Fatal(err)
		}
	}
}
