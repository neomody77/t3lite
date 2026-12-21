package orchestration

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os/exec"
	"testing"

	"t3lite.local/server/internal/store"
)

func TestNativeActivityPreviewBoundary(t *testing.T) {
	child := Object{}
	preview := Object{"command": "example --check", "exitCode": float64(0), "output": string(bytes.Repeat([]byte("界"), 900)), "metadata": "private", "filePath": Object{"raw": "private"}}
	for _, step := range []Object{
		{"kind": "progress", "label": "Read", "status": "info", "detail": preview, "callOrdinal": 1},
		{"kind": "tool", "label": "Read", "status": "running", "detail": preview},
		{"kind": "tool", "label": "Bash", "status": "completed", "detail": preview, "callOrdinal": 2},
	} {
		appendChildStep(child, step)
	}
	steps := Arr(child["activitySteps"])
	if len(steps) != 3 || Obj(steps[0])["detail"] != nil || Obj(steps[1])["detail"] != nil {
		t.Fatal("detail attached to uncorrelated activity")
	}
	d := Obj(Obj(steps[2])["detail"])
	if len(d) != 4 || d["truncated"] != true || d["exitCode"] != 0 || d["command"] != "example --check" || len(Text(d["output"]))+len(Text(d["command"])) > 2048 || Text(d["output"]) == "" {
		t.Fatal("invalid display preview")
	}
}

func TestNativeActivityTail(t *testing.T) {
	child := Object{}
	for _, bad := range []Object{
		{"kind": "unknown", "label": "Read", "status": "running"},
		{"kind": "tool", "label": "  ", "status": "failed"},
		{"kind": "tool", "label": "Read", "status": "unknown"},
	} {
		appendChildStep(child, bad)
	}
	if child["activitySteps"] != nil {
		t.Fatal("invalid steps must not create a timeline")
	}
	for i := 1; i <= maxChildSteps+3; i++ {
		appendChildStep(child, Object{"kind": "progress", "status": "info", "label": fmt.Sprintf("step %d", i), "raw": "private"})
		encoded, err := json.Marshal(child)
		if err != nil || bytes.Contains(encoded, []byte("private")) {
			t.Fatal("invalid activity serialization")
		}
		if err := json.Unmarshal(encoded, &child); err != nil {
			t.Fatal(err)
		}
	}
	steps := Arr(child["activitySteps"])
	if len(steps) != maxChildSteps || integer(Obj(steps[0])["seq"]) != 4 || integer(Obj(steps[len(steps)-1])["seq"]) != maxChildSteps+3 {
		t.Fatal("activity sequence lost across persisted updates")
	}
}

