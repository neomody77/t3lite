package orchestration

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestNativeChildrenStopOnlyAddressedChild(t *testing.T) {
	stopped := make(chan string, 3)
	finish := make(chan struct{})
	e, root := fixtureEngine(t, func(ctx context.Context, req RunRequest, emit func(RunEvent) error) error {
		for _, ev := range []RunEvent{
			{Type: "turn.started", Data: Object{"nativeTurnId": "turn"}},
			{Type: "subagent.started", Data: Object{"id": "private-first", "driver": "claudeAgent", "prompt": "first task", "title": "one", "background": true}},
			{Type: "subagent.started", Data: Object{"id": "private-second", "driver": "claudeAgent", "title": "two"}},
			{Type: "subagent.progress", Data: Object{"id": "private-first", "progress": "Read", "canStop": true}},
			{Type: "subagent.progress", Data: Object{"id": "private-first", "progress": "Bash"}},
		} {
			if err := emit(ev); err != nil {
				return err
			}
		}
		select {
		case <-finish:
		case <-ctx.Done():
			return ctx.Err()
		}
		for _, ev := range []RunEvent{
			{Type: "subagent.completed", Data: Object{"id": "private-first", "status": "cancelled"}},
			{Type: "subagent.progress", Data: Object{"id": "private-first", "progress": "must not reopen"}},
			{Type: "subagent.completed", Data: Object{"id": "private-second", "status": "completed", "result": "second result"}},
			{Type: "subagent.completed", Data: Object{"id": "private-second", "status": "failed"}},
			{Type: "text.delta", Data: Object{"delta": "parent result"}},
		} {
			if err := emit(ev); err != nil {
				return err
			}
		}
		return nil
	})
	e.StopSubagent = func(ctx context.Context, rid, id string) error {
		if rid != coreRunID(1) {
			return errors.New("unexpected run")
		}
		stopped <- id
		return nil
	}
	ctx, cancel := context.WithTimeout(root, 5*time.Second)
	defer cancel()
	wake, unsub := e.Store.Subscribe()
	defer unsub()
	coreSend(t, e, ctx, "main", "run", false)
	p := waitProjection(t, ctx, e, wake, func(p Object) bool {
		a := Arr(p["subagents"])
		return len(a) == 2 && Obj(a[0])["progress"] == "Read\nBash"
	})
	a := Arr(p["subagents"])
	one, two := Text(Obj(a[0])["id"]), Text(Obj(a[1])["id"])
	if one == two || one == "" || two == "" {
		t.Fatal("missing child identity")
	}
	encoded, _ := json.Marshal(p)
	if strings.Contains(string(encoded), "private-") {
		t.Fatal("provider handle leaked")
	}
	item := find(p, "turnItems", "item:"+one)
	if item["canStop"] != true || item["background"] != true || item["prompt"] != "first task" || item["progress"] != "Read\nBash" {
		t.Fatal("missing child detail")
	}
	stop := func(cmd, rid, id string) error {
		_, err := e.Dispatch(ctx, Object{"type": "subagent.stop", "commandId": cmd, "runId": rid, "threadId": "thread", "subagentId": id})
		return err
	}
	if stop("wrong", "other", one) == nil || stop("unsupported", coreRunID(1), two) == nil {
		t.Fatal("invalid stop accepted")
	}
	for range 2 {
		if err := stop("stop", coreRunID(1), one); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case got := <-stopped:
		if got != "private-first" {
			t.Fatal("wrong target")
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if stop("duplicate", coreRunID(1), one) == nil {
		t.Fatal("duplicate stop accepted")
	}
	p = coreProjection(t, e)
	if activeCoreRun(p) == nil || find(p, "subagents", two)["status"] != "running" {
		t.Fatal("stopping child stopped parent or sibling")
	}
	close(finish)
	p = waitProjection(t, ctx, e, wake, func(p Object) bool { return find(p, "runs", coreRunID(1))["status"] == "completed" })
	if len(stopped) != 0 || stop("late", coreRunID(1), one) == nil {
		t.Fatal("stale or repeated stop")
	}
	for id, want := range map[string]string{one: "cancelled", two: "completed"} {
		if find(p, "subagents", id)["status"] != want || find(p, "nodes", id)["status"] != want || find(p, "turnItems", "item:"+id)["status"] != want {
			t.Fatalf("inconsistent terminal state: %s", want)
		}
	}
	if find(p, "subagents", two)["result"] != "second result" || len(Arr(p["messages"])) != 2 || Obj(Arr(p["messages"])[1])["text"] != "parent result" {
		t.Fatal("child output corrupted parent")
	}
}

func TestOrphanChildInterruptedAndUnconfirmedStop(t *testing.T) {
	finish := make(chan struct{})
	e, root := fixtureEngine(t, func(ctx context.Context, _ RunRequest, emit func(RunEvent) error) error {
		if err := emit(RunEvent{Type: "subagent.started", Data: Object{"driver": "claudeAgent", "id": "child", "canStop": true}}); err != nil {
			return err
		}
		select {
		case <-finish:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	e.StopSubagent = func(context.Context, string, string) error { return errors.New("private-error") }
	ctx, cancel := context.WithTimeout(root, 5*time.Second)
	defer cancel()
	wake, unsub := e.Store.Subscribe()
	defer unsub()
	coreSend(t, e, ctx, "m", "run", false)
	p := waitProjection(t, ctx, e, wake, func(p Object) bool { return len(Arr(p["subagents"])) == 1 })
	id := Text(Obj(Arr(p["subagents"])[0])["id"])
	if _, err := e.Dispatch(ctx, Object{"type": "subagent.stop", "commandId": "stop", "runId": coreRunID(1), "threadId": "thread", "subagentId": id}); err != nil {
		t.Fatal(err)
	}
	p = waitProjection(t, ctx, e, wake, func(p Object) bool {
		return strings.Contains(Text(find(p, "subagents", id)["progress"]), "not be confirmed")
	})
	if find(p, "subagents", id)["canStop"] != true || strings.Contains(Text(find(p, "subagents", id)["progress"]), "private-error") {
		t.Fatal("bad failed stop state")
	}
	close(finish)
	p = waitProjection(t, ctx, e, wake, func(p Object) bool { return find(p, "runs", coreRunID(1))["status"] == "completed" })
	if find(p, "subagents", id)["status"] != "interrupted" || find(p, "turnItems", "item:"+id)["canStop"] != nil {
		t.Fatal("orphan reported as successful or stoppable")
	}
}

func TestAntigravityNativeSubagentAcceptedAndNotStoppable(t *testing.T) {
	e, root := fixtureEngine(t, func(ctx context.Context, _ RunRequest, emit func(RunEvent) error) error {
		for _, ev := range []RunEvent{
			{Type: "subagent.started", Data: Object{"driver": "antigravity", "id": "ag-child", "title": "Researcher", "prompt": "Check ACP", "canStop": true, "background": true}},
			{Type: "subagent.progress", Data: Object{"driver": "antigravity", "id": "ag-child", "progress": "Reading files"}},
			{Type: "subagent.completed", Data: Object{"driver": "antigravity", "id": "ag-child", "status": "completed", "result": "All clear"}},
		} {
			if err := emit(ev); err != nil {
				return err
			}
		}
		return nil
	})
	ctx, cancel := context.WithTimeout(root, 5*time.Second)
	defer cancel()
	wake, unsub := e.Store.Subscribe()
	defer unsub()
	coreSend(t, e, ctx, "m", "run", false)
	p := waitProjection(t, ctx, e, wake, func(p Object) bool {
		return find(p, "runs", coreRunID(1))["status"] == "completed"
	})
	subs := Arr(p["subagents"])
	if len(subs) != 1 {
		t.Fatalf("expected 1 antigravity subagent, got %d", len(subs))
	}
	sub := Obj(subs[0])
	if sub["driver"] != "antigravity" || sub["title"] != "Researcher" || sub["status"] != "completed" || sub["result"] != "All clear" || sub["canStop"] != nil {
		t.Fatalf("unexpected antigravity subagent: %#v", sub)
	}
	wire := ProjectThreadProjectionForWire(p)
	if len(Arr(wire["subagents"])) != 1 {
		t.Fatalf("antigravity subagent dropped from wire projection")
	}
}
