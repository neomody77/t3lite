package orchestration

import (
	"bytes"
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestDelegatedTaskAsyncLifecycleAndAutoWake(t *testing.T) {
	childStarted := make(chan string, 2)
	releaseChild := make(chan struct{})
	wakeReceived := make(chan string, 2)

	e, root := fixtureEngine(t, func(ctx context.Context, req RunRequest, emit func(RunEvent) error) error {
		if req.ThreadID != "thread" {
			childStarted <- req.ThreadID
			select {
			case <-releaseChild:
			case <-ctx.Done():
				return ctx.Err()
			}
			_ = emit(RunEvent{Type: "text.delta", Data: Object{"delta": "Child finished cleanly"}})
			return nil
		}
		if strings.Contains(req.Prompt, "Subagent task") {
			wakeReceived <- req.Prompt
			_ = emit(RunEvent{Type: "text.delta", Data: Object{"delta": "Parent acknowledged wake"}})
			return nil
		}
		_ = emit(RunEvent{Type: "text.delta", Data: Object{"delta": "Delegating work"}})
		return nil
	})
	ctx, cancel := context.WithTimeout(root, 10*time.Second)
	defer cancel()
	wake, unsub := e.Store.Subscribe()
	defer unsub()

	coreSend(t, e, ctx, "m1", "start parent", false)
	waitProjection(t, ctx, e, wake, func(p Object) bool {
		return find(p, "runs", coreRunID(1))["status"] == "completed"
	})

	status, err := e.RequestDelegatedTask(ctx, Object{
		"parentThreadId": "thread",
		"task":           "Audit routes",
		"title":          "Route audit",
		"role":           "research",
		"wakePolicy":     "on_complete",
	})
	if err != nil {
		t.Fatal(err)
	}
	taskID := Text(status["taskId"])
	childThreadID := Text(status["childThreadId"])
	if taskID == "" || childThreadID == "" || status["next"] == nil {
		t.Fatalf("unexpected delegated status: %#v", status)
	}

	select {
	case got := <-childStarted:
		if got != childThreadID {
			t.Fatalf("unexpected child thread started: %s", got)
		}
	case <-ctx.Done():
		t.Fatal("child thread did not start")
	}

	// Verify lineage and family discovery.
	family, err := e.Family(ctx, "thread")
	if err != nil {
		t.Fatal(err)
	}
	familyThreads, _ := family["threads"].([]Object)
	if len(familyThreads) != 2 {
		t.Fatalf("expected 2 threads in family, got %#v", family["threads"])
	}

	parentRunningProj := coreProjection(t, e)
	childRunningRaw, err := e.GetThread(ctx, childThreadID)
	if err != nil {
		t.Fatal(err)
	}
	childRunningProj := Obj(childRunningRaw["projection"])

	// Verify parent shell reports pending background subagent while parent is settled.
	parentShell, err := e.ThreadShell(ctx, "thread")
	if err != nil {
		t.Fatal(err)
	}
	tasks := Arr(parentShell["pendingBackgroundTasks"])
	if len(tasks) != 1 || Text(Obj(tasks[0])["kind"]) != "subagent" || Text(Obj(tasks[0])["childThreadId"]) != childThreadID {
		t.Fatalf("expected pending delegated subagent on parent shell, got %#v", tasks)
	}

	close(releaseChild)

	// Wait for automatic completion wake turn on parent.
	select {
	case prompt := <-wakeReceived:
		if !strings.Contains(prompt, "Route audit") || !strings.Contains(prompt, "Child finished cleanly") {
			t.Fatalf("unexpected wake prompt: %q", prompt)
		}
	case <-ctx.Done():
		t.Fatal("parent was not automatically woken on child completion")
	}

	finalStatus, err := e.GetDelegatedTaskStatus(ctx, "thread", taskID)
	if err != nil {
		t.Fatal(err)
	}
	if finalStatus["status"] != "completed" || finalStatus["summary"] != "Child finished cleanly" || finalStatus["workState"] != "result_available" {
		t.Fatalf("unexpected final status: %#v", finalStatus)
	}
	parentProj := coreProjection(t, e)
	if len(Arr(parentProj["subagents"])) != 1 {
		t.Fatalf("expected 1 delegated subagent on parent, got %d", len(Arr(parentProj["subagents"])))
	}
	if Obj(Arr(parentProj["subagents"])[0])["origin"] != "app_owned" {
		t.Fatalf("expected origin=app_owned, got %#v", Obj(Arr(parentProj["subagents"])[0])["origin"])
	}
	childDoneRaw, err := e.GetThread(ctx, childThreadID)
	if err != nil {
		t.Fatal(err)
	}
	childDoneProj := Obj(childDoneRaw["projection"])
	childShell, err := e.ThreadShell(ctx, childThreadID)
	if err != nil {
		t.Fatal(err)
	}
	oracleData, err := json.Marshal(Object{
		"projections": Object{
			"parentRunning": ProjectThreadProjectionForWire(parentRunningProj),
			"parentDone":    ProjectThreadProjectionForWire(parentProj),
			"childRunning":  ProjectThreadProjectionForWire(childRunningProj),
			"childDone":     ProjectThreadProjectionForWire(childDoneProj),
		},
		"shells": Object{
			"parentRunning": parentShell,
			"childDone":     childShell,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("node", "../../server/internal/orchestration/testdata/delegated-oracle.mjs")
	cmd.Dir = "../../../clients/web"
	cmd.Stdin = bytes.NewReader(oracleData)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("delegated wire contract validation failed: %v\n%.2200s", err, output)
	}
}

func TestDelegatedTaskCancelAndDepthLimit(t *testing.T) {
	started := make(chan string, 4)
	e, root := fixtureEngine(t, func(ctx context.Context, req RunRequest, emit func(RunEvent) error) error {
		started <- req.ThreadID
		<-ctx.Done()
		return ctx.Err()
	})
	ctx, cancel := context.WithTimeout(root, 10*time.Second)
	defer cancel()

	// Cancel a running delegated child.
	res, err := e.RequestDelegatedTask(ctx, Object{
		"parentThreadId": "thread",
		"task":           "Long task",
		"title":          "Long",
	})
	if err != nil {
		t.Fatal(err)
	}
	taskID := Text(res["taskId"])
	childID := Text(res["childThreadId"])
	select {
	case got := <-started:
		if got != childID {
			t.Fatalf("unexpected started thread %s", got)
		}
	case <-ctx.Done():
		t.Fatal("child never started")
	}
	cancelled, err := e.CancelDelegatedTask(ctx, "thread", taskID, "user cancelled")
	if err != nil {
		t.Fatal(err)
	}
	if cancelled["status"] != "cancel_requested" && cancelled["status"] != "cancelled" {
		t.Fatalf("unexpected cancel status: %#v", cancelled)
	}

	// Verify max delegation depth enforcement (depth 0 -> 1 -> 2 -> 3 allowed, 3 -> 4 rejected).
	d1, err := e.RequestDelegatedTask(ctx, Object{"parentThreadId": "thread", "task": "d1"})
	if err != nil {
		t.Fatalf("depth 1 rejected: %v", err)
	}
	d2, err := e.RequestDelegatedTask(ctx, Object{"parentThreadId": Text(d1["childThreadId"]), "task": "d2"})
	if err != nil {
		t.Fatalf("depth 2 rejected: %v", err)
	}
	d3, err := e.RequestDelegatedTask(ctx, Object{"parentThreadId": Text(d2["childThreadId"]), "task": "d3"})
	if err != nil {
		t.Fatalf("depth 3 rejected: %v", err)
	}
	if _, err := e.RequestDelegatedTask(ctx, Object{"parentThreadId": Text(d3["childThreadId"]), "task": "d4"}); err == nil {
		t.Fatal("expected depth 4 delegation to fail")
	}
}