func TestNativeSubagentWireCodec(t *testing.T) {
	e, ctx := searchFixture(t)
	options := BoundedThreadOptions{CompactTurnItems: true, CompactIds: true, DedupeBodies: true, DeferWork: true}
	snapshot := func(bounded bool, opts BoundedThreadOptions) Object {
		t.Helper()
		item, _, err := e.GetThreadStreamSnapshot(ctx, "thread", bounded, opts)
		if err != nil {
			t.Fatal(err)
		}
		return item
	}
	initial := snapshot(false, BoundedThreadOptions{})
	write := func(completed bool) {
		t.Helper()
		_, err := e.Store.Update(ctx, ID(), Object{}, func(tx *store.Tx) (any, error) {
			p, err := tx.Get("thread", "thread")
			if err != nil {
				return nil, err
			}
			run := Object{"threadId": "thread", "id": "run", "rootNodeId": "root", "providerInstanceId": "claudeAgent", "status": "running"}
			event := RunEvent{Type: "subagent.started", Data: Object{"driver": "claudeAgent", "title": "Inspect", "prompt": "Read the sample", "progress": "Reading", "canStop": true, "background": true}}
			if completed {
				event = RunEvent{Type: "subagent.completed", Data: Object{"status": "completed", "result": "Sample valid"}}
			}
			status := "running"
			if completed {
				status = "completed"
			}
			detail := Object{"filePath": "sample.txt", "offset": 0, "limit": 5, "raw": "not-for-display"}
			if status == "completed" {
				detail = Object{"output": "sample preview", "truncated": true}
			}
			event.Data["step"] = Object{"kind": "tool", "label": "Read", "status": status, "callOrdinal": 1, "args": "not-for-display", "detail": detail}
			if err := recordNativeChild(tx, p, run, event, "native", true); err != nil {
				return nil, err
			}
			return nil, persist(tx, p)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	write(false)
	running := snapshot(true, options)
	write(true)
	full := snapshot(false, BoundedThreadOptions{})
	bounded := snapshot(true, options)
	events, err := e.Store.Events(ctx, initial["snapshotSequence"].(int64), "thread", 100)
	if err != nil {
		t.Fatal(err)
	}
	stream, _ := CoalesceThreadReplayEvents(events)
	_, err = e.Store.Update(ctx, ID(), Object{}, func(tx *store.Tx) (any, error) {
		p, err := tx.Get("thread", "thread")
		if err != nil {
			return nil, err
		}
		for i := range DefaultMaxItems {
			item := newItem(p, fmt.Sprintf("reason-%d", i), "thread", "run", "root", "reasoning")
			item["text"], item["streaming"] = "sample", false
			upsert(p, "turnItems", item)
		}
		RebuildVisibleTurnItems(p)
		return nil, persist(tx, p)
	})
	if err != nil {
		t.Fatal(err)
	}
	retainedWindow := snapshot(true, options)
	if len(Arr(Obj(retainedWindow["projection"])["subagents"])) != 1 {
		t.Fatalf("expected bounded snapshot to retain completed older native subagent within budget, got %d", len(Arr(Obj(retainedWindow["projection"])["subagents"])))
	}
	prevBudget := MaxRetainedOlderSubagentBytes
	MaxRetainedOlderSubagentBytes = 0
	defer func() { MaxRetainedOlderSubagentBytes = prevBudget }()
	window := snapshot(true, options)
	cursor := Text(window["historyCursor"])
	page, err := e.GetThreadHistoryPage(ctx, "thread", ThreadHistoryOptions{Cursor: cursor, View: "activity", CompactIds: true})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(Object{"initial": initial, "running": running, "full": full, "bounded": bounded, "stream": stream, "page": page, "window": window})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("node", "../../server/internal/orchestration/testdata/subagent-oracle.mjs")
	cmd.Dir = "../../../clients/web"
	cmd.Stdin = bytes.NewReader(data)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("native subagent codec: %v\n%.2200s", err, output)
	}
}

func TestNativeSubagentBodiesStayLocal(t *testing.T) {
	local := Object{"type": "subagent", "id": "b:c", "threadId": "a", "origin": "provider_native", "subagentId": "same", "runId": "current", "prompt": "local", "result": "answer", "progress": "reading", "childThreadId": nil}
	inherited := shallowCloneObject(local)
	inherited["threadId"], inherited["id"], inherited["prompt"] = "a:b", "c", "parent"
	task := shallowCloneObject(local)
	task["id"], task["runId"] = "same", "earlier"
	p := Object{"thread": Object{"id": "a"}, "subagents": []any{task}, "turnItems": []any{local}, "visibleTurnItems": []any{Object{"visibility": "inherited", "sourceThreadId": "a:b", "item": inherited}}}
	wire := DedupeSnapshotBodies(ProjectThreadProjectionForWire(p))
	if item := Obj(Arr(wire["turnItems"])[0]); item["prompt"] != "local" || item["result"] != "answer" || item["progress"] != "reading" {
		t.Fatal("card reused another run's body")
	}
	if item := Obj(Obj(Arr(wire["visibleTurnItems"])[0])["item"]); item["prompt"] != "parent" {
		t.Fatal("inherited card reused local task body")
	}
}

func TestBuildBoundedThreadProjectionRetainsNewestOlderNativeSubagentsWithinBudget(t *testing.T) {
	e, ctx := searchFixture(t)
	_, err := e.Store.Update(ctx, ID(), Object{}, func(tx *store.Tx) (any, error) {
		p, err := tx.Get("thread", "thread")
		if err != nil {
			return nil, err
		}
		run := Object{"threadId": "thread", "id": "run", "rootNodeId": "root", "providerInstanceId": "claudeAgent", "status": "running"}
		for _, id := range []string{"old-1", "old-2"} {
			start := RunEvent{Type: "subagent.started", Data: Object{"driver": "claudeAgent", "title": id, "prompt": "prompt-" + id}}
			if err := recordNativeChild(tx, p, run, start, id, false); err != nil {
				return nil, err
			}
			done := RunEvent{Type: "subagent.completed", Data: Object{"status": "completed", "result": "result-" + id}}
			if err := recordNativeChild(tx, p, run, done, id, false); err != nil {
				return nil, err
			}
		}
		for i := range DefaultMaxItems + 5 {
			item := newItem(p, fmt.Sprintf("reason-%d", i), "thread", "run", "root", "reasoning")
			item["text"], item["streaming"] = "sample", false
			upsert(p, "turnItems", item)
		}
		RebuildVisibleTurnItems(p)
		return nil, persist(tx, p)
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := e.GetThread(ctx, "thread")
	if err != nil {
		t.Fatal(err)
	}
	normalized := store.NormalizeThreadProjection(Obj(raw["projection"]))
	bounded := BuildBoundedThreadProjection(normalized, 1, true)
	subs := Arr(Obj(bounded["projection"])["subagents"])
	if len(subs) != 2 || Text(Obj(subs[0])["id"]) != "old-1" || Text(Obj(subs[1])["id"]) != "old-2" {
		t.Fatalf("expected [old-1 old-2] retained with default budget, got %v", subs)
	}

	wire := ProjectThreadProjectionForWire(normalized)
	oneSize := jsonByteLength(Obj(Arr(wire["subagents"])[1]))
	prevBudget := MaxRetainedOlderSubagentBytes
	MaxRetainedOlderSubagentBytes = oneSize + 1
	defer func() { MaxRetainedOlderSubagentBytes = prevBudget }()
	capped := BuildBoundedThreadProjection(normalized, 1, true)
	cappedSubs := Arr(Obj(capped["projection"])["subagents"])
	if len(cappedSubs) != 1 || Text(Obj(cappedSubs[0])["id"]) != "old-2" {
		t.Fatalf("expected only newest [old-2] retained under tight budget %d, got %v", MaxRetainedOlderSubagentBytes, cappedSubs)
	}
}

func TestShellThreadDerivesPendingBackgroundSubagents(t *testing.T) {
	baseProjection := func(runStatus, subStatus string) Object {
		return Object{
			"thread": Object{"id": "thread", "activeProviderThreadId": nil},
			"runs":   []any{Object{"id": "run-1", "ordinal": 1, "status": runStatus}},
			"providerThreads": []any{},
			"runtimeRequests": []any{},
			"messages":        []any{},
			"plans":           []any{},
			"visibleTurnItems": []any{},
			"turnItems": []any{
				Object{
					"id":                 "item:sub-1",
					"type":               "subagent",
					"runId":              "run-1",
					"status":             subStatus,
					"title":              "Audit routes",
					"prompt":             "Check routes",
					"providerInstanceId": "claudeAgent",
					"nativeItemRef":      Object{"nativeId": "native-1"},
				},
			},
		}
	}

	settled := ShellThread(baseProjection("completed", "running"))
	tasks := Arr(settled["pendingBackgroundTasks"])
	if len(tasks) != 1 {
		t.Fatalf("expected 1 pending background subagent, got %v", tasks)
	}
	task := Obj(tasks[0])
	if Text(task["kind"]) != "subagent" || Text(task["taskId"]) != "native-1" || Text(task["description"]) != "Audit routes" || Text(task["providerInstanceId"]) != "claudeAgent" {
		t.Fatalf("unexpected pending background task: %v", task)
	}

	running := ShellThread(baseProjection("running", "running"))
	if len(Arr(running["pendingBackgroundTasks"])) != 0 {
		t.Fatalf("expected no pending background tasks while run is active, got %v", running["pendingBackgroundTasks"])
	}

	completed := ShellThread(baseProjection("completed", "completed"))
	if len(Arr(completed["pendingBackgroundTasks"])) != 0 {
		t.Fatalf("expected no pending background tasks once subagent completes, got %v", completed["pendingBackgroundTasks"])
	}
}
