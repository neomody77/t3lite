package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestThreadSplitRoundTripAndDedup(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()

	ctx := context.Background()
	bigText := strings.Repeat("x", 4096)
	item0 := Object{"id": "item-0", "type": "dynamic_tool", "output": bigText}
	item1 := Object{"id": "item-1", "type": "assistant_message", "text": "hello"}
	inherited := Object{
		"position":       1,
		"visibility":     "inherited",
		"sourceThreadId": "parent-thread",
		"sourceItemId":   "parent-item-1",
		"item":           Object{"id": "parent-item-1", "type": "user_message", "text": "from parent"},
	}
	modifiedLocal := Object{
		"position":       2,
		"visibility":     "local",
		"sourceThreadId": "t1",
		"sourceItemId":   "item-1",
		"item":           Object{"id": "item-1", "type": "assistant_message", "text": "redacted"},
	}
	original := Object{
		"thread": Object{"id": "t1", "title": "Split Test"},
		"runs":   []any{Object{"id": "r1", "status": "completed"}},
		"attempts": []any{},
		"runtimeRequests": []any{},
		"turnItems": []any{item0, item1},
		"visibleTurnItems": []any{
			Object{
				"position":       0,
				"visibility":     "local",
				"sourceThreadId": "t1",
				"sourceItemId":   "item-0",
				"item":           item0,
			},
			inherited,
			modifiedLocal,
		},
	}

	if _, err := s.Update(ctx, "", nil, func(tx *Tx) (any, error) {
		return nil, tx.Put("thread", "t1", original)
	}); err != nil {
		t.Fatalf("Put: %v", err)
	}

	// Verify caller map was not mutated.
	if _, ok := original["turnItems"]; !ok {
		t.Fatal("Put mutated caller map: missing turnItems")
	}
	if _, ok := original["visibleTurnItems"]; !ok {
		t.Fatal("Put mutated caller map: missing visibleTurnItems")
	}

	// Verify skeleton record does NOT contain turnItems or visibleTurnItems.
	var skeletonRaw string
	if err := s.db.QueryRow("SELECT body FROM records WHERE kind='thread' AND id='t1'").Scan(&skeletonRaw); err != nil {
		t.Fatalf("scan skeleton: %v", err)
	}
	if strings.Contains(skeletonRaw, bigText) {
		t.Fatal("skeleton still contains large turnItem payload")
	}
	if strings.Contains(skeletonRaw, `"turnItems"`) || strings.Contains(skeletonRaw, `"visibleTurnItems"`) {
		t.Fatalf("skeleton should not contain split arrays: %s", skeletonRaw)
	}

	// Verify local identical visibleTurnItems[0] is stored as a NULL-payload ref row.
	var isRef int
	var itemJSON *string
	if err := s.db.QueryRow("SELECT is_ref, item_json FROM thread_visible_items WHERE thread_id='t1' AND position=0").Scan(&isRef, &itemJSON); err != nil {
		t.Fatalf("scan visible ref: %v", err)
	}
	if isRef != 1 || itemJSON != nil {
		t.Fatalf("expected position 0 to be ref row with NULL item_json, got is_ref=%d item_json=%v", isRef, itemJSON)
	}

	// Verify inherited and modified rows are stored verbatim (is_ref=0).
	for _, pos := range []int{1, 2} {
		var r int
		var ij *string
		if err := s.db.QueryRow("SELECT is_ref, item_json FROM thread_visible_items WHERE thread_id='t1' AND position=?", pos).Scan(&r, &ij); err != nil {
			t.Fatalf("scan visible pos %d: %v", pos, err)
		}
		if r != 0 || ij == nil {
			t.Fatalf("expected position %d to be non-ref row, got is_ref=%d", pos, r)
		}
	}

	// Verify exact round-trip via Get, GetRaw, ThreadBytes, List, ListMap.
	var got Object
	var gotRaw string
	var gotBytes []byte
	var gotList []Object
	var gotMap map[string]Object
	if err := s.View(ctx, func(tx *Tx) error {
		var e error
		if got, e = tx.Get("thread", "t1"); e != nil {
			return e
		}
		if gotRaw, e = tx.GetRaw("thread", "t1"); e != nil {
			return e
		}
		if gotBytes, e = tx.ThreadBytes("t1"); e != nil {
			return e
		}
		if gotList, e = tx.List("thread"); e != nil {
			return e
		}
		if gotMap, e = tx.ListMap("thread"); e != nil {
			return e
		}
		return nil
	}); err != nil {
		t.Fatalf("View: %v", err)
	}

	wantJSON, _ := json.Marshal(original)
	var wantObj Object
	_ = json.Unmarshal(wantJSON, &wantObj)
	if !reflect.DeepEqual(got, wantObj) {
		t.Fatalf("Get mismatch:\ngot:  %#v\nwant: %#v", got, wantObj)
	}
	var rawObj, bytesObj Object
	if err := json.Unmarshal([]byte(gotRaw), &rawObj); err != nil || !reflect.DeepEqual(rawObj, wantObj) {
		t.Fatalf("GetRaw mismatch: err=%v", err)
	}
	if err := json.Unmarshal(gotBytes, &bytesObj); err != nil || !reflect.DeepEqual(bytesObj, wantObj) {
		t.Fatalf("ThreadBytes mismatch: err=%v", err)
	}
	if len(gotList) != 1 || !reflect.DeepEqual(gotList[0], wantObj) {
		t.Fatalf("List mismatch: len=%d", len(gotList))
	}
	if !reflect.DeepEqual(gotMap["t1"], wantObj) {
		t.Fatalf("ListMap mismatch")
	}

	// Verify incremental update + delete cleanup.
	item1Updated := Object{"id": "item-1", "type": "assistant_message", "text": "updated"}
	updated := Object{
		"thread":           original["thread"],
		"runs":             original["runs"],
		"attempts":         original["attempts"],
		"runtimeRequests":  original["runtimeRequests"],
		"turnItems":        []any{item0, item1Updated},
		"visibleTurnItems": original["visibleTurnItems"],
	}
	if _, err := s.Update(ctx, "", nil, func(tx *Tx) (any, error) {
		return nil, tx.Put("thread", "t1", updated)
	}); err != nil {
		t.Fatalf("Put update: %v", err)
	}
	// Verify item-0 digest/body row remained valid and item-1 updated.
	var text1 string
	if err := s.View(ctx, func(tx *Tx) error {
		p, e := tx.Get("thread", "t1")
		if e != nil {
			return e
		}
		ti := p["turnItems"].([]any)
		text1 = ti[1].(Object)["text"].(string)
		return nil
	}); err != nil {
		t.Fatalf("View after update: %v", err)
	}
	if text1 != "updated" {
		t.Fatalf("expected updated text, got %q", text1)
	}

	// Verify TryDrain succeeds on split thread.
	resume, err := s.TryDrain(ctx)
	if err != nil {
		t.Fatalf("TryDrain on split thread failed: %v", err)
	}
	resume()

	// Verify Delete removes rows from all split tables.
	if _, err := s.Update(ctx, "", nil, func(tx *Tx) (any, error) {
		return nil, tx.Delete("thread", "t1")
	}); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	for _, tbl := range []string{"thread_split_meta", "thread_turn_items", "thread_visible_items"} {
		var cnt int
		if err := s.db.QueryRow("SELECT COUNT(*) FROM " + tbl + " WHERE thread_id='t1'").Scan(&cnt); err != nil {
			t.Fatalf("count %s: %v", tbl, err)
		}
		if cnt != 0 {
			t.Fatalf("expected 0 rows in %s after delete, got %d", tbl, cnt)
		}
	}
}

