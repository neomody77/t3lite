package store

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
)

func TestDrainChecksAllRunsRequestsAndEffectsBeforeFreezingWrites(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := t.Context()
	update := func(fn func(*Tx) error) {
		t.Helper()
		if _, err := s.Update(ctx, "", nil, func(tx *Tx) (any, error) { return nil, fn(tx) }); err != nil {
			t.Fatal(err)
		}
	}
	refuse := func(reason string) {
		t.Helper()
		if _, err := s.TryDrain(ctx); err == nil {
			t.Fatalf("drained with %s", reason)
		}
	}
	for _, status := range []string{"queued", "preparing", "starting", "running", "waiting"} {
		update(func(tx *Tx) error {
			return tx.Put("thread", "a", Object{"runs": []Object{{"status": status, "queueHeld": true}, {"status": "completed"}}})
		})
		refuse(status)
	}
	update(func(tx *Tx) error {
		return tx.Put("thread", "a", Object{"runtimeRequests": []Object{{"kind": "approval", "status": "pending"}}})
	})
	refuse("pending approval")
	update(func(tx *Tx) error {
		refuse("open transaction")
		if err := tx.Put("thread", "a", Object{"runs": []Object{{"status": "completed"}}}); err != nil {
			return err
		}
		return tx.Enqueue("timer", "limit-resume", Object{})
	})
	refuse("pending effect")
	if claimed, err := s.ClaimEffect(ctx, "timer"); err != nil || !claimed {
		t.Fatalf("claim after failed drain: %t %v", claimed, err)
	}
	refuse("working effect")
	update(func(tx *Tx) error { return tx.CompleteEffect("timer") })
	resume, err := s.TryDrain(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.ClaimEffect(ctx, "timer"); !errors.Is(err, errDraining) {
		t.Fatalf("stale claim: %v", err)
	}
	if _, err = s.Update(ctx, "", nil, func(tx *Tx) (any, error) { return nil, tx.Enqueue("new", "run", Object{}) }); !errors.Is(err, errDraining) {
		t.Fatalf("late write: %v", err)
	}
	resume()
	update(func(tx *Tx) error { return tx.Enqueue("new", "run", Object{}) })
}

func TestAtomicReceiptAndRestart(t *testing.T) {
	ctx := context.Background()
	base := filepath.Join(t.TempDir(), "host")
	s, err := Open(base)
	if err != nil {
		t.Fatal(err)
	}
	command := Object{"type": "create", "id": "project-one"}
	calls := 0
	mutate := func(tx *Tx) (any, error) {
		calls++
		if err := tx.Put("project", "project-one", Object{"id": "project-one"}); err != nil {
			return nil, err
		}
		seq, err := tx.Emit("", "shell", Object{"kind": "project.updated"})
		if err != nil {
			return nil, err
		}
		return Object{"sequence": seq}, nil
	}
	first, err := s.Update(ctx, "command-one", command, mutate)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Update(ctx, "command-one", command, mutate); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("receipt repeated mutation %d times", calls)
	}
	if _, err = s.Update(ctx, "command-one", Object{"type": "delete"}, mutate); !errors.Is(err, ErrReceiptConflict) {
		t.Fatalf("changed payload reused receipt: %v", err)
	}
	_, err = s.Update(ctx, "command-rollback", Object{}, func(tx *Tx) (any, error) {
		if err := tx.Put("project", "rolled-back", Object{"id": "rolled-back"}); err != nil {
			return nil, err
		}
		_, _ = tx.Emit("", "shell", Object{"kind": "invalid"})
		return nil, errors.New("reject")
	})
	if err == nil {
		t.Fatal("expected rejection")
	}
	if err = s.View(ctx, func(tx *Tx) error {
		if _, err := tx.Get("project", "rolled-back"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("rolled-back projection survived: %v", err)
		}
		if tx.Sequence() != 1 {
			t.Fatalf("rolled-back event survived: %d", tx.Sequence())
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(base)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	value, err := s.Update(ctx, "command-one", command, mutate)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatal("receipt was lost on restart")
	}
	if ObjSeq(first) != ObjSeq(value) {
		t.Fatalf("receipt changed after restart: %v / %v", first, value)
	}
	events, err := s.Events(ctx, 0, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Sequence != 1 {
		t.Fatalf("events after restart: %v", events)
	}
}
func ObjSeq(v any) int64 {
	switch x := v.(map[string]any)["sequence"].(type) {
	case int64:
		return x
	case float64:
		return int64(x)
	}
	return -1
}
func TestConcurrentRetriesCommitOnce(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	wake, unsub := s.Subscribe()
	defer unsub()
	var wg sync.WaitGroup
	errCh := make(chan error, 24)
	calls := 0
	for range 24 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.Update(ctx, "same", Object{"value": 1}, func(tx *Tx) (any, error) {
				calls++
				if err := tx.Put("project", "one", Object{"id": "one"}); err != nil {
					return nil, err
				}
				seq, err := tx.Emit("", "shell", Object{"kind": "created"})
				return Object{"sequence": seq}, err
			})
			errCh <- err
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		if err != nil {
			t.Fatal(err)
		}
	}
	if calls != 1 {
		t.Fatalf("%d commits", calls)
	}
	select {
	case <-wake:
	default:
		t.Fatal("committed event did not wake subscriber")
	}
	events, err := s.Events(ctx, 0, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 {
		t.Fatalf("duplicate events: %d", len(events))
	}
}
