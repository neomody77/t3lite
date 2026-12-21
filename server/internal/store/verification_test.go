package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
)

func TestRollbackLeavesReceiptAndOutboxRetryable(t *testing.T) {
	for _, reason := range []string{"callback", "result-encoding", "context-cancel"} {
		t.Run(reason, func(t *testing.T) {
			base := filepath.Join(t.TempDir(), "host")
			s, err := Open(base)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close() })
			wake, unsub := s.Subscribe()
			defer unsub()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			command := Object{"type": "create", "value": "retry-me"}
			_, err = s.Update(ctx, "retry", command, func(tx *Tx) (any, error) {
				if err := tx.Put("project", "p", Object{"id": "p"}); err != nil {
					return nil, err
				}
				if _, err := tx.Emit("thread", "domain", Object{"type": "created"}); err != nil {
					return nil, err
				}
				if err := tx.Enqueue("run", "run", Object{"threadId": "thread"}); err != nil {
					return nil, err
				}
				switch reason {
				case "callback":
					return nil, errors.New("reject transaction")
				case "result-encoding":
					return make(chan int), nil
				default:
					cancel()
					return Object{"sequence": tx.Sequence()}, nil
				}
			})
			if err == nil {
				t.Fatal("transaction unexpectedly committed")
			}
			select {
			case <-wake:
				t.Fatal("rollback notified listeners")
			default:
			}
			ctx = context.Background()
			if err := s.View(ctx, func(tx *Tx) error {
				empty, err := tx.IsEmpty()
				if err == nil && !empty {
					return errors.New("rollback left a record, event, receipt, or effect")
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			s, err = Open(base)
			if err != nil {
				t.Fatal(err)
			}
			result, err := s.Update(ctx, "retry", command, func(tx *Tx) (any, error) {
				if err := tx.Put("project", "p", Object{"id": "p"}); err != nil {
					return nil, err
				}
				if err := tx.Enqueue("run", "run", Object{"threadId": "thread"}); err != nil {
					return nil, err
				}
				seq, err := tx.Emit("thread", "domain", Object{"type": "created"})
				return Object{"sequence": seq}, err
			})
			if err != nil {
				t.Fatalf("same command cannot retry after rollback and restart: %v", err)
			}
			if ObjSeq(result) != 1 {
				t.Fatalf("rollback consumed event sequence: %v", result)
			}
			effects, err := s.Effects(ctx)
			if err != nil || len(effects) != 1 || effects[0].ID != "run" || effects[0].Status != "pending" {
				t.Fatalf("retry outbox: %v / %v", effects, err)
			}
		})
	}
}

func TestConcurrentConflictingReceiptsCommitOnePayload(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	var wg sync.WaitGroup
	var calls, success, conflicts atomic.Int32
	errs := make(chan error, 32)
	start := make(chan struct{})
	for i := range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			payload := Object{"value": i % 2}
			_, err := s.Update(ctx, "shared-command", payload, func(tx *Tx) (any, error) {
				calls.Add(1)
				if err := tx.Put("project", "p", payload); err != nil {
					return nil, err
				}
				if err := tx.Enqueue("effect", "run", payload); err != nil {
					return nil, err
				}
				seq, err := tx.Emit("", "shell", payload)
				return Object{"sequence": seq}, err
			})
			switch {
			case err == nil:
				success.Add(1)
			case errors.Is(err, ErrReceiptConflict):
				conflicts.Add(1)
			default:
				errs <- fmt.Errorf("retry %d: %w", i, err)
			}
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if calls.Load() != 1 || success.Load() != 16 || conflicts.Load() != 16 {
		t.Fatalf("calls=%d success=%d conflicts=%d", calls.Load(), success.Load(), conflicts.Load())
	}
	events, err := s.Events(ctx, 0, "", 100)
	if err != nil || len(events) != 1 {
		t.Fatalf("committed events: %v / %v", events, err)
	}
	effects, err := s.Effects(ctx)
	if err != nil || len(effects) != 1 {
		t.Fatalf("committed effects: %v / %v", effects, err)
	}
	var claims atomic.Int32
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			claimed, err := s.ClaimEffect(ctx, "effect")
			if err != nil {
				t.Error(err)
			}
			if claimed {
				claims.Add(1)
			}
		}()
	}
	wg.Wait()
	if claims.Load() != 1 {
		t.Fatalf("effect claimed %d times", claims.Load())
	}
	if _, err := s.Update(ctx, "", nil, func(tx *Tx) (any, error) { return nil, tx.CompleteEffect("effect") }); err != nil {
		t.Fatal(err)
	}
	effects, err = s.Effects(ctx)
	if err != nil || len(effects) != 0 {
		t.Fatalf("completed effect still pending: %v / %v", effects, err)
	}
}
