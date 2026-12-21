package orchestration

import (
	"context"
	"testing"
	"time"

	"t3lite.local/server/internal/store"
)

func TestLegacyStopIsRecoveredBeforeQueueAdmission(t *testing.T) {
	e, ctx := coreEngineFixture(t)
	coreSend(t, e, ctx, "pending", "must stay paused", false)
	_, err := e.Store.Update(ctx, "", nil, func(tx *store.Tx) (any, error) {
		return nil, tx.Enqueue("old-stop", "cancel", Object{"threadId": "thread"})
	})
	if err != nil {
		t.Fatal(err)
	}
	e.Runner = func(context.Context, RunRequest, func(RunEvent) error) error {
		t.Error("old stop admitted work")
		return nil
	}
	if err = e.Start(ctx); err != nil {
		t.Fatal(err)
	}
	p := coreProjection(t, e)
	r := find(p, "runs", coreRunID(1))
	if r["status"] != "queued" || r["queueHeld"] != true || ShellThread(p)["status"] != "idle" {
		t.Fatal("old stop did not preserve the queue as idle")
	}
}

func TestShellSeparatesActiveAndQueuedRuns(t *testing.T) {
	p := Object{"thread": Object{}, "runs": []any{
		Object{"id": "a", "ordinal": 1, "status": "running"},
		Object{"id": "b", "ordinal": 2, "status": "queued", "queueHeld": true},
	}}
	s := ShellThread(p)
	if s["latestRunId"] != "a" || s["activeRunId"] != "a" {
		t.Fatal("held queue masked the active run")
	}
	Obj(Arr(p["runs"])[0])["status"] = "waiting"
	s = ShellThread(p)
	if s["activityRunStatus"] != "waiting" || s["activeRunId"] != nil {
		t.Fatal("waiting run misreported as interruptible")
	}
}

func TestDeleteStopsRunAndRetiresQueue(t *testing.T) {
	started, stopped := make(chan struct{}), make(chan struct{})
	e, ctx := fixtureEngine(t, func(ctx context.Context, r RunRequest, emit func(RunEvent) error) error {
		if r.Prompt != "first" {
			t.Error("deleted thread started queued work")
			return nil
		}
		close(started)
		<-ctx.Done()
		defer close(stopped)
		if err := emit(RunEvent{Type: "text.delta", Data: Object{"delta": "late"}}); err == nil {
			t.Error("accepted late output")
		}
		return ctx.Err()
	})
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	coreSend(t, e, ctx, "a", "first", false)
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	coreSend(t, e, ctx, "b", "second", false)
	cmd := coreCommand("thread.delete", "delete")
	for range 2 {
		if _, err := e.Dispatch(ctx, cmd); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case <-stopped:
	case <-ctx.Done():
		t.Fatal("provider did not stop")
	}
	p := coreProjection(t, e)
	if Obj(p["thread"])["deletedAt"] == nil || find(p, "runs", coreRunID(1))["status"] != "cancelled" || find(p, "runs", coreRunID(2))["status"] != "cancelled" {
		t.Fatal("deletion did not settle outstanding work")
	}
	if effects, err := e.Store.Effects(ctx); err != nil || len(effects) != 0 {
		t.Fatalf("orphan effects: %v %v", effects, err)
	}
}

func TestManualSettleRejectsBusyAndStale(t *testing.T) {
	e, ctx := coreEngineFixture(t)
	callbacks := 0
	e.OnThreadSettled = func(string) { callbacks++ }
	coreSend(t, e, ctx, "a", "first", true)
	before := coreProjection(t, e)["updatedAt"]
	skip := coreCommand("thread.delete", "skip")
	skip["onlyIfUnused"] = true
	if _, err := e.Dispatch(ctx, skip); err != nil || coreProjection(t, e)["updatedAt"] != before {
		t.Fatal("conditional delete changed nonempty thread")
	}
	if _, err := e.Dispatch(ctx, coreCommand("thread.settle", "busy")); err == nil || callbacks != 0 {
		t.Fatal("settlement allowed with queued user work")
	}
	cancel := coreCommand("queued-run.cancel", "cancel")
	cancel["runId"] = coreRunID(1)
	if _, err := e.Dispatch(ctx, cancel); err != nil {
		t.Fatal(err)
	}
	stale := coreCommand("thread.settle", "stale")
	stale["expectedLatestRunId"] = "stale"
	if _, err := e.Dispatch(ctx, stale); err == nil || callbacks != 0 {
		t.Fatal("stale settlement stopped terminal")
	}
	if _, err := e.Dispatch(ctx, coreCommand("thread.pin", "pin")); err != nil {
		t.Fatal(err)
	}
	settle := coreCommand("thread.settle", "valid")
	settle["settledAt"] = "2026-03-04T00:00:00Z"
	if _, err := e.Dispatch(ctx, settle); err != nil {
		t.Fatal(err)
	}
	thread := Obj(coreProjection(t, e)["thread"])
	if thread["pinnedAt"] != nil || thread["settledAt"] != settle["settledAt"] || callbacks != 1 {
		t.Fatal("manual settlement failed to reset state")
	}
	undo := coreCommand("thread.unsettle", "undo")
	undo["restoreUnsettledAt"] = nil
	if _, err := e.Dispatch(ctx, undo); err != nil || Obj(coreProjection(t, e)["thread"])["unsettledAt"] != nil {
		t.Fatal("undo lost explicit null anchor")
	}
}

func TestPinnedSnoozedAndArchivedTransitions(t *testing.T) {
	e, ctx := coreEngineFixture(t)
	apply := func(cmd Object) Object {
		t.Helper()
		if _, err := e.Dispatch(ctx, cmd); err != nil {
			t.Fatal(err)
		}
		return Obj(coreProjection(t, e)["thread"])
	}
	reject := func(cmd Object) {
		t.Helper()
		if _, err := e.Dispatch(ctx, cmd); err == nil {
			t.Fatalf("accepted %s", cmd["type"])
		}
	}
	snooze := coreCommand("thread.snooze", "past")
	snooze["snoozedUntil"] = "2020-01-01T00:00:00Z"
	reject(snooze)
	snooze["commandId"] = "future"
	snooze["snoozedUntil"] = time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)
	apply(snooze)
	reject(coreCommand("thread.pin.reorder", "unpin-sort"))
	first := apply(coreCommand("thread.pin", "pin1"))
	again := apply(coreCommand("thread.pin", "pin2"))
	if first["snoozedUntil"] != nil || first["lastSnoozeWakeAt"] == nil || first["pinnedAt"] != again["pinnedAt"] || first["updatedAt"] != again["updatedAt"] {
		t.Fatal("pin did not wake exactly once")
	}
	reject(coreCommand("thread.active.reorder", "bad-reorder"))
	apply(coreCommand("thread.archive", "archive"))
	reject(coreCommand("thread.archive", "duplicate"))
	reject(coreCommand("thread.unsettle", "unsettle"))
	reject(sendCommand("send", "blocked"))
	apply(coreCommand("thread.unarchive", "restore"))
	reject(coreCommand("thread.unarchive", "duplicate-restore"))
}
