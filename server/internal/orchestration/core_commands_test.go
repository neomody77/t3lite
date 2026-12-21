package orchestration

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"t3lite.local/server/internal/provider"
	"t3lite.local/server/internal/store"
)

type coreFixture struct {
	Command    Object   `json:"command,omitempty"`
	Ack        any      `json:"ack,omitempty"`
	Error      Object   `json:"error,omitempty"`
	Projection Object   `json:"projection,omitempty"`
	QueueOrder []string `json:"queueOrder,omitempty"`
}

func coreOracle(t *testing.T, fixtures []coreFixture) {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	directory := filepath.Dir(file)
	evidence := os.Getenv("T3_COMMAND_EVIDENCE_DIR")
	if evidence == "" {
		evidence = t.TempDir()
	}
	if err := os.MkdirAll(evidence, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(evidence, strings.ReplaceAll(t.Name(), "/", "_")+".json")
	bytes, err := json.MarshalIndent(fixtures, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, bytes, 0600); err != nil {
		t.Fatal(err)
	}
	command := exec.Command("node", filepath.Join(directory, "testdata", "core-command-oracle.mjs"), path)
	command.Dir = filepath.Clean(filepath.Join(directory, "../../..", "clients", "web"))
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("TS core command oracle: %v\n%s", err, output)
	}
}
func coreEngineFixture(t *testing.T) (*Engine, context.Context) {
	t.Helper()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	e := New(db)
	e.Settings = func() Object {
		return Object{"providerInstances": Object{"codex": Object{"driver": "codex", "enabled": true}, "claude-local": Object{"driver": "claudeAgent", "enabled": true}, "disabled": Object{"driver": "codex", "enabled": false}}}
	}
	t.Cleanup(func() {
		cancel()
		e.Wait()
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err = e.MutateProject(ctx, Object{"type": "project.create", "commandId": "core-project", "projectId": "project", "workspaceRoot": t.TempDir(), "title": "Core"}); err != nil {
		t.Fatal(err)
	}
	if _, err = e.Dispatch(ctx, Object{"type": "thread.create", "commandId": "core-thread", "threadId": "thread", "projectId": "project", "title": "Core", "modelSelection": Object{"instanceId": "codex", "model": "fixture"}}); err != nil {
		t.Fatal(err)
	}
	return e, ctx
}
func coreCommand(kind, id string) Object {
	return Object{"type": kind, "commandId": id, "threadId": "thread"}
}
func coreProjection(t *testing.T, e *Engine) Object {
	t.Helper()
	detail, err := e.GetThread(context.Background(), "thread")
	if err != nil {
		t.Fatal(err)
	}
	return Obj(detail["projection"])
}
func coreSend(t *testing.T, e *Engine, ctx context.Context, id, text string, held bool) {
	t.Helper()
	cmd := sendCommand(id, id)
	cmd["text"] = text
	if held {
		cmd["dispatchMode"] = Object{"type": "defer_start"}
	}
	if _, err := e.Dispatch(ctx, cmd); err != nil {
		t.Fatal(err)
	}
}
func coreUpdate(t *testing.T, e *Engine, mutate func(Object) error) {
	t.Helper()
	_, err := e.Store.Update(context.Background(), "", nil, func(tx *store.Tx) (any, error) {
		p, err := tx.Get("thread", "thread")
		if err != nil {
			return nil, err
		}
		if err = mutate(p); err != nil {
			return nil, err
		}
		return nil, persist(tx, p)
	})
	if err != nil {
		t.Fatal(err)
	}
}
func coreRunID(ordinal int) string { return "run:thread:thread:ordinal:" + string(rune('0'+ordinal)) }

func TestUserMessageRejectsGuestAttribution(t *testing.T) {
	e, ctx := coreEngineFixture(t)
	coreSend(t, e, ctx, "held", "original", true)
	edit := coreCommand("queued-run.edit", "edit")
	edit["runId"], edit["text"] = coreRunID(1), "edited"
	for _, cmd := range []Object{sendCommand("send", "new"), edit} {
		cmd["context"] = Object{"version": 1, "records": []any{}, "guest": Object{"name": "guest"}}
		if _, err := e.Dispatch(ctx, cmd); err == nil || !strings.Contains(err.Error(), "pending guest submission") {
			t.Errorf("%s: %v", cmd["type"], err)
		}
	}
}

func TestUserMessageContext(t *testing.T) {
	for _, mode := range []string{"queue_after_active", "defer_start"} {
		t.Run(mode, func(t *testing.T) {
			e, ctx := coreEngineFixture(t)
			cmd := sendCommand("send", "msg")
			cmd["dispatchMode"] = Object{"type": mode}
			cmd["context"] = Object{"version": 1, "records": []any{Object{"version": 1, "contextId": "m1", "kind": "mention", "label": "main.go", "path": "cmd/main.go"}}}
			if _, err := e.Dispatch(ctx, cmd); err != nil {
				t.Fatal(err)
			}
			p := coreProjection(t, e)
			want := find(p, "messages", "msg")["context"]
			if want == nil {
				t.Fatal("missing message context")
			}
			check := func(label string, item Object) {
				if !reflect.DeepEqual(item["context"], want) {
					t.Errorf("%s context = %v, want %v", label, item["context"], want)
				}
			}
			check("snapshot", find(p, "turnItems", "item:msg"))
			check("visible", Obj(Obj(Arr(p["visibleTurnItems"])[0])["item"]))
			events, err := e.Store.Events(ctx, 0, "thread", 100)
			if err != nil {
				t.Fatal(err)
			}
			var emitted Object
			for _, event := range events {
				if event.Body["type"] == "turn-item.updated" && Obj(event.Body["payload"])["messageId"] == "msg" {
					emitted = Obj(event.Body["payload"])
					break
				}
			}
			check("event", emitted)
			coreOracle(t, []coreFixture{{Projection: p}})
			coreUpdate(t, e, func(raw Object) error {
				item := find(raw, "turnItems", "item:msg")
				check("stored", item)
				delete(item, "context")
				delete(Obj(Obj(Arr(raw["visibleTurnItems"])[0])["item"]), "context")
				return nil
			})
			legacy := coreProjection(t, e)
			check("legacy snapshot", find(legacy, "turnItems", "item:msg"))
			check("legacy visible", Obj(Obj(Arr(legacy["visibleTurnItems"])[0])["item"]))
		})
	}
}

func TestCoreQueueEditReorderStartReceiptsAndActualDelivery(t *testing.T) {
	e, ctx := coreEngineFixture(t)
	for _, text := range []string{"A", "B", "C"} {
		coreSend(t, e, ctx, "queue-"+text, text, true)
	}
	reorder := coreCommand("queued-run.reorder", "reorder-C-before-A")
	reorder["runId"] = coreRunID(3)
	reorder["beforeRunId"] = coreRunID(1)
	ack, err := e.Dispatch(ctx, reorder)
	if err != nil {
		t.Fatal(err)
	}
	p := coreProjection(t, e)
	order := []string{}
	for _, run := range coreQueueOrder(p) {
		order = append(order, Text(run["id"]))
	}
	if strings.Join(order, ",") != strings.Join([]string{coreRunID(3), coreRunID(1), coreRunID(2)}, ",") {
		t.Fatal(order)
	}
	edit := coreCommand("queued-run.edit", "edit-B")
	edit["runId"] = coreRunID(2)
	edit["text"] = "B edited"
	edit["context"] = Object{"version": 1, "records": []any{}}
	edit["attachments"] = []any{}
	edit["modelSelection"] = Object{"instanceId": "codex", "model": "edited-fixture"}
	type result struct {
		ack any
		err error
	}
	results := make(chan result, 8)
	var group sync.WaitGroup
	for range 8 {
		group.Add(1)
		go func() { defer group.Done(); a, e := e.Dispatch(ctx, edit); results <- result{a, e} }()
	}
	group.Wait()
	close(results)
	sequence := 0
	var editedAck any
	for value := range results {
		if value.err != nil {
			t.Fatal(value.err)
		}
		s := integer(Obj(value.ack)["sequence"])
		if sequence != 0 && s != sequence {
			t.Fatal("duplicate edit changed receipt")
		}
		sequence = s
		editedAck = value.ack
	}
	p = coreProjection(t, e)
	if find(p, "messages", "queue-B")["text"] != "B edited" || find(p, "messages", "queue-B")["followsThreadSelection"] != nil {
		t.Fatal("queue edit did not pin the explicit selection")
	}
	conflict := Object{}
	for key, value := range edit {
		conflict[key] = value
	}
	conflict["text"] = "different bytes"
	_, conflictErr := e.Dispatch(ctx, conflict)
	if !errors.Is(conflictErr, store.ErrReceiptConflict) {
		t.Fatal("changed command bypassed durable receipt")
	}
	start := coreCommand("queued-run.start", "start-B")
	start["runId"] = coreRunID(2)
	startedAck, err := e.Dispatch(ctx, start)
	if err != nil {
		t.Fatal(err)
	}
	seen := make(chan RunRequest, 3)
	var calls atomic.Int32
	e.Runner = func(_ context.Context, r RunRequest, emit func(RunEvent) error) error {
		calls.Add(1)
		seen <- r
		return emit(RunEvent{Type: "text.delta", Data: Object{"delta": "reply " + r.Prompt}})
	}
	wake, unsub := e.Store.Subscribe()
	defer unsub()
	if err = e.Start(ctx); err != nil {
		t.Fatal(err)
	}
	paused := waitProjection(t, ctx, e, wake, func(p Object) bool {
		return find(p, "runs", coreRunID(2))["status"] == "completed"
	})
	if calls.Load() != 1 || find(paused, "runs", coreRunID(1))["queueHeld"] != true || find(paused, "runs", coreRunID(3))["queueHeld"] != true {
		t.Fatal("sending one held message resumed its siblings")
	}
	if _, err = e.Dispatch(ctx, coreCommand("queue.resume", "resume-rest")); err != nil {
		t.Fatal(err)
	}
	waitProjection(t, ctx, e, wake, func(p Object) bool {
		for _, value := range Arr(p["runs"]) {
			if Obj(value)["status"] != "completed" {
				return false
			}
		}
		return true
	})
	delivered := []RunRequest{<-seen, <-seen, <-seen}
	if delivered[0].Prompt != "B edited" || delivered[1].Prompt != "C" || delivered[2].Prompt != "A" || calls.Load() != 3 {
		t.Fatalf("actual delivery order/input differs: %v %v %v count=%d", delivered[0].Prompt, delivered[1].Prompt, delivered[2].Prompt, calls.Load())
	}
	if delivered[0].Model != "edited-fixture" || Obj(delivered[0].Context)["version"] == nil {
		t.Fatal("edited model/context did not reach Runner")
	}
	duplicate, err := e.Dispatch(ctx, start)
	if err != nil || integer(Obj(duplicate)["sequence"]) != integer(Obj(startedAck)["sequence"]) || calls.Load() != 3 {
		t.Fatal("replayed start triggered another inference")
	}
	invalid := coreCommand("queued-run.edit", "cannot-edit-started-B")
	invalid["runId"] = coreRunID(2)
	invalid["text"] = "must not rewrite executed input"
	_, invalidErr := e.Dispatch(ctx, invalid)
	coreOracle(t, []coreFixture{{Command: reorder, Ack: ack, Projection: coreProjection(t, e)}, {Command: edit, Ack: editedAck}, {Command: conflict, Error: retainedWire(t, conflictErr)}, {Command: start, Ack: startedAck}, {Command: invalid, Error: retainedWire(t, invalidErr)}, {Projection: p, QueueOrder: order}})
}
func TestCoreQueueIllegalStatesCannotRushAnActiveRun(t *testing.T) {
	e, ctx := coreEngineFixture(t)
	started, release := make(chan RunRequest, 1), make(chan struct{})
	var calls atomic.Int32
	e.Runner = func(ctx context.Context, r RunRequest, _ func(RunEvent) error) error {
		calls.Add(1)
		started <- r
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if err := e.Start(ctx); err != nil {
		t.Fatal(err)
	}
	coreSend(t, e, ctx, "active", "frozen active input", false)
	original := <-started
	coreSend(t, e, ctx, "waiting", "queued input", true)
	fixtures := []coreFixture{}
	for _, kind := range []string{"queued-run.start", "queued-run.edit", "queued-run.reorder"} {
		cmd := coreCommand(kind, "invalid-active-"+kind)
		cmd["runId"] = coreRunID(1)
		if kind == "queued-run.start" {
			cmd["runId"] = coreRunID(2)
		}
		if kind == "queued-run.edit" {
			cmd["text"] = "bad"
		}
		if kind == "queued-run.reorder" {
			cmd["beforeRunId"] = nil
		}
		_, err := e.Dispatch(ctx, cmd)
		fixtures = append(fixtures, coreFixture{Command: cmd, Error: retainedWire(t, err)})
	}
	edit := coreCommand("queued-run.edit", "edit-while-other-active")
	edit["runId"] = coreRunID(2)
	edit["text"] = "new queued input"
	ack, err := e.Dispatch(ctx, edit)
	if err != nil {
		t.Fatal(err)
	}
	if original.Prompt != "frozen active input" || find(coreProjection(t, e), "messages", "active")["text"] != original.Prompt || calls.Load() != 1 {
		t.Fatal("queued controls changed active execution")
	}
	close(release)
	fixtures = append(fixtures, coreFixture{Command: edit, Ack: ack})
	coreOracle(t, fixtures)
}
func TestMessageReceiptSurvivesLostReplyBeforeWorkerStarts(t *testing.T) {
	base := t.TempDir()
	db, err := store.Open(base)
	if err != nil {
		t.Fatal(err)
	}
	e := New(db)
	ctx := context.Background()
	if _, err = e.MutateProject(ctx, Object{"type": "project.create", "commandId": "project", "projectId": "project", "workspaceRoot": t.TempDir(), "title": "Core"}); err != nil {
		t.Fatal(err)
	}
	if _, err = e.Dispatch(ctx, Object{"type": "thread.create", "commandId": "thread", "threadId": "thread", "projectId": "project", "title": "Core", "modelSelection": Object{"instanceId": "codex", "model": "fixture"}}); err != nil {
		t.Fatal(err)
	}
	// No worker or provider is running. Simulate losing the response immediately
	// after commit and reconnecting to a fresh process with the same command ID.
	cmd := sendCommand("send-once", "one")
	ack, err := e.Dispatch(ctx, cmd)
	if err != nil || integer(Obj(ack)["sequence"]) < 1 {
		t.Fatalf("missing commit receipt: %v", err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = store.Open(base)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	e = New(db)
	replay, err := e.Dispatch(ctx, cmd)
	if err != nil || integer(Obj(replay)["sequence"]) != integer(Obj(ack)["sequence"]) {
		t.Fatalf("lost receipt: %v", err)
	}
	cmd["text"] = "different input"
	if _, err = e.Dispatch(ctx, cmd); err == nil {
		t.Fatal("accepted changed message under same receipt")
	}
	p := coreProjection(t, e)
	effects, err := db.Effects(ctx)
	if err != nil || len(effects) != 1 || effects[0].Status != "pending" || len(Arr(p["messages"])) != 1 || len(Arr(p["runs"])) != 1 {
		t.Fatalf("commit not atomic: effects=%d, err=%v", len(effects), err)
	}
}

func TestCoreQueueRestartKeepsEditedOrderAndDuplicateReceipts(t *testing.T) {
	base := t.TempDir()
	db, err := store.Open(base)
	if err != nil {
		t.Fatal(err)
	}
	e := New(db)
	ctx := context.Background()
	if _, err = e.MutateProject(ctx, Object{"type": "project.create", "commandId": "project", "projectId": "project", "workspaceRoot": t.TempDir(), "title": "Core"}); err != nil {
		t.Fatal(err)
	}
	if _, err = e.Dispatch(ctx, Object{"type": "thread.create", "commandId": "thread", "threadId": "thread", "projectId": "project", "title": "Core", "modelSelection": Object{"instanceId": "codex", "model": "fixture"}}); err != nil {
		t.Fatal(err)
	}
	coreSend(t, e, ctx, "first", "old", true)
	edit := coreCommand("queued-run.edit", "durable-edit")
	edit["runId"] = coreRunID(1)
	edit["text"] = "after restart"
	ack, err := e.Dispatch(ctx, edit)
	if err != nil {
		t.Fatal(err)
	}
	start := coreCommand("queued-run.start", "durable-start")
	start["runId"] = coreRunID(1)
	if _, err = e.Dispatch(ctx, start); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = store.Open(base)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	e = New(db)
	duplicate, err := e.Dispatch(ctx, edit)
	if err != nil || integer(Obj(duplicate)["sequence"]) != integer(Obj(ack)["sequence"]) {
		t.Fatal("receipt did not survive restart")
	}
	var calls atomic.Int32
	received := make(chan string, 1)
	e.Runner = func(_ context.Context, r RunRequest, _ func(RunEvent) error) error {
		calls.Add(1)
		received <- r.Prompt
		return nil
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer func() { cancel(); e.Wait() }()
	wake, unsub := db.Subscribe()
	defer unsub()
	if err = e.Start(runCtx); err != nil {
		t.Fatal(err)
	}
	if text := <-received; text != "after restart" {
		t.Fatal(text)
	}
	waitProjection(t, runCtx, e, wake, func(p Object) bool { return Obj(Arr(p["runs"])[0])["status"] == "completed" })
	if calls.Load() != 1 {
		t.Fatal("restart duplicated inference")
	}
	coreOracle(t, []coreFixture{{Command: edit, Ack: duplicate, Projection: coreProjection(t, e)}})
}
func seedCoreMessageQuestion(t *testing.T, e *Engine, id string) {
	t.Helper()
	coreUpdate(t, e, func(p Object) error {
		node := Object{"id": "node:" + id, "threadId": "thread", "runId": nil, "parentNodeId": nil, "rootNodeId": "node:" + id, "kind": "user_input_request", "status": "waiting", "countsForRun": false, "providerThreadId": nil, "providerTurnId": nil, "nativeItemRef": nil, "runtimeRequestId": id, "checkpointScopeId": nil, "startedAt": Now(), "completedAt": nil}
		upsert(p, "nodes", node)
		request := Object{"id": id, "nodeId": node["id"], "providerTurnId": nil, "nativeRequestRef": nil, "kind": "user_input", "status": "pending", "responseCapability": Object{"type": "message"}, "createdAt": Now(), "resolvedAt": nil}
		upsert(p, "runtimeRequests", request)
		item := Object{"id": "item:" + id, "threadId": "thread", "runId": nil, "nodeId": node["id"], "providerThreadId": nil, "providerTurnId": nil, "nativeItemRef": nil, "parentItemId": nil, "ordinal": len(Arr(p["turnItems"])), "status": "pending", "title": nil, "startedAt": Now(), "completedAt": nil, "updatedAt": Now(), "type": "user_input_request", "requestId": id, "questions": []any{Object{"id": "q", "header": "Question", "question": "A real async fixture question?", "options": []any{}}}, "responseMode": "message"}
		upsert(p, "turnItems", item)
		rows := []any{}
		for index, value := range Arr(p["turnItems"]) {
			item := Obj(value)
			rows = append(rows, Object{"position": index, "visibility": "local", "sourceThreadId": "thread", "sourceItemId": item["id"], "item": item})
		}
		p["visibleTurnItems"] = rows
		return nil
	})
}
func TestCoreDismissOnlyPendingMessageQuestionsNeverInventsNativeAnswers(t *testing.T) {
	e, ctx := coreEngineFixture(t)
	var responses atomic.Int32
	e.Responder = func(string, string, map[string]any) error { responses.Add(1); return nil }
	seedCoreMessageQuestion(t, e, "async-question")
	dismiss := coreCommand("thread.user-input.dismiss", "dismiss-async")
	dismiss["requestId"] = "async-question"
	ack, err := e.Dispatch(ctx, dismiss)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.Dispatch(ctx, dismiss); err != nil {
		t.Fatal(err)
	}
	p := coreProjection(t, e)
	request := find(p, "runtimeRequests", "async-question")
	if request["status"] != "resolved" || request["decision"] != "cancel" || find(p, "turnItems", "item:async-question")["status"] != "cancelled" || responses.Load() != 0 {
		t.Fatal("message dismissal invented a live callback")
	}
	again := coreCommand("thread.user-input.dismiss", "dismiss-already-resolved")
	again["requestId"] = "async-question"
	_, resolvedErr := e.Dispatch(ctx, again)
	seedCoreMessageQuestion(t, e, "live-question")
	coreUpdate(t, e, func(p Object) error {
		find(p, "runtimeRequests", "live-question")["responseCapability"] = Object{"type": "live", "providerSessionId": "not-a-live-session"}
		return nil
	})
	live := coreCommand("thread.user-input.dismiss", "dismiss-live-forbidden")
	live["requestId"] = "live-question"
	_, liveErr := e.Dispatch(ctx, live)
	if responses.Load() != 0 || find(coreProjection(t, e), "runtimeRequests", "live-question")["status"] != "pending" {
		t.Fatal("live question was silently cancelled")
	}
	coreOracle(t, []coreFixture{{Command: dismiss, Ack: ack, Projection: p}, {Command: again, Error: retainedWire(t, resolvedErr)}, {Command: live, Error: retainedWire(t, liveErr)}})
}
func TestCoreAntigravitySelectionCommands(t *testing.T) {
	e, ctx := coreEngineFixture(t)
	e.Settings = func() Object {
		return Object{"providerInstances": Object{"custom": Object{"driver": "antigravity", "enabled": true}}}
	}
	coreSend(t, e, ctx, "input", "queued", true)
	for _, kind := range []string{"queued-run.edit", "provider.switch", "thread.model-selection.set"} {
		cmd := coreCommand(kind, kind)
		cmd["modelSelection"] = Object{"instanceId": "custom", "model": kind}
		if kind == "queued-run.edit" {
			cmd["runId"], cmd["text"] = coreRunID(1), "edited"
		}
		if _, err := e.Dispatch(ctx, cmd); err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		p := coreProjection(t, e)
		target := Obj(p["thread"])
		if kind == "queued-run.edit" {
			target = find(p, "runs", coreRunID(1))
		}
		if target["providerInstanceId"] != "custom" || Obj(target["modelSelection"])["model"] != kind {
			t.Fatalf("%s did not persist selection", kind)
		}
	}
}

func TestCoreSelectionExecutionDrivers(t *testing.T) {
	e := &Engine{Settings: func() Object {
		return Object{"providerInstances": Object{
			"antigravity": Object{"enabled": true},
			"custom":      Object{"driver": "antigravity", "enabled": true},
			"off":         Object{"driver": "antigravity", "enabled": false},
			"nested-off":  Object{"driver": "antigravity", "config": Object{"enabled": false}},
			"unsupported": Object{"driver": "unknown"},
		}}
	}}
	for id, valid := range map[string]bool{"codex": true, "claudeAgent": true, "antigravity": true, "custom": true, "off": false, "nested-off": false, "unsupported": false, "missing": false} {
		if err := e.validateCoreSelection(Object{"instanceId": id, "model": "test"}); (err == nil) != valid {
			t.Errorf("%s: want valid=%t, got %v", id, valid, err)
		}
	}
}

func TestCoreLiveQuestionStillUsesExistingResponderExactlyOnce(t *testing.T) {
	e, ctx := coreEngineFixture(t)
	question := make(chan struct{})
	answered := make(chan struct{})
	var count atomic.Int32
	e.Responder = func(runID, id string, result map[string]any) error {
		if id != "native-question" || Obj(Obj(result["answers"])["q"])["answers"] == nil {
			t.Error("native response shape lost")
		}
		count.Add(1)
		close(answered)
		return nil
	}
	e.Runner = func(ctx context.Context, r RunRequest, emit func(RunEvent) error) error {
		if err := emit(RunEvent{Type: "session.started", Data: Object{"nativeThreadId": "native-thread", "driver": "codex", "cwd": r.Cwd, "capabilities": provider.Capabilities("codex")}}); err != nil {
			return err
		}
		if err := emit(RunEvent{Type: "question.requested", Data: Object{"requestId": "native-question", "questions": []any{Object{"id": "q", "header": "Q", "question": "Answer this?", "options": []any{}}}}}); err != nil {
			return err
		}
		close(question)
		select {
		case <-answered:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	wake, unsub := e.Store.Subscribe()
	defer unsub()
	if err := e.Start(ctx); err != nil {
		t.Fatal(err)
	}
	coreSend(t, e, ctx, "question-input", "ask", false)
	<-question
	id := "request:" + coreRunID(1) + ":native-question"
	dismiss := coreCommand("thread.user-input.dismiss", "reject-live-dismiss")
	dismiss["requestId"] = id
	_, dismissErr := e.Dispatch(ctx, dismiss)
	respond := coreCommand("runtime-request.respond", "real-native-answer")
	respond["requestId"] = id
	respond["answers"] = Object{"q": []any{"yes"}}
	ack, err := e.Dispatch(ctx, respond)
	if err != nil {
		t.Fatal(err)
	}
	waitProjection(t, ctx, e, wake, func(p Object) bool { return Obj(Arr(p["runs"])[0])["status"] == "completed" })
	if _, err = e.Dispatch(ctx, respond); err != nil || count.Load() != 1 {
		t.Fatal("duplicate native callback")
	}
	coreOracle(t, []coreFixture{{Command: dismiss, Error: retainedWire(t, dismissErr)}, {Command: respond, Ack: ack, Projection: coreProjection(t, e)}})
}
