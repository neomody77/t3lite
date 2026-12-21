package orchestration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"t3lite.local/server/internal/store"
)

type retainedFixture struct {
	Method       string `json:"method"`
	Value        any    `json:"value,omitempty"`
	Frames       []any  `json:"frames,omitempty"`
	Error        Object `json:"error,omitempty"`
	CommandItem  Object `json:"commandItem,omitempty"`
	ExpectedText string `json:"expectedText,omitempty"`
}

func retainedWire(t *testing.T, err error) Object {
	t.Helper()
	var wire interface{ Wire() map[string]any }
	if !errors.As(err, &wire) {
		t.Fatalf("missing typed error: %v", err)
	}
	return wire.Wire()
}
func retainedOracle(t *testing.T, fixtures []retainedFixture) {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	directory := filepath.Dir(file)
	evidence := os.Getenv("T3_RETAINED_EVIDENCE_DIR")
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
	command := exec.Command("node", filepath.Join(directory, "testdata", "retained-oracle.mjs"), path)
	command.Dir = filepath.Clean(filepath.Join(directory, "../../..", "clients", "web"))
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("TS retained RPC oracle: %v\n%s", err, output)
	}
}
func retainedFrame(t *testing.T, ch <-chan any) Object {
	t.Helper()
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	select {
	case value := <-ch:
		return Obj(value)
	case <-timer.C:
		t.Fatal("stream frame did not arrive")
	}
	return nil
}
func updateRetainedCommand(t *testing.T, e *Engine, id string, output string, status string) {
	t.Helper()
	_, err := e.Store.Update(context.Background(), "", nil, func(tx *store.Tx) (any, error) {
		p, err := tx.Get("thread", "thread")
		if err != nil {
			return nil, err
		}
		item := find(p, "turnItems", id)
		if item == nil {
			item = Object{"id": id, "threadId": "thread", "runId": nil, "nodeId": nil, "providerThreadId": nil, "providerTurnId": nil, "nativeItemRef": nil, "parentItemId": nil, "ordinal": 0, "status": status, "title": nil, "startedAt": Now(), "completedAt": nil, "updatedAt": Now(), "type": "command_execution", "input": "printf fixture"}
		}
		item["output"] = output
		item["status"] = status
		item["updatedAt"] = Now()
		if !activeRetainedWork(status) {
			item["completedAt"] = Now()
		}
		if err = putItem(tx, p, item); err != nil {
			return nil, err
		}
		return nil, persist(tx, p)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestRetainedPlainSubdirectoryCreateSendDeleteAndRestartPreservesFilesystem(t *testing.T) {
	root := t.TempDir()
	child := filepath.Join(root, "plain-child")
	if err := os.MkdirAll(filepath.Join(child, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{"note.txt": []byte("user bytes\n"), ".git/HEAD": []byte("ref: refs/heads/legacy-metadata\n"), ".git/index": []byte("fixture-index-bytes\x00\x01"), ".git/config": []byte("[fixture]\n unchanged = true\n")}
	type snapshot struct {
		data     []byte
		modified time.Time
		mode     os.FileMode
	}
	before := map[string]snapshot{}
	stamp := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for name, data := range files {
		path := filepath.Join(child, name)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, stamp, stamp); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		before[path] = snapshot{append([]byte(nil), data...), info.ModTime(), info.Mode()}
	}
	base := t.TempDir()
	db, err := store.Open(base)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	engine := New(db)
	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	received := make(chan string, 2)
	engine.Runner = func(_ context.Context, req RunRequest, emit func(RunEvent) error) error {
		received <- req.Cwd
		return emit(RunEvent{Type: "text.delta", Data: Object{"delta": "child reply: " + req.Prompt}})
	}
	if err = engine.Start(runCtx); err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); engine.Wait() }()
	wake, unsub := db.Subscribe()
	defer unsub()
	if _, err = engine.MutateProject(runCtx, Object{"type": "project.create", "commandId": "plain-project", "projectId": "project", "workspaceRoot": root, "title": "Plain filesystem"}); err != nil {
		t.Fatal(err)
	}
	if _, err = engine.Dispatch(runCtx, Object{"type": "thread.create", "commandId": "plain-thread", "threadId": "thread", "projectId": "project", "title": "Subdirectory", "branch": nil, "worktreePath": child, "modelSelection": Object{"instanceId": "codex", "model": "fixture"}}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"first-child-message", "second-child-message"} {
		command := sendCommand(id, id)
		command["text"] = id
		if _, err = engine.Dispatch(runCtx, command); err != nil {
			t.Fatal(err)
		}
		select {
		case cwd := <-received:
			if cwd != child {
				t.Fatalf("Runner cwd=%q; expected explicit subdirectory %q", cwd, child)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("mock Runner never received the subdirectory")
		}
		waitProjection(t, runCtx, engine, wake, func(p Object) bool {
			runs := Arr(p["runs"])
			return len(runs) > 0 && Obj(runs[len(runs)-1])["status"] == "completed"
		})
	}
	if _, err = engine.Dispatch(runCtx, Object{"type": "thread.delete", "commandId": "plain-delete", "threadId": "thread"}); err != nil {
		t.Fatal(err)
	}
	cancel()
	engine.Wait()
	unsub()
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = store.Open(base)
	if err != nil {
		t.Fatal(err)
	}
	reopened := New(db)
	detail, err := reopened.GetThread(context.Background(), "thread")
	if err != nil {
		t.Fatal(err)
	}
	p := Obj(detail["projection"])
	thread := Obj(p["thread"])
	if thread["deletedAt"] == nil || thread["worktreePath"] != child || thread["branch"] != nil {
		t.Fatal("restart lost the ordinary filesystem cwd or deletion marker")
	}
	messages := Arr(p["messages"])
	if len(messages) != 4 || Obj(messages[1])["text"] != "child reply: first-child-message" || Obj(messages[3])["text"] != "child reply: second-child-message" {
		t.Fatal("mock replies were not durable across restart")
	}
	for path, prior := range before {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(data, prior.data) || !info.ModTime().Equal(prior.modified) || info.Mode() != prior.mode {
			t.Fatalf("thread deletion rewrote fixture file %s", path)
		}
	}
	retainedOracle(t, []retainedFixture{{Method: "orchestration.getThreadProjection", Value: p}})
}

func TestRetainedThreadMetadataAndNativeChildren(t *testing.T) {
	e, ctx := fixtureEngine(t, func(context.Context, RunRequest, func(RunEvent) error) error {
		t.Fatal("query started an agent")
		return nil
	})
	if _, err := e.Dispatch(ctx, Object{"type": "thread.archive", "commandId": "archive", "threadId": "thread"}); err != nil {
		t.Fatal(err)
	}
	value, err := e.ThreadLinkMetadata(ctx, []string{"thread", "unknown"})
	if err != nil || len(value) != 1 || Obj(value["thread"])["projectId"] != "project" {
		t.Fatalf("link metadata: %v %v", value, err)
	}
	children, err := e.NativeChildWork(ctx, "thread")
	if err != nil || len(Arr(children["children"])) != 0 {
		t.Fatal("invented native child work")
	}
	_, missing := e.NativeChildWork(ctx, "unknown")
	wire := retainedWire(t, missing)
	if wire["_tag"] != "OrchestrationV2GetNativeChildWorkError" || wire["threadId"] != "unknown" {
		t.Fatal(wire)
	}
	if _, err = e.Dispatch(ctx, Object{"type": "thread.delete", "commandId": "delete", "threadId": "thread"}); err != nil {
		t.Fatal(err)
	}
	deleted, err := e.ThreadLinkMetadata(ctx, []string{"thread", "unknown"})
	if err != nil || len(deleted) != 0 {
		t.Fatal("deleted thread exposed by links")
	}
	retainedOracle(t, []retainedFixture{{Method: "orchestration.getThreadLinkMetadata", Value: value}, {Method: "orchestration.getThreadLinkMetadata", Value: deleted}, {Method: "orchestration.getNativeChildWork", Value: children}, {Method: "orchestration.getNativeChildWork", Error: wire}})
}
func TestRetainedForceStopOwnsRunAndCancelsQueuedBeforeAdmission(t *testing.T) {
	started := make(chan string, 4)
	stopped := make(chan string, 4)
	var calls atomic.Int32
	e, ctx := fixtureEngine(t, func(ctx context.Context, r RunRequest, emit func(RunEvent) error) error {
		calls.Add(1)
		started <- r.ThreadID
		<-ctx.Done()
		stopped <- r.ThreadID
		return ctx.Err()
	})
	if _, err := e.Dispatch(ctx, Object{"type": "thread.create", "commandId": "other-thread", "threadId": "other", "projectId": "project", "title": "Other", "modelSelection": Object{"instanceId": "codex", "model": "fixture"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Dispatch(ctx, sendCommand("first", "one")); err != nil {
		t.Fatal(err)
	}
	if id := <-started; id != "thread" {
		t.Fatal(id)
	}
	other := sendCommand("other-first", "other")
	other["threadId"] = "other"
	if _, err := e.Dispatch(ctx, other); err != nil {
		t.Fatal(err)
	}
	if id := <-started; id != "other" {
		t.Fatal(id)
	}
	if _, err := e.Dispatch(ctx, sendCommand("queued", "queued")); err != nil {
		t.Fatal(err)
	}
	input := Object{"threadId": "thread", "runId": "run:thread:thread:ordinal:1"}
	result, err := e.ForceStopThread(ctx, input)
	if err != nil || result["outcome"] != "released" {
		t.Fatalf("stop=%v err=%v", result, err)
	}
	if id := <-stopped; id != "thread" {
		t.Fatalf("stopped foreign thread %s", id)
	}
	select {
	case id := <-stopped:
		t.Fatalf("unrelated run was stopped: %s", id)
	default:
	}
	detail, err := e.GetThread(ctx, "thread")
	if err != nil {
		t.Fatal(err)
	}
	p := Obj(detail["projection"])
	runs := Arr(p["runs"])
	if Obj(runs[0])["status"] != "interrupted" || Obj(runs[1])["status"] != "cancelled" || calls.Load() != 2 {
		t.Fatalf("queued work ran: statuses=%v/%v calls=%d", Obj(runs[0])["status"], Obj(runs[1])["status"], calls.Load())
	}
	// Re-enter exactly where a stale already-claimed outbox effect would enter.
	e.execute(ctx, "thread", Text(Obj(runs[1])["id"]))
	if calls.Load() != 2 {
		t.Fatal("stale outbox restarted a cancelled queued run")
	}
	if err = e.recordRunEvent(context.Background(), "thread", Text(Obj(runs[0])["id"]), RunEvent{Type: "text.delta", Data: Object{"delta": "late output"}}); !errors.Is(err, context.Canceled) {
		t.Fatalf("late force-stopped output accepted: %v", err)
	}
	_, superseded := e.ForceStopThread(ctx, Object{"threadId": "other", "runId": "wrong-run"})
	supersededWire := retainedWire(t, superseded)
	if supersededWire["reason"] != "superseded" {
		t.Fatal(supersededWire)
	}
	_, unknown := e.ForceStopThread(ctx, Object{"threadId": "unknown"})
	retainedOracle(t, []retainedFixture{{Method: "orchestration.forceStopThread", Value: result}, {Method: "orchestration.forceStopThread", Error: supersededWire}, {Method: "orchestration.forceStopThread", Error: retainedWire(t, unknown)}})
}
func TestRetainedForceStopReleasingAndLateCompletionDoesNotResurrect(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var attempts atomic.Int32
	e, ctx := fixtureEngine(t, func(context.Context, RunRequest, func(RunEvent) error) error {
		attempts.Add(1)
		close(started)
		<-release
		return nil
	})
	if _, err := e.Dispatch(ctx, sendCommand("one", "one")); err != nil {
		t.Fatal(err)
	}
	<-started
	result, err := e.ForceStopThread(ctx, Object{"threadId": "thread"})
	if err != nil || result["outcome"] != "releasing" {
		close(release)
		t.Fatalf("unjoined runner claimed released: %v %v", result, err)
	}
	e.mu.Lock()
	done := e.runningDone["thread"]
	e.mu.Unlock()
	close(release)
	<-done
	detail, err := e.GetThread(ctx, "thread")
	if err != nil {
		t.Fatal(err)
	}
	if Obj(Arr(Obj(detail["projection"])["runs"])[0])["status"] != "interrupted" || attempts.Load() != 1 {
		t.Fatal("late nil completion resurrected a force-stopped run")
	}
	retainedOracle(t, []retainedFixture{{Method: "orchestration.forceStopThread", Value: result}})
}
func TestRetainedCommandOutputUpdatesSettlementAndUnknownIDs(t *testing.T) {
	e, ctx := fixtureEngine(t, func(context.Context, RunRequest, func(RunEvent) error) error {
		t.Fatal("output query started an agent")
		return nil
	})
	updateRetainedCommand(t, e, "command", "\x1b[31mhello\x1b[0m\n", "running")
	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	frames := make(chan any, 8)
	done := make(chan error, 1)
	go func() {
		done <- e.StreamCommandOutput(streamCtx, "thread", "command", func(value any) error {
			select {
			case frames <- value:
				return nil
			case <-streamCtx.Done():
				return streamCtx.Err()
			}
		})
	}()
	observed := []any{}
	first := retainedFrame(t, frames)
	observed = append(observed, first)
	if first["kind"] != "replace" || first["running"] != true {
		t.Fatal(first)
	}
	output := "\x1b[31mhello\x1b[0m\n你好🌍"
	updateRetainedCommand(t, e, "command", output, "running")
	appendFrame := retainedFrame(t, frames)
	observed = append(observed, appendFrame)
	if appendFrame["kind"] != "append" || appendFrame["text"] != "你好🌍" {
		t.Fatal(appendFrame)
	}
	updateRetainedCommand(t, e, "command", output, "completed")
	last := retainedFrame(t, frames)
	observed = append(observed, last)
	if last["running"] != false || last["kind"] != "replace" || last["text"] != output {
		t.Fatal(last)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	fixtures := []retainedFixture{{Method: "orchestration.subscribeCommandOutput", Frames: observed, ExpectedText: output}}
	for _, target := range []Object{{"threadId": "unknown", "itemId": "command"}, {"threadId": "thread", "itemId": "missing"}} {
		err := e.StreamCommandOutput(ctx, Text(target["threadId"]), Text(target["itemId"]), func(any) error { t.Fatal("unknown command produced a frame"); return nil })
		fixtures = append(fixtures, retainedFixture{Method: "orchestration.subscribeCommandOutput", Error: retainedWire(t, err)})
	}
	retainedOracle(t, fixtures)
}
func TestRetainedCommandBackpressureAndUnicodeBound(t *testing.T) {
	e, ctx := fixtureEngine(t, func(context.Context, RunRequest, func(RunEvent) error) error { return nil })
	updateRetainedCommand(t, e, "command", "start", "running")
	entered, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	var observed []any
	go func() {
		first := true
		done <- e.StreamCommandOutput(ctx, "thread", "command", func(value any) error {
			observed = append(observed, value)
			if first {
				first = false
				close(entered)
				select {
				case <-release:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			return nil
		})
	}()
	<-entered
	for range 24 {
		updateRetainedCommand(t, e, "command", "intermediate", "running")
	}
	final := strings.Repeat("汉🌍", 30000) + "\nactual final tail"
	updateRetainedCommand(t, e, "command", final, "completed")
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if len(observed) != 2 {
		t.Fatalf("slow receiver accumulated %d stale frames", len(observed))
	}
	last := Obj(observed[1])
	text := Text(last["text"])
	if last["running"] != false || last["truncated"] != true || !strings.HasSuffix(text, "actual final tail") || !utf8.ValidString(text) || len(utf16.Encode([]rune(text))) > retainedOutputTailUnits {
		t.Fatalf("bounded final tail invalid: truncated=%v units=%d", last["truncated"], len(utf16.Encode([]rune(text))))
	}
	retainedOracle(t, []retainedFixture{{Method: "orchestration.subscribeCommandOutput", Frames: observed}})
}
func TestRetainedPromptSuggestionNullChangesCancellationAndDeletion(t *testing.T) {
	emitter := make(chan func(RunEvent) error, 1)
	e, ctx := fixtureEngine(t, func(ctx context.Context, _ RunRequest, emit func(RunEvent) error) error {
		emitter <- emit
		<-ctx.Done()
		return ctx.Err()
	})
	if _, err := e.Dispatch(ctx, sendCommand("one", "one")); err != nil {
		t.Fatal(err)
	}
	emitEvent := <-emitter
	streamCtx, cancel := context.WithCancel(ctx)
	frames := make(chan any, 8)
	done := make(chan error, 1)
	go func() {
		done <- e.StreamPromptSuggestion(streamCtx, "thread", func(value any) error {
			select {
			case frames <- value:
				return nil
			case <-streamCtx.Done():
				return streamCtx.Err()
			}
		})
	}()
	observed := []any{}
	select {
	case value := <-frames:
		if value != nil {
			t.Fatal(value)
		}
		observed = append(observed, value)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := emitEvent(RunEvent{Type: "prompt.suggestion", Data: Object{"text": "继续检查 fixture"}}); err != nil {
		t.Fatal(err)
	}
	suggestion := retainedFrame(t, frames)
	observed = append(observed, suggestion)
	if suggestion["runId"] != "run:thread:thread:ordinal:1" || suggestion["text"] != "继续检查 fixture" {
		t.Fatal(suggestion)
	}
	if _, err := e.Dispatch(ctx, Object{"type": "thread.delete", "commandId": "delete", "threadId": "thread"}); err != nil {
		t.Fatal(err)
	}
	select {
	case value := <-frames:
		if value != nil {
			t.Fatal("deleted thread retained a suggestion")
		}
		observed = append(observed, value)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	missingCtx, missingCancel := context.WithCancel(ctx)
	missing := []any{}
	err := e.StreamPromptSuggestion(missingCtx, "unknown", func(value any) error { missing = append(missing, value); missingCancel(); return nil })
	if !errors.Is(err, context.Canceled) || len(missing) != 1 || missing[0] != nil {
		t.Fatal("unknown thread did not preserve original null suggestion semantics")
	}
	retainedOracle(t, []retainedFixture{{Method: "orchestration.subscribePromptSuggestion", Frames: observed}, {Method: "orchestration.subscribePromptSuggestion", Frames: missing}})
}
func TestRetainedOutputSendErrorsAndCancellation(t *testing.T) {
	e, ctx := fixtureEngine(t, func(context.Context, RunRequest, func(RunEvent) error) error { return nil })
	updateRetainedCommand(t, e, "command", "start", "running")
	writeErr := errors.New("receiver disconnected")
	if err := e.StreamCommandOutput(ctx, "thread", "command", func(any) error { return writeErr }); !errors.Is(err, writeErr) {
		t.Fatal("send failure was swallowed")
	}
	cancelCtx, cancel := context.WithCancel(ctx)
	err := e.StreamCommandOutput(cancelCtx, "thread", "command", func(any) error { cancel(); return nil })
	if !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled subscriber did not stop")
	}
	legacy := Object{"type": "command_execution", "nativeItemRef": Object{"driver": "claudeAgent", "nativeId": "legacy", "strength": "strong"}, "startedAt": "2026-10-01T00:00:00Z", "updatedAt": "2026-10-01T00:00:00Z", "output": `{"stdout":"hello","stderr":"warning","interrupted":false}`}
	if text := commandOutputText(legacy); text != "hello\nwarning" {
		t.Fatal(text)
	}
	retainedOracle(t, []retainedFixture{{Method: "commandItemOutput", CommandItem: legacy, ExpectedText: commandOutputText(legacy)}})
}
