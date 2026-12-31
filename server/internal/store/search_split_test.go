package store

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
)

func TestSearchMessagesReadsSplitThreadEntities(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer s.Close()

	const tid = "thread:search-split"
	proj := Object{
		"thread":           Object{"id": tid, "title": "search split"},
		"messages":         []any{Object{"id": "m1", "role": "user", "text": "first"}, Object{"id": "m2", "role": "assistant", "text": "second"}},
		"turnItems":        []any{Object{"id": "i1", "ordinal": 0, "type": "user_message"}},
		"visibleTurnItems": []any{Object{"visibility": "local", "sourceThreadId": tid, "sourceItemId": "i1", "item": Object{"id": "i1", "ordinal": 0, "type": "user_message"}}},
	}
	if _, err := s.Update(ctx, "", nil, func(tx *Tx) (any, error) {
		if err := tx.Put("thread", tid, proj); err != nil {
			return nil, err
		}
		return nil, tx.UpsertSplitEntity(tid, "messages", Object{"id": "m3", "role": "user", "text": "newest"})
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	var got []string
	if err := s.View(ctx, func(tx *Tx) error {
		return tx.SearchMessages(ctx, tid, 2, func(raw []byte) bool {
			var m Object
			if err := json.Unmarshal(raw, &m); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			got = append(got, m["text"].(string))
			return true
		})
	}); err != nil {
		t.Fatalf("SearchMessages: %v", err)
	}
	if len(got) != 2 || got[0] != "newest" || got[1] != "second" {
		t.Fatalf("expected [newest second], got %v", got)
	}
}
