package store

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

func TestThreadEntitiesSplitShrinksBaseAndRoundTripsO1(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer s.Close()

	const tid = "thread:entities"
	const n = 400
	subagents := make([]any, n)
	messages := make([]any, n)
	nodes := make([]any, n)
	sessions := make([]any, 50)
	for i := range n {
		subagents[i] = Object{"id": fmt.Sprintf("sub:%d", i), "title": "subagent payload padding padding padding padding"}
		messages[i] = Object{"id": fmt.Sprintf("msg:%d", i), "role": "assistant", "text": "message payload padding padding padding padding"}
		nodes[i] = Object{"id": fmt.Sprintf("node:%d", i), "kind": "root_turn", "status": "completed"}
	}
	for i := range sessions {
		sessions[i] = Object{"id": fmt.Sprintf("sess:%d", i), "status": "completed"}
	}
	proj := Object{
		"thread":           Object{"id": tid, "title": "huge"},
		"runs":             []any{Object{"id": "run:1", "status": "completed"}},
		"subagents":        subagents,
		"messages":         messages,
		"nodes":            nodes,
		"providerSessions": sessions,
		"turnItems":        []any{Object{"id": "item:0", "ordinal": 0, "type": "user_message"}},
		"visibleTurnItems": []any{Object{"visibility": "local", "sourceThreadId": tid, "sourceItemId": "item:0", "item": Object{"id": "item:0", "ordinal": 0, "type": "user_message"}}},
		"updatedAt":        "2026-12-31T00:00:00Z",
	}

	if _, err := s.Update(ctx, "", nil, func(tx *Tx) (any, error) {
		return nil, tx.Put("thread", tid, proj)
	}); err != nil {
		t.Fatalf("put thread: %v", err)
	}

	// Verify skeleton in records.body dropped drastically.
	var skelBytes int
	if err := s.View(ctx, func(tx *Tx) error {
		return tx.tx.QueryRow("SELECT length(body) FROM records WHERE kind='thread' AND id=?", tid).Scan(&skelBytes)
	}); err != nil {
		t.Fatalf("read skeleton length: %v", err)
	}
	t.Logf("records.body skeleton bytes after entity split: %d", skelBytes)
	if skelBytes > 1024 {
		t.Fatalf("expected tiny skeleton < 1KB, got %d bytes", skelBytes)
	}

	// O(1) append of 1 message + 1 node.
	start := time.Now()
	if _, err := s.Update(ctx, "", nil, func(tx *Tx) (any, error) {
		base, split, err := tx.GetThreadBase(tid)
		if err != nil || !split {
			t.Fatalf("GetThreadBase: split=%v err=%v", split, err)
		}
		if _, has := base["subagents"]; has {
			t.Fatalf("expected subagents stripped from base")
		}
		if _, has := base["messages"]; has {
			t.Fatalf("expected messages stripped from base")
		}
		if err := tx.UpsertSplitEntity(tid, "messages", Object{"id": "msg:new", "role": "user", "text": "fast"}); err != nil {
			return nil, err
		}
		if err := tx.UpsertSplitEntity(tid, "nodes", Object{"id": "node:new", "kind": "root_turn", "status": "pending"}); err != nil {
			return nil, err
		}
		base["updatedAt"] = "2026-12-31T00:01:00Z"
		return nil, tx.PutThreadBase(tid, base)
	}); err != nil {
		t.Fatalf("o1 entity append: %v", err)
	}
	t.Logf("O(1) entity append took %v", time.Since(start))

	// Verify BOTH tx.Get and tx.ThreadBytes return all entities including the newly appended ones.
	if err := s.View(ctx, func(tx *Tx) error {
		full, err := tx.Get("thread", tid)
		if err != nil {
			return err
		}
		if len(full["subagents"].([]any)) != n || len(full["messages"].([]any)) != n+1 || len(full["nodes"].([]any)) != n+1 || len(full["providerSessions"].([]any)) != 50 {
			t.Fatalf("unexpected counts: sub=%d msg=%d node=%d sess=%d",
				len(full["subagents"].([]any)),
				len(full["messages"].([]any)),
				len(full["nodes"].([]any)),
				len(full["providerSessions"].([]any)),
			)
		}
		raw, err := tx.ThreadBytes(tid)
		if err != nil {
			return err
		}
		var parsed Object
		if err := json.Unmarshal(raw, &parsed); err != nil {
			t.Fatalf("ThreadBytes produced invalid JSON: %v", err)
		}
		if len(parsed["messages"].([]any)) != n+1 {
			t.Fatalf("ThreadBytes missing appended message")
		}
		return nil
	}); err != nil {
		t.Fatalf("verify reassembly: %v", err)
	}
}
