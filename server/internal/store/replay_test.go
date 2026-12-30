package store

import (
	"context"
	"fmt"
	"testing"
)

func replayFixture(t *testing.T, count int) *Store {
	t.Helper()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	_, err = s.Update(context.Background(), "", nil, func(tx *Tx) (any, error) {
		for i := 0; i < count; i++ {
			if _, err := tx.Emit(fmt.Sprintf("unrelated-thread-%d", i), "domain", Object{"large": "payload not needed for a replay budget"}); err != nil {
				return nil, err
			}
		}
		return nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestLegacyUserMessageReplay(t *testing.T) {
	s := replayFixture(t, 0)
	ctx := context.Background()
	message := Object{"id": "m", "threadId": "a", "role": "user", "context": Object{"version": 1, "records": []any{}}}
	item := Object{"type": "user_message", "messageId": "m", "threadId": "a"}
	var after int64
	_, err := s.Update(ctx, "", nil, func(tx *Tx) (any, error) {
		emit := func(kind string, payload Object) (int64, error) {
			return tx.Emit("a", "domain", Object{"threadId": "a", "type": kind, "payload": payload})
		}
		var err error
		after, err = emit("message.updated", message)
		if err != nil {
			return nil, err
		}
		if _, err = emit("turn-item.updated", item); err != nil {
			return nil, err
		}
		message["id"] = "other"
		if _, err = emit("message.updated", message); err != nil {
			return nil, err
		}
		return emit("turn-item.updated", item)
	})
	if err != nil {
		t.Fatal(err)
	}
	events, err := s.Events(ctx, 0, "", 4)
	if err != nil || len(events) != 4 || compatObject(events[1].Body["payload"])["context"] == nil || compatObject(events[3].Body["payload"])["context"] != nil {
		t.Fatalf("global replay: %v, %v", events, err)
	}
	err = s.View(ctx, func(tx *Tx) error {
		page, err := tx.ThreadEvents("a", after, 1)
		if err != nil || len(page) != 1 || compatObject(page[0].Body["payload"])["context"] == nil {
			return fmt.Errorf("split replay: %v, %v", page, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestLegacyUserMessageIsolation(t *testing.T) {
	message := Object{"id": "m", "threadId": "a", "role": "user", "context": Object{"version": 1, "records": []any{}}}
	item := Object{"type": "user_message", "messageId": "m", "threadId": "a"}
	p := Object{"thread": Object{"id": "a"}, "messages": []any{message}, "turnItems": []any{item}, "visibleTurnItems": []any{Object{"visibility": "inherited", "sourceThreadId": "b", "item": item}}}
	out := NormalizeThreadProjection(p)
	row := compatObject(out["visibleTurnItems"].([]any)[0])
	if compatObject(row["item"])["context"] != nil || item["context"] != nil {
		t.Fatal("changed inherited or persisted item")
	}
	for _, field := range []string{"id", "threadId", "role"} {
		original := message[field]
		message[field] = "other"
		if compatObject(NormalizeThreadProjection(p)["turnItems"].([]any)[0])["context"] != nil {
			t.Errorf("recovered despite mismatched %s", field)
		}
		message[field] = original
	}
	item["context"] = Object{"existing": true}
	if got := compatObject(NormalizeThreadProjection(p)["turnItems"].([]any)[0]); compatObject(got["context"])["existing"] != true {
		t.Fatal("overwrote existing context")
	}
}

func checkReplay(t *testing.T, s *Store, after int64, budget int, want bool) {
	t.Helper()
	err := s.View(context.Background(), func(tx *Tx) error {
		got, err := tx.CanReplay(after, budget)
		if err != nil {
			return err
		}
		if got != want {
			t.Errorf("CanReplay(%d,%d)=%v want %v at head %d", after, budget, got, want, tx.Sequence())
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestReplayBudgetBoundariesAndGlobalEvents(t *testing.T) {
	for _, count := range []int{0, 64, 65} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			s := replayFixture(t, count)
			checkReplay(t, s, 0, 64, count <= 64)
			checkReplay(t, s, int64(count), 64, true)
			checkReplay(t, s, int64(count+1), 64, false)
			checkReplay(t, s, -1, 64, false)
			checkReplay(t, s, 0, -1, false)
			checkReplay(t, s, 0, 4097, false)
			if count > 0 {
				checkReplay(t, s, int64(count-1), 0, false)
			}
		})
	}
}

func TestReplayBudgetMissingHistoryDoesNotLookLikeSmallBacklog(t *testing.T) {
	s := replayFixture(t, 65)
	_, err := s.Update(context.Background(), "", nil, func(tx *Tx) (any, error) {
		// Only 64 rows remain, but the client must not skip missing sequence 2.
		_, err := tx.tx.Exec("DELETE FROM events WHERE sequence=2")
		return nil, err
	})
	if err != nil {
		t.Fatal(err)
	}
	checkReplay(t, s, 0, 64, false)
	checkReplay(t, s, 1, 64, false)
	checkReplay(t, s, 2, 64, true)
}

func TestReplayBudgetReadsOnlySequenceKeys(t *testing.T) {
	s := replayFixture(t, 65)
	_, err := s.Update(context.Background(), "", nil, func(tx *Tx) (any, error) {
		// An eligibility check must neither fetch nor JSON-decode event bodies.
		_, err := tx.tx.Exec("UPDATE events SET body='not-json'")
		return nil, err
	})
	if err != nil {
		t.Fatal(err)
	}
	checkReplay(t, s, 0, 64, false)
	checkReplay(t, s, 1, 64, true)
}

func TestPruneEventsBoundedAndReplayBounds(t *testing.T) {
	s := replayFixture(t, 300)
	ctx := context.Background()
	deleted, err := s.PruneEvents(ctx, 256, 20)
	if err != nil {
		t.Fatal(err)
	}
	if deleted != 20 {
		t.Fatalf("expected 20 deleted rows, got %d", deleted)
	}
	var minSeq, maxSeq int64
	if err := s.View(ctx, func(tx *Tx) error {
		if err := tx.tx.QueryRow("SELECT COALESCE(MIN(sequence),0), COALESCE(MAX(sequence),0) FROM events").Scan(&minSeq, &maxSeq); err != nil {
			return err
		}
		if ok, err := tx.CanReplay(20, 4096); err != nil || !ok {
			t.Errorf("CanReplay(20,4096) = %v, %v; want true", ok, err)
		}
		if ok, err := tx.CanReplay(19, 4096); err != nil || ok {
			t.Errorf("CanReplay(19,4096) = %v, %v; want false", ok, err)
		}
		if ok, err := tx.ThreadReplayStats("unrelated-thread-0", 20, 4096, 1<<20); err != nil || !ok {
			t.Errorf("ThreadReplayStats(20) = %v, %v; want true", ok, err)
		}
		if ok, err := tx.ThreadReplayStats("unrelated-thread-0", 19, 4096, 1<<20); err != nil || ok {
			t.Errorf("ThreadReplayStats(19) = %v, %v; want false", ok, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if minSeq != 21 || maxSeq != 300 {
		t.Fatalf("expected minSeq=21 maxSeq=300, got minSeq=%d maxSeq=%d", minSeq, maxSeq)
	}
}

func TestThreadReplayWakeIsolation(t *testing.T) {
	s := replayFixture(t, 0)
	wake, stop := s.SubscribeThread("active")
	defer stop()
	for _, id := range []string{"other", "active"} {
		_, err := s.Update(t.Context(), "", nil, func(tx *Tx) (any, error) {
			if _, err := tx.Emit(id, "domain", Object{}); err != nil {
				return nil, err
			}
			return tx.Emit("other", "domain", Object{})
		})
		if err != nil {
			t.Fatal(err)
		}
		select {
		case <-wake:
			if id != "active" {
				t.Fatal("unrelated write woke thread")
			}
		default:
			if id == "active" {
				t.Fatal("missed commit")
			}
		}
	}
}
