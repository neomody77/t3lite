package supervisor

import (
	"os"
	"testing"
)

func TestPendingTrialBlocksOtherWriters(t *testing.T) {
	base, state, next := stateFixture(t)
	stateOK(t, state.Begin(next))
	for _, acquire := range []func(string) (*os.File, error){LockAdmin, LockStandalone} {
		if lock, err := acquire(base); err == nil {
			lock.Close()
			t.Fatal("allowed writes before recovery")
		}
	}
	stateOK(t, state.Rollback())
	for _, acquire := range []func(string) (*os.File, error){LockAdmin, LockStandalone} {
		lock, err := acquire(base)
		stateOK(t, err)
		stateOK(t, lock.Close())
	}
}
