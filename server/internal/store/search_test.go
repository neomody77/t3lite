package store

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
)

func TestSearchTimelineInlineFallback(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()

	ctx := context.Background()
	if _, err := s.Update(ctx, "", nil, func(tx *Tx) (any, error) {
		return nil, tx.Put("project", "p1", Object{"id": "p1", "title": "Proj"})
	}); err != nil {
		t.Fatalf("put project: %v", err)
	}

	vis := []any{
		Object{
			"position":       0,
			"visibility":     "local",
			"sourceThreadId": "inline-1",
			"sourceItemId":   "i0",
			"item":           Object{"id": "i0", "type": "user_message", "text": "hello inline"},
		},
	}
	inlineProj := Object{
		"thread":           Object{"id": "inline-1", "projectId": "p1"},
		"visibleTurnItems": vis,
	}
	raw, err := json.Marshal(inlineProj)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if _, err := s.db.Exec(`INSERT INTO records(kind,id,body) VALUES('thread','inline-1',?)`, string(raw)); err != nil {
		t.Fatalf("insert inline: %v", err)
	}

	// Thread with no visibleTurnItems at all.
	if _, err := s.db.Exec(`INSERT INTO records(kind,id,body) VALUES('thread','inline-empty','{"thread":{"id":"inline-empty","projectId":"p1"}}')`); err != nil {
		t.Fatalf("insert inline-empty: %v", err)
	}

	var gotBytes, emptyBytes []byte
	if err := s.View(ctx, func(tx *Tx) error {
		var e error
		if gotBytes, e = tx.SearchTimeline(ctx, "inline-1"); e != nil {
			return e
		}
		if emptyBytes, e = tx.SearchTimeline(ctx, "inline-empty"); e != nil {
			return e
		}
		return nil
	}); err != nil {
		t.Fatalf("SearchTimeline: %v", err)
	}

	if gotBytes == nil {
		t.Fatal("expected inline visibleTurnItems bytes, got nil")
	}
	var gotVis, wantVis []any
	wantRaw, _ := json.Marshal(vis)
	if err := json.Unmarshal(gotBytes, &gotVis); err != nil {
		t.Fatalf("unmarshal gotBytes: %v", err)
	}
	_ = json.Unmarshal(wantRaw, &wantVis)
	if !reflect.DeepEqual(gotVis, wantVis) {
		t.Fatalf("inline SearchTimeline mismatch:\ngot:  %#v\nwant: %#v", gotVis, wantVis)
	}
	if emptyBytes != nil {
		t.Fatalf("expected nil for thread without visibleTurnItems, got %s", string(emptyBytes))
	}
}

func TestSearchCandidatesOrdersByUpdatedAtBeforeLimit(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()

	ctx := context.Background()
	if _, err := s.Update(ctx, "", nil, func(tx *Tx) (any, error) {
		return nil, tx.Put("project", "p1", Object{"id": "p1", "title": "Main"})
	}); err != nil {
		t.Fatalf("put project: %v", err)
	}

	// Insert t1 (lowest rowid) with the newest updatedAt, and t2..t5 with older timestamps.
	threads := []struct {
		id      string
		updated string
	}{
		{"t1", "2026-12-30T12:00:00Z"},
		{"t2", "2026-12-20T12:00:00Z"},
		{"t3", "2026-12-21T12:00:00Z"},
		{"t4", "2026-12-22T12:00:00Z"},
		{"t5", "2026-12-23T12:00:00Z"},
	}
	for _, th := range threads {
		if _, err := s.Update(ctx, "", nil, func(tx *Tx) (any, error) {
			return nil, tx.Put("thread", th.id, Object{
				"thread": Object{"id": th.id, "projectId": "p1", "updatedAt": th.updated},
			})
		}); err != nil {
			t.Fatalf("put %s: %v", th.id, err)
		}
	}

	// Bump t2 via thread_shell updatedAt so it becomes #2 ahead of t5.
	if _, err := s.Update(ctx, "", nil, func(tx *Tx) (any, error) {
		return nil, tx.Put("thread_shell", "t2", Object{
			"shell": Object{"id": "t2", "updatedAt": "2026-12-29T12:00:00Z"},
		})
	}); err != nil {
		t.Fatalf("put shell t2: %v", err)
	}

	var got []string
	if err := s.View(ctx, func(tx *Tx) error {
		return tx.SearchCandidates(ctx, 2, func(thread Object, project string) error {
			got = append(got, thread["id"].(string))
			return nil
		})
	}); err != nil {
		t.Fatalf("SearchCandidates: %v", err)
	}

	want := []string{"t1", "t2"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("SearchCandidates order mismatch: got %v, want %v", got, want)
	}
}
