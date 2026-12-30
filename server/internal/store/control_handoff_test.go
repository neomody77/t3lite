package store

import (
	"errors"
	"testing"
)

func TestControlHandoffRollbackAndUnsafeGuard(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := t.Context()
	_, err = s.Update(ctx, "", nil, func(tx *Tx) (any, error) { return nil, tx.Enqueue("restart", "restart", Object{}) })
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.ClaimEffect(ctx, "restart"); err != nil || !ok {
		t.Fatalf("claim: %v", err)
	}
	if _, err := s.TryDrainForHandoff(ctx); err == nil {
		t.Fatal("allowed restart during handoff")
	}
	_, err = s.Update(ctx, "", nil, func(tx *Tx) (any, error) { return nil, tx.CompleteEffect("restart") })
	if err != nil {
		t.Fatal(err)
	}
	resume, err := s.TryDrainForHandoff(ctx)
	if err != nil {
		t.Fatal(err)
	}
	attempts := 0
	err = s.SettleControl(ctx, func() error {
		attempts++
		_, err := s.Update(ctx, "", nil, func(tx *Tx) (any, error) { return nil, nil })
		if errors.Is(err, errDraining) {
			resume()
		}
		return err
	})
	if attempts != 2 || err != nil {
		t.Fatalf("local settlement not retried on rollback: %d %v", attempts, err)
	}
}

func TestControlHandoffClaimUntilSettlement(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := t.Context()
	_, err = s.Update(ctx, "", nil, func(tx *Tx) (any, error) { return nil, tx.Enqueue("steer", "steer", Object{}) })
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.ClaimEffect(ctx, "steer"); err != nil || !ok {
		t.Fatalf("claim: %v", err)
	}
	_, err = s.Update(ctx, "", nil, func(tx *Tx) (any, error) {
		if err := tx.CompleteEffect("steer"); err != nil {
			return nil, err
		}
		return nil, errors.New("rollback")
	})
	if err == nil {
		t.Fatal("expected rollback")
	}
	if _, err := s.TryDrainForHandoff(ctx); err == nil {
		t.Fatal("premature drain after rollback")
	}
	_, err = s.Update(ctx, "", nil, func(tx *Tx) (any, error) { return nil, tx.CompleteEffect("steer") })
	if err != nil {
		t.Fatal(err)
	}
	resume, err := s.TryDrainForHandoff(ctx)
	if err != nil {
		t.Fatal(err)
	}
	resume()
}
