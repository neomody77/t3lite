package orchestration

import "testing"

func TestSettlementStopsTerminalsOnlyOnNewCommit(t *testing.T) {
	for _, kind := range []string{"thread.settle", "thread.auto-settle"} {
		t.Run(kind, func(t *testing.T) {
			e, ctx := coreEngineFixture(t)
			calls := 0
			e.OnThreadSettled = func(id string) {
				calls++
				if id != "thread" || Obj(coreProjection(t, e)["thread"])["settledOverride"] != "settled" {
					t.Fatal("terminal cleanup did not follow committed settlement")
				}
			}
			if _, err := e.Dispatch(ctx, coreCommand("thread.auto-settle", "invalid-snapshot")); err == nil || calls != 0 {
				t.Fatal("invalid settlement must not stop terminals")
			}
			cmd := coreCommand(kind, "settle")
			if kind == "thread.auto-settle" {
				cmd["snapshotAt"] = Now()
			}
			for range 2 {
				if _, err := e.Dispatch(ctx, cmd); err != nil {
					t.Fatal(err)
				}
			}
			if calls != 1 {
				t.Fatalf("expected one terminal cleanup across replay, got %d", calls)
			}
		})
	}
}