func TestThreadSplitLegacyMigration(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()

	bigText := strings.Repeat("y", 8192)
	legacy := Object{
		"thread": Object{"id": "leg1", "title": "Legacy"},
		"turnItems": []any{
			Object{"id": "i0", "type": "dynamic_tool", "output": bigText},
		},
		"visibleTurnItems": []any{
			Object{
				"position":       0,
				"visibility":     "local",
				"sourceThreadId": "leg1",
				"sourceItemId":   "i0",
				"item":           Object{"id": "i0", "type": "dynamic_tool", "output": bigText},
			},
		},
	}
	raw, _ := json.Marshal(legacy)
	if _, err := s.db.Exec("INSERT INTO records(kind,id,body) VALUES('thread','leg1',?)", string(raw)); err != nil {
		t.Fatalf("insert legacy: %v", err)
	}

	ctx := context.Background()
	stats, err := s.MigrateSplitThreads(ctx)
	if err != nil {
		t.Fatalf("MigrateSplitThreads: %v", err)
	}
	if stats.Migrated != 1 || stats.BytesAfter >= stats.BytesBefore {
		t.Fatalf("unexpected migration stats: %+v", stats)
	}

	// Second call is idempotent.
	stats2, err := s.MigrateSplitThreads(ctx)
	if err != nil {
		t.Fatalf("second MigrateSplitThreads: %v", err)
	}
	if stats2.AlreadySplit != 1 || stats2.Migrated != 0 {
		t.Fatalf("expected idempotent second migration, got %+v", stats2)
	}

	// Verify data reads back identically.
	var got Object
	if err := s.View(ctx, func(tx *Tx) error {
		var e error
		got, e = tx.Get("thread", "leg1")
		return e
	}); err != nil {
		t.Fatalf("View migrated: %v", err)
	}
	var want Object
	_ = json.Unmarshal(raw, &want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("migrated round-trip mismatch")
	}
}

