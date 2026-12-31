package store

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

func TestThreadSplitO1BaseAndAppendRoundTrip(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer s.Close()

	const tid = "thread:o1"
	const initialCount = 2000
	items := make([]any, 0, initialCount)
	visible := make([]any, 0, initialCount)
	for i := range initialCount {
		item := Object{
			"id":      fmt.Sprintf("item:%d", i),
			"ordinal": i,
			"type":    "assistant_message",
			"text":    "synthetic payload",
		}
		items = append(items, item)
		visible = append(visible, Object{
			"visibility":     "local",
			"sourceThreadId": tid,
			"sourceItemId":   item["id"],
			"item":           item,
		})
	}
	proj := Object{
		"thread":           Object{"id": tid, "title": "large"},
		"turnItems":        items,
		"visibleTurnItems": visible,
		"updatedAt":        "2026-12-31T00:00:00Z",
	}
	if _, err := s.Update(ctx, "", nil, func(tx *Tx) (any, error) {
		return nil, tx.Put("thread", tid, proj)
	}); err != nil {
		t.Fatalf("seed thread: %v", err)
	}

	start := time.Now()
	if _, err := s.Update(ctx, "", nil, func(tx *Tx) (any, error) {
		base, split, err := tx.GetThreadBase(tid)
		if err != nil {
			return nil, err
		}
		if !split {
			t.Fatalf("expected split=true")
		}
		if _, has := base["turnItems"]; has {
			t.Fatalf("expected GetThreadBase to omit turnItems")
		}
		nextOrd, err := tx.NextSplitTurnItemOrdinal(tid)
		if err != nil {
			return nil, err
		}
		if nextOrd != initialCount {
			t.Fatalf("expected nextOrd=%d, got %d", initialCount, nextOrd)
		}
		newItem := Object{
			"id":      "item:new",
			"ordinal": nextOrd,
			"type":    "user_message",
			"text":    "hello o1",
		}
		if err := tx.UpsertSplitTurnItem(tid, newItem, true); err != nil {
			return nil, err
		}
		base["updatedAt"] = "2026-12-31T00:01:00Z"
		return nil, tx.PutThreadBase(tid, base)
	}); err != nil {
		t.Fatalf("o1 append: %v", err)
	}
	elapsed := time.Since(start)
	t.Logf("O(1) base read + append + base write on %d items took %v", initialCount, elapsed)

	if err := s.View(ctx, func(tx *Tx) error {
		full, err := tx.Get("thread", tid)
		if err != nil {
			return err
		}
		gotItems := full["turnItems"].([]any)
		if len(gotItems) != initialCount+1 {
			t.Fatalf("expected %d turnItems, got %d", initialCount+1, len(gotItems))
		}
		last := gotItems[len(gotItems)-1].(Object)
		if last["id"] != "item:new" || last["text"] != "hello o1" {
			t.Fatalf("unexpected last turnItem: %#v", last)
		}
		gotVis := full["visibleTurnItems"].([]any)
		if len(gotVis) != initialCount+1 {
			t.Fatalf("expected %d visibleTurnItems, got %d", initialCount+1, len(gotVis))
		}
		return nil
	}); err != nil {
		t.Fatalf("verify full reassembly: %v", err)
	}
}

func TestPutThreadBaseSyncsShellFieldsWithoutClobberingPrefetch(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer s.Close()

	const tid = "thread:shell-sync"
	if _, err := s.Update(ctx, "", nil, func(tx *Tx) (any, error) {
		if err := tx.Put("thread", tid, Object{
			"thread":           Object{"id": tid, "title": "old", "lastVisitedAt": nil, "archivedAt": nil, "deletedAt": nil},
			"turnItems":        []any{Object{"id": "item:0", "ordinal": 0, "type": "user_message"}},
			"visibleTurnItems": []any{Object{"visibility": "local", "sourceThreadId": tid, "sourceItemId": "item:0", "item": Object{"id": "item:0", "ordinal": 0, "type": "user_message"}}},
		}); err != nil {
			return nil, err
		}
		return nil, tx.Put("thread_shell", tid, Object{
			"archivedAt": nil,
			"deletedAt":  nil,
			"shell": Object{
				"id":                  tid,
				"title":               "old",
				"lastVisitedAt":       nil,
				"allowDetailPrefetch": false,
			},
		})
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	if _, err := s.Update(ctx, "", nil, func(tx *Tx) (any, error) {
		base, split, err := tx.GetThreadBase(tid)
		if err != nil || !split {
			t.Fatalf("GetThreadBase: split=%v err=%v", split, err)
		}
		th := base["thread"].(Object)
		th["lastVisitedAt"] = "2026-12-31T02:00:00Z"
		th["title"] = "new"
		return nil, tx.PutThreadBase(tid, base)
	}); err != nil {
		t.Fatalf("PutThreadBase: %v", err)
	}

	if err := s.View(ctx, func(tx *Tx) error {
		rec, err := tx.Get("thread_shell", tid)
		if err != nil {
			return err
		}
		shell := rec["shell"].(Object)
		if shell["lastVisitedAt"] != "2026-12-31T02:00:00Z" {
			t.Fatalf("expected updated lastVisitedAt, got %v", shell["lastVisitedAt"])
		}
		if shell["title"] != "new" {
			t.Fatalf("expected updated title, got %v", shell["title"])
		}
		if shell["allowDetailPrefetch"] != false {
			t.Fatalf("expected allowDetailPrefetch=false preserved, got %v", shell["allowDetailPrefetch"])
		}
		return nil
	}); err != nil {
		t.Fatalf("verify shell: %v", err)
	}
}
