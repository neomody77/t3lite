package orchestration

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf16"

	"t3lite.local/server/internal/store"
)

func failureOracle(t *testing.T, fixtures []Object) {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	directory := filepath.Dir(file)
	evidence := os.Getenv("T3_FAILURE_EVIDENCE_DIR")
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
	command := exec.Command("node", filepath.Join(directory, "testdata", "failure-oracle.mjs"), path)
	command.Dir = filepath.Clean(filepath.Join(directory, "../../..", "clients", "web"))
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("original failure codec: %v\n%.7000s", err, output)
	}
}
func failureStreamFixtures(name string, events []store.Event) []Object {
	out := []Object{}
	for _, event := range events {
		if event.Kind == "domain" {
			out = append(out, Object{"name": fmt.Sprintf("%s-%d", name, event.Sequence), "stream": Object{"kind": "event", "sequence": event.Sequence, "event": event.Body}})
		}
	}
	return out
}
func failureRaw(t *testing.T, base string) Object {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(base, "userdata", "go-state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	out := Object{}
	for _, table := range []string{"records", "events", "outbox", "receipts"} {
		rows, err := db.Query("SELECT * FROM " + table + " ORDER BY 1")
		if err != nil {
			t.Fatal(err)
		}
		columns, _ := rows.Columns()
		records := []any{}
		for rows.Next() {
			values := make([]any, len(columns))
			refs := make([]any, len(columns))
			for i := range values {
				refs[i] = &values[i]
			}
			if err = rows.Scan(refs...); err != nil {
				t.Fatal(err)
			}
			records = append(records, values)
		}
		if err = rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
		out[table] = records
	}
	return out
}
func failureOpen(t *testing.T, base string) (*Engine, context.Context, context.CancelFunc) {
	t.Helper()
	db, err := store.Open(base)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	return New(db), ctx, cancel
}
func failureClose(t *testing.T, e *Engine, cancel context.CancelFunc) {
	t.Helper()
	cancel()
	e.Wait()
	if err := e.Store.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestFailedTurnRunnerLiveReplaySnapshotRestart(t *testing.T) {
	full := "Codex turn failed: UI-COPY-BEGIN\n" + strings.Repeat("中文错误 🌏 English complete error line.\n", 20) + "UI-COPY-END"
	overflow := "UI-COPY-BEGIN\n" + strings.Repeat("中英文错误 😀 preserve every detail.\n", 220) + "UI-COPY-END"
	cases := []struct {
		name, message string
		data          Object
		plain         bool
		class         string
	}{
		{name: "historical-shape", message: full, plain: true, class: "provider_error"},
		{name: "structured-top-level", message: full, data: Object{"failureClass": "usage_limit", "code": "quota", "retryable": true, "resetAt": "2026-12-14T00:00:00Z"}, class: "usage_limit"},
		{name: "structured-nested-overflow", message: overflow, data: Object{"failure": Object{"class": "transport_error", "message": overflow, "code": "  EPIPE  ", "retryable": false, "resetAt": nil}}, class: "transport_error"},
		{name: "empty", message: "", data: Object{}, class: "unknown"},
	}
	fixtures := []Object{}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := t.TempDir()
			e, ctx, cancel := failureOpen(t, base)
			closed := false
			t.Cleanup(func() {
				if !closed {
					failureClose(t, e, cancel)
				}
			})
			if _, err := e.MutateProject(ctx, Object{"type": "project.create", "commandId": "project", "projectId": "project", "workspaceRoot": t.TempDir(), "title": "Failure fixture"}); err != nil {
				t.Fatal(err)
			}
			if _, err := e.Dispatch(ctx, Object{"type": "thread.create", "commandId": "thread", "threadId": "thread", "projectId": "project", "title": "Failure fixture", "modelSelection": Object{"instanceId": "codex", "model": "fixture"}}); err != nil {
				t.Fatal(err)
			}
			var calls atomic.Int32
			e.Runner = func(_ context.Context, _ RunRequest, emit func(RunEvent) error) error {
				calls.Add(1)
				if err := emit(RunEvent{Type: "notice", Data: Object{"title": "Native notice without message"}}); err != nil {
					return err
				}
				if tc.plain {
					return errors.New(tc.message)
				}
				data := Object{}
				for k, v := range tc.data {
					data[k] = v
				}
				data["message"] = tc.message
				return emit(RunEvent{Type: "error", Data: data})
			}
			wake, unsubscribe := e.Store.Subscribe()
			defer unsubscribe()
			live := make(chan []store.Event, 1)
			go func() {
				events := []store.Event{}
				cursor := int64(0)
				for {
					next, err := e.Store.Events(ctx, cursor, "thread", 512)
					if err != nil {
						return
					}
					found := false
					for _, event := range next {
						cursor = event.Sequence
						events = append(events, event)
						if Obj(event.Body["payload"])["type"] == "error" {
							found = true
						}
					}
					if found {
						live <- events
						return
					}
					select {
					case <-ctx.Done():
						return
					case <-wake:
					}
				}
			}()
			if err := e.Start(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := e.Dispatch(ctx, sendCommand("send", "message")); err != nil {
				t.Fatal(err)
			}
			var events []store.Event
			select {
			case events = <-live:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			projection := coreProjection(t, e)
			var errorItem Object
			for _, v := range Arr(projection["turnItems"]) {
				item := Obj(v)
				if item["type"] == "error" {
					errorItem = item
				}
			}
			if errorItem == nil {
				t.Fatal("Runner failure produced no error item")
			}
			failure := Obj(errorItem["failure"])
			if failure["class"] != tc.class {
				t.Fatalf("metadata lost: %#v", failure)
			}
			if tc.plain && (failure["code"] != nil || failure["retryable"] != nil) {
				t.Fatalf("invented metadata: %#v", failure)
			}
			if tc.name == "structured-top-level" && (failure["code"] != "quota" || failure["retryable"] != true || failure["resetAt"] != "2026-12-14T00:00:00Z") {
				t.Fatal(failure)
			}
			if len(utf16.Encode([]rune(Text(failure["message"])))) > 4096 {
				t.Fatal("unbounded failure")
			}
			if tc.message != "" && errorItem["message"] != tc.message {
				t.Fatal("raw message changed")
			}
			detail, err := e.GetThread(ctx, "thread")
			if err != nil {
				t.Fatal(err)
			}
			fixtures = append(fixtures, Object{"name": tc.name + "-snapshot", "projection": projection, "fullMessage": tc.message, "stream": Object{"kind": "snapshot", "snapshotSequence": detail["snapshotSequence"], "projection": projection}})
			fixtures = append(fixtures, failureStreamFixtures(tc.name+"-live", events)...)
			replay, err := e.Store.Events(ctx, 0, "thread", 4096)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(replay, events) {
				t.Fatal("live and replay differ")
			}
			fixtures = append(fixtures, failureStreamFixtures(tc.name+"-replay", replay)...)
			failureClose(t, e, cancel)
			closed = true
			before := failureRaw(t, base)
			e2, ctx2, cancel2 := failureOpen(t, base)
			defer failureClose(t, e2, cancel2)
			e2.Runner = func(context.Context, RunRequest, func(RunEvent) error) error {
				calls.Add(1)
				return errors.New("must not run")
			}
			if err = e2.Start(ctx2); err != nil {
				t.Fatal(err)
			}
			restart := coreProjection(t, e2)
			again, err := e2.Store.Events(ctx2, 0, "thread", 4096)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(replay, again) || !reflect.DeepEqual(projection, restart) {
				t.Fatal("restart changed outputs")
			}
			if calls.Load() != 1 {
				t.Fatal("restarted provider")
			}
			if !reflect.DeepEqual(before, failureRaw(t, base)) {
				t.Fatal("read/restart mutated persisted rows")
			}
			fixtures = append(fixtures, Object{"name": tc.name + "-restart", "projection": restart, "fullMessage": tc.message})
			fixtures = append(fixtures, failureStreamFixtures(tc.name+"-restart", again)...)
		})
	}
	failureOracle(t, fixtures)
}

func TestFailedTurnLegacyReadOnlyAndExplicitOverflowRepair(t *testing.T) {
	base := t.TempDir()
	e, ctx, cancel := failureOpen(t, base)
	defer func() { failureClose(t, e, cancel) }()
	if _, err := e.MutateProject(ctx, Object{"type": "project.create", "commandId": "project", "projectId": "project", "workspaceRoot": t.TempDir(), "title": "Legacy"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Dispatch(ctx, Object{"type": "thread.create", "commandId": "thread", "threadId": "thread", "projectId": "project", "title": "Legacy", "modelSelection": Object{"instanceId": "codex", "model": "fixture"}}); err != nil {
		t.Fatal(err)
	}
	coreSend(t, e, ctx, "legacy", "input", false)
	// Produce the baseline through the real Engine execution path first.
	e.Runner = func(context.Context, RunRequest, func(RunEvent) error) error {
		return errors.New("Codex turn failed: UI-COPY-BEGIN 中文 legacy error UI-COPY-END")
	}
	e.execute(ctx, "thread", coreRunID(1))
	fixtures := []Object{}
	legacyID := ""
	long := "UI-COPY-BEGIN\n" + strings.Repeat("完整中英文 😀 error detail\n", 300) + "UI-COPY-END"
	_, err := e.Store.Update(ctx, "", nil, func(tx *store.Tx) (any, error) {
		p, err := tx.Get("thread", "thread")
		if err != nil {
			return nil, err
		}
		item := find(p, "turnItems", "item:error:"+coreRunID(1))
		legacyID = Text(item["id"])
		delete(item, "failure")
		for _, row := range Arr(p["visibleTurnItems"]) {
			if Obj(Obj(row)["item"])["id"] == legacyID {
				Obj(row)["item"] = item
			}
		}
		if err = tx.Put("thread", "thread", p); err != nil {
			return nil, err
		}
		_, err = tx.Emit("thread", "domain", Object{"id": "legacy-error-event", "threadId": "thread", "occurredAt": Now(), "type": "turn-item.updated", "payload": item})
		return nil, err
	})
	if err != nil {
		t.Fatal(err)
	}
	var rawBefore Object
	var sequence int64
	if err = e.Store.View(ctx, func(tx *store.Tx) error {
		rawBefore, err = tx.Get("thread", "thread")
		sequence = tx.Sequence()
		return err
	}); err != nil {
		t.Fatal(err)
	}
	rawRowsBefore := failureRaw(t, base)
	projection := coreProjection(t, e)
	events, err := e.Store.Events(ctx, 0, "thread", 4096)
	if err != nil {
		t.Fatal(err)
	}
	fixtures = append(fixtures, Object{"name": "legacy-missing-failure-projection", "projection": projection})
	fixtures = append(fixtures, failureStreamFixtures("legacy-replay", events)...)
	if err = e.Store.View(ctx, func(tx *store.Tx) error {
		after, err := tx.Get("thread", "thread")
		if !reflect.DeepEqual(rawBefore, after) || tx.Sequence() != sequence {
			t.Error("read normalization mutated legacy rows")
		}
		if find(after, "turnItems", legacyID)["failure"] != nil {
			t.Error("raw legacy failure unexpectedly rewritten")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if count, err := e.Store.RepairLegacyFailureDetails(ctx); err != nil || count != 0 {
		t.Fatalf("ordinary error caused migration: %d %v", count, err)
	}
	if !reflect.DeepEqual(rawRowsBefore, failureRaw(t, base)) {
		t.Fatal("legacy reads rewrote raw SQL rows")
	}
	failureClose(t, e, cancel)
	e, ctx, cancel = failureOpen(t, base)
	restarted := coreProjection(t, e)
	restartedEvents, err := e.Store.Events(ctx, 0, "thread", 4096)
	if err != nil || !reflect.DeepEqual(projection, restarted) || !reflect.DeepEqual(events, restartedEvents) {
		t.Fatal("legacy restart changed output", err)
	}
	if !reflect.DeepEqual(rawRowsBefore, failureRaw(t, base)) {
		t.Fatal("legacy restart rewrote raw SQL rows")
	}
	fixtures = append(fixtures, Object{"name": "legacy-restart", "projection": restarted})
	fixtures = append(fixtures, failureStreamFixtures("legacy-restart", restartedEvents)...)
	// The optional overflow-only repair appends an actual new sequence and archives
	// the original record. No provider work is generated or replayed.
	_, err = e.Store.Update(ctx, "", nil, func(tx *store.Tx) (any, error) {
		p, err := tx.Get("thread", "thread")
		if err != nil {
			return nil, err
		}
		item := find(p, "turnItems", legacyID)
		item["message"] = long
		for _, row := range Arr(p["visibleTurnItems"]) {
			if Obj(Obj(row)["item"])["id"] == legacyID {
				Obj(row)["item"] = item
			}
		}
		if err = tx.Put("thread", "thread", p); err != nil {
			return nil, err
		}
		_, err = tx.Emit("thread", "domain", Object{"id": "legacy-overflow-event", "threadId": "thread", "occurredAt": Now(), "type": "turn-item.updated", "payload": item})
		return nil, err
	})
	if err != nil {
		t.Fatal(err)
	}
	beforeEvents, err := e.Store.Events(ctx, 0, "thread", 4096)
	if err != nil {
		t.Fatal(err)
	}
	effectsBefore, err := e.Store.Effects(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rawBeforeRepair := failureRaw(t, base)
	if count, err := e.Store.RepairLegacyFailureDetails(ctx); err != nil || count != 1 {
		t.Fatalf("repair: %d %v", count, err)
	}
	if count, err := e.Store.RepairLegacyFailureDetails(ctx); err != nil || count != 0 {
		t.Fatalf("repair not idempotent: %d %v", count, err)
	}
	afterEvents, err := e.Store.Events(ctx, 0, "thread", 4096)
	if err != nil {
		t.Fatal(err)
	}
	if len(afterEvents) != len(beforeEvents)+1 || !reflect.DeepEqual(beforeEvents, afterEvents[:len(beforeEvents)]) {
		t.Fatal("repair changed original event identities")
	}
	if afterEvents[len(afterEvents)-1].Sequence <= beforeEvents[len(beforeEvents)-1].Sequence {
		t.Fatal("repair invented a duplicate sequence")
	}
	effectsAfter, err := e.Store.Effects(ctx)
	if err != nil || !reflect.DeepEqual(effectsBefore, effectsAfter) {
		t.Fatal("repair changed outbox", err)
	}
	if err = e.Store.View(ctx, func(tx *store.Tx) error {
		audits, err := tx.List("failure-compat-audit")
		if err != nil {
			return err
		}
		if len(audits) != 1 || !strings.Contains(Text(audits[0]["originalBody"]), "UI-COPY-END") || find(Obj(audits[0]["originalProjection"]), "turnItems", legacyID)["message"] != long {
			t.Error("original projection not auditable")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	rawAfterRepair := failureRaw(t, base)
	oldRows := rawBeforeRepair["events"].([]any)
	newRows := rawAfterRepair["events"].([]any)
	if len(newRows) != len(oldRows)+1 || !reflect.DeepEqual(oldRows, newRows[:len(oldRows)]) || !reflect.DeepEqual(rawBeforeRepair["outbox"], rawAfterRepair["outbox"]) || !reflect.DeepEqual(rawBeforeRepair["receipts"], rawAfterRepair["receipts"]) {
		t.Fatal("repair altered original raw events, outbox, or receipts")
	}
	fixtures = append(fixtures, Object{"name": "legacy-overflow-repaired", "projection": coreProjection(t, e), "fullMessage": long})
	fixtures = append(fixtures, failureStreamFixtures("legacy-overflow-replay", afterEvents)...)
	failureClose(t, e, cancel)
	e, ctx, cancel = failureOpen(t, base)
	if count, err := e.Store.RepairLegacyFailureDetails(ctx); err != nil || count != 0 {
		t.Fatalf("repair repeated after restart: %d %v", count, err)
	}
	if !reflect.DeepEqual(rawAfterRepair, failureRaw(t, base)) {
		t.Fatal("restarted repair changed raw rows")
	}
	fixtures = append(fixtures, Object{"name": "legacy-overflow-restart", "projection": coreProjection(t, e), "fullMessage": long})
	failureOracle(t, fixtures)
}

func TestFailedTurnFailureNullEmptyUTF16AndCapturedFrame(t *testing.T) {
	fixtures := []Object{}
	cases := []struct {
		name     string
		data     Object
		fallback string
		expected Object
	}{
		{"nested-partial-metadata", Object{"failure": Object{"class": "permission_error"}, "message": "denied", "code": "EACCES", "retryable": true}, "", Object{"class": "permission_error", "message": "denied", "code": "EACCES", "retryable": true}},
		{"null", Object{"failure": nil}, "", Object{"class": "unknown", "code": nil, "retryable": nil}},
		{"js-blank-bom", Object{"message": string(rune(0xfeff)) + " \t\n" + string(rune(0xfeff)), "code": string(rune(0xfeff))}, "", Object{"message": "The run failed without an error message.", "code": nil}},
		{"js-nonblank-u0085", Object{"message": "\u0085", "code": "\u0085"}, "", Object{"message": "\u0085", "code": "\u0085"}},
		{"empty", Object{"failure": Object{"message": "  ", "code": " ", "retryable": "false", "resetAt": "invalid", "class": "invalid"}}, "actual 中文 error", Object{"message": "actual 中文 error", "class": "unknown", "code": nil, "retryable": nil}},
		{"utf16-exact", Object{"message": strings.Repeat("😀", 2048)}, "", Object{"message": strings.Repeat("😀", 2048)}},
		{"utf16-overflow", Object{"message": strings.Repeat("😀", 2049), "code": strings.Repeat("😀", 65)}, "", nil},
		{"trim", Object{"failure": Object{"class": "validation_error", "message": " \nactual error\t ", "code": "  invalid_input  ", "retryable": false, "resetAt": nil}}, "", Object{"message": "actual error", "code": "invalid_input", "retryable": false, "resetAt": nil}},
	}
	for _, tc := range cases {
		dataBefore, _ := json.Marshal(tc.data)
		failure := store.NormalizeProviderFailure(tc.data, tc.fallback)
		after, _ := json.Marshal(tc.data)
		if string(dataBefore) != string(after) {
			t.Fatal("normalization mutated input")
		}
		fixtures = append(fixtures, Object{"name": tc.name, "failure": failure, "expected": tc.expected})
	}
	// This is the actual Android-captured failing known event, not a reconstruction.
	if capture := os.Getenv("T3_FAILURE_CAPTURE_PATH"); capture != "" {
		raw, err := os.ReadFile(capture)
		if err != nil {
			t.Fatal(err)
		}
		var root Object
		if err = json.Unmarshal(raw, &root); err != nil {
			t.Fatal(err)
		}
		stream := Obj(Arr(Obj(root["frame"])["values"])[0])
		event := Obj(stream["event"])
		message := Obj(event["payload"])["message"]
		normalized := store.NormalizeDomainEvent(event)
		if Obj(Obj(normalized["payload"])["failure"])["message"] != message {
			t.Fatal("captured error text changed")
		}
		stream["event"] = normalized
		fixtures = append(fixtures, Object{"name": "actual-android-captured-frame", "stream": stream})
	}
	failureOracle(t, fixtures)
}