func TestThreadSplitWriteAmplification2000Items(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()

	ctx := context.Background()
	const n = 2000
	items := make([]any, n)
	visible := make([]any, n)
	for i := range n {
		item := Object{
			"id":   fmt.Sprintf("item-%04d", i),
			"type": "assistant_message",
			"text": fmt.Sprintf("body-%04d", i),
		}
		items[i] = item
		visible[i] = Object{
			"position":       i,
			"visibility":     "local",
			"sourceThreadId": "t2k",
			"sourceItemId":   item["id"],
			"item":           item,
		}
	}

	proj := Object{
		"thread":           Object{"id": "t2k", "title": "2k"},
		"runs":             []any{},
		"attempts":         []any{},
		"runtimeRequests":  []any{},
		"turnItems":        items,
		"visibleTurnItems": visible,
	}
	if _, err := s.Update(ctx, "", nil, func(tx *Tx) (any, error) {
		return nil, tx.Put("thread", "t2k", proj)
	}); err != nil {
		t.Fatalf("initial Put: %v", err)
	}

	// Track SQLite UPDATE operations per table.
	for _, stmt := range []string{
		`CREATE TABLE write_audit(tbl TEXT NOT NULL, row_key TEXT NOT NULL)`,
		`CREATE TRIGGER trg_turn_items_upd AFTER UPDATE ON thread_turn_items BEGIN INSERT INTO write_audit VALUES('turn_items', NEW.item_id); END`,
		`CREATE TRIGGER trg_vis_items_upd AFTER UPDATE ON thread_visible_items BEGIN INSERT INTO write_audit VALUES('visible_items', CAST(NEW.position AS TEXT)); END`,
		`CREATE TRIGGER trg_records_upd AFTER UPDATE ON records WHEN NEW.kind='thread' BEGIN INSERT INTO write_audit VALUES('records', NEW.id); END`,
	} {
		if _, err := s.db.Exec(stmt); err != nil {
			t.Fatalf("setup trigger: %v", err)
		}
	}

	resetAudit := func() {
		t.Helper()
		if _, err := s.db.Exec(`DELETE FROM write_audit`); err != nil {
			t.Fatalf("reset audit: %v", err)
		}
	}
	auditCounts := func() map[string]int {
		t.Helper()
		rows, err := s.db.Query(`SELECT tbl, COUNT(*) FROM write_audit GROUP BY tbl`)
		if err != nil {
			t.Fatalf("query audit: %v", err)
		}
		defer rows.Close()
		out := map[string]int{}
		for rows.Next() {
			var tbl string
			var cnt int
			if err := rows.Scan(&tbl, &cnt); err != nil {
				t.Fatalf("scan audit: %v", err)
			}
			out[tbl] = cnt
		}
		return out
	}

	// 1. Update 1 item via Put: only that 1 turn_item row + skeleton should update.
	changedItem := Object{
		"id":   "item-0999",
		"type": "assistant_message",
		"text": "updated-via-put",
	}
	items[999] = changedItem
	visible[999] = Object{
		"position":       999,
		"visibility":     "local",
		"sourceThreadId": "t2k",
		"sourceItemId":   "item-0999",
		"item":           changedItem,
	}
	if _, err := s.Update(ctx, "", nil, func(tx *Tx) (any, error) {
		return nil, tx.Put("thread", "t2k", proj)
	}); err != nil {
		t.Fatalf("Put 1 changed item: %v", err)
	}
	counts := auditCounts()
	if counts["turn_items"] != 1 || counts["records"] != 1 || counts["visible_items"] != 0 {
		t.Fatalf("unexpected write amplification on Put: %+v (want turn_items=1, records=1, visible_items=0)", counts)
	}

	// 2. Targeted PutThreadItem on 1 item: zero skeleton and zero visible rewrites.
	resetAudit()
	if _, err := s.Update(ctx, "", nil, func(tx *Tx) (any, error) {
		return nil, tx.PutThreadItem("t2k", Object{
			"id":   "item-0500",
			"type": "assistant_message",
			"text": "updated-via-helper",
		}, 500)
	}); err != nil {
		t.Fatalf("PutThreadItem: %v", err)
	}
	counts = auditCounts()
	if counts["turn_items"] != 1 || counts["records"] != 0 || counts["visible_items"] != 0 {
		t.Fatalf("unexpected writes on PutThreadItem: %+v (want turn_items=1, records=0, visible_items=0)", counts)
	}

	// 3. No-op PutThreadItem with identical content: zero updates.
	resetAudit()
	if _, err := s.Update(ctx, "", nil, func(tx *Tx) (any, error) {
		return nil, tx.PutThreadItem("t2k", Object{
			"id":   "item-0500",
			"type": "assistant_message",
			"text": "updated-via-helper",
		}, 500)
	}); err != nil {
		t.Fatalf("no-op PutThreadItem: %v", err)
	}
	if counts = auditCounts(); len(counts) != 0 {
		t.Fatalf("expected zero updates on no-op PutThreadItem, got %+v", counts)
	}

	// 4. Targeted PutVisibleItem with non-matching payload: only that visible row updates.
	resetAudit()
	if _, err := s.Update(ctx, "", nil, func(tx *Tx) (any, error) {
		return nil, tx.PutVisibleItem("t2k", 10, Object{
			"position":       10,
			"visibility":     "local",
			"sourceThreadId": "t2k",
			"sourceItemId":   "item-0010",
			"item":           Object{"id": "item-0010", "type": "assistant_message", "text": "redacted"},
		})
	}); err != nil {
		t.Fatalf("PutVisibleItem: %v", err)
	}
	counts = auditCounts()
	if counts["visible_items"] != 1 || counts["turn_items"] != 0 || counts["records"] != 0 {
		t.Fatalf("unexpected writes on PutVisibleItem: %+v (want visible_items=1, turn_items=0, records=0)", counts)
	}

	// 5. Verify direct JSON assembly via ThreadBytes and GetRaw matches Get.
	var got Object
	var gotBytes []byte
	var gotRaw string
	if err := s.View(ctx, func(tx *Tx) error {
		var e error
		if got, e = tx.Get("thread", "t2k"); e != nil {
			return e
		}
		if gotBytes, e = tx.ThreadBytes("t2k"); e != nil {
			return e
		}
		if gotRaw, e = tx.GetRaw("thread", "t2k"); e != nil {
			return e
		}
		return nil
	}); err != nil {
		t.Fatalf("View: %v", err)
	}
	var bytesObj, rawObj Object
	if err := json.Unmarshal(gotBytes, &bytesObj); err != nil {
		t.Fatalf("unmarshal ThreadBytes: %v", err)
	}
	if err := json.Unmarshal([]byte(gotRaw), &rawObj); err != nil {
		t.Fatalf("unmarshal GetRaw: %v", err)
	}
	if !reflect.DeepEqual(bytesObj, got) || !reflect.DeepEqual(rawObj, got) {
		t.Fatalf("assembled JSON mismatch vs Get")
	}
}

func TestStoreCorruptionLatch(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()

	if s.CorruptError() != nil {
		t.Fatalf("expected nil initial CorruptError")
	}
	if s.RecordCorruption(errors.New("ordinary error")) {
		t.Fatalf("ordinary error should not latch corruption")
	}
	first := errors.New("SQLITE_CORRUPT: database disk image is malformed")
	if !s.RecordCorruption(first) {
		t.Fatalf("expected corruption error to latch")
	}
	second := errors.New("SQLITE_CORRUPT: second")
	if !s.RecordCorruption(second) {
		t.Fatalf("expected second corruption error to report true")
	}
	if s.CorruptError() != first {
		t.Fatalf("expected first error to stay latched, got %v", s.CorruptError())
	}
}
