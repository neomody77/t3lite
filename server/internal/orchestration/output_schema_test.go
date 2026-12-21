package orchestration

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

func TestRejectUnsupportedOutputSchemaAtDispatch(t *testing.T) {
	e, ctx := fixtureEngine(t, func(context.Context, RunRequest, func(RunEvent) error) error {
		t.Error("unsupported output request reached the provider")
		return nil
	})
	deep := Object{}
	for range 34 {
		deep = Object{"items": deep}
	}
	for _, tc := range []struct {
		name           string
		schema         any
		prompt, driver string
	}{
		{"null", nil, "answer", "codex"},
		{"invalid type", Object{"type": "bad"}, "answer", "codex"},
		{"large schema", Object{"description": strings.Repeat("a", 32_000)}, "answer", "codex"},
		{"deep schema", deep, "answer", "codex"},
		{"external reference", Object{"properties": Object{"x": Object{"$ref": "https://invalid.invalid/schema"}}}, "answer", "codex"},
		{"file reference", Object{"$ref": "file:///invalid"}, "answer", "codex"},
		{"external dialect", Object{"$schema": "file:///invalid"}, "answer", "codex"},
		{"provider command", Object{}, " /goal task ", "codex"},
		{"unsupported provider", Object{}, "answer", "claudeAgent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := sendCommand(tc.name, tc.name)
			cmd["text"], cmd["outputSchema"] = tc.prompt, tc.schema
			cmd["modelSelection"] = Object{"instanceId": tc.driver, "model": "fixture"}
			if _, err := e.Dispatch(ctx, cmd); err == nil {
				t.Fatal("unsupported output request was queued")
			}
		})
	}
}

func TestOutputSchemaResolvesQueuedProvider(t *testing.T) {
	schema := Object{"type": "object"}
	run := Object{"outputSchema": schema}
	req := RunRequest{ProviderInstanceID: "custom", Instance: Object{"driver": "codex"}, Options: Object{"outputSchema": Object{"type": "string"}}}
	if err := prepareRunOutput(Object{}, &req); err == nil {
		t.Fatal("accepted a model option without a declared schema")
	}
	if err := prepareRunOutput(run, &req); err != nil || !reflect.DeepEqual(req.Options["outputSchema"], schema) {
		t.Fatalf("dispatch schema did not override model option: %v, %v", req.Options, err)
	}
	req.Instance["driver"] = "claudeAgent"
	if err := prepareRunOutput(run, &req); err == nil {
		t.Fatal("queued run switched to an unsupported provider")
	}
}

func TestDispatchOutputSchema(t *testing.T) {
	schema := Object{"type": "object", "properties": Object{"ok": Object{"type": "boolean"}}, "required": []any{"ok"}, "additionalProperties": false}
	for _, tc := range []struct {
		name, text string
		valid      bool
	}{
		{"valid", `{"ok":true}`, true},
		{"plain text", "ordinary answer", false},
		{"wrong type", `{"ok":1}`, false},
		{"extra property", `{"ok":true,"unknown":1}`, false},
		{"trailing text", `{"ok":true} done`, false},
		{"no answer", "", false},
		{"oversized result", `{"ok":true}` + strings.Repeat(" ", maxOutputBytes), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			received := make(chan any, 1)
			e, ctx := fixtureEngine(t, func(_ context.Context, req RunRequest, emit func(RunEvent) error) error {
				received <- req.Options["outputSchema"]
				// Even schema-shaped commentary is not the final answer.
				if err := emit(RunEvent{Type: "text.completed", Data: Object{"itemId": "notes", "text": `{"ok":false}`, "phase": "commentary"}}); err != nil || tc.text == "" {
					return err
				}
				return emit(RunEvent{Type: "text.delta", Data: Object{"itemId": "answer", "delta": tc.text}})
			})
			wake, unsub := e.Store.Subscribe()
			defer unsub()
			cmd := sendCommand("send", "message")
			cmd["outputSchema"] = schema
			if _, err := e.Dispatch(ctx, cmd); err != nil {
				t.Fatal(err)
			}
			p := waitProjection(t, ctx, e, wake, func(p Object) bool { return len(Arr(p["runs"])) > 0 && !isLive(Text(Obj(Arr(p["runs"])[0])["status"])) })
			run := Obj(Arr(p["runs"])[0])
			select {
			case got := <-received:
				if !reflect.DeepEqual(got, schema) {
					t.Errorf("provider received schema %v", got)
				}
			default:
				t.Fatal("provider was not called")
			}
			events, err := e.Store.Events(ctx, 0, "thread", 100)
			if err != nil {
				t.Fatal(err)
			}
			submitted := 0
			for _, ev := range events {
				if ev.Body["type"] == "run.output-submitted" {
					submitted++
					payload := Obj(ev.Body["payload"])
					if payload["runId"] != run["id"] || !reflect.DeepEqual(payload["output"], run["output"]) {
						t.Fatal("submitted event does not match stored output")
					}
				}
			}
			if !tc.valid {
				if run["status"] != "failed" || run["output"] != nil || submitted != 0 {
					t.Errorf("invalid result: status=%v output=%v events=%d", run["status"], run["output"], submitted)
				}
				return
			}
			output := Obj(run["output"])
			if run["status"] != "completed" || submitted != 1 || Text(output["submittedAt"]) == "" || !reflect.DeepEqual(output["value"], Object{"ok": true}) {
				t.Errorf("valid result: status=%v output=%v events=%d", run["status"], output, submitted)
			}
		})
	}
}
