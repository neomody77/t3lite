package provider

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func backgroundClaudeFixture(t *testing.T, scenario string) (*Manager, Request) {
	t.Helper()
	m, req, _ := fixture(t, "claudeAgent", scenario)
	const cli = `#!/bin/sh
set -eu
IFS= read -r prompt
printf '%s\n' '{"type":"system","subtype":"init","session_id":"bg-session"}'
case " $* " in
  *" --resume bg-session "*)
    printf '%s\n' '{"type":"assistant","message":{"id":"follow","content":[{"type":"text","text":"Follow-up answer"}]}}' \
      '{"type":"result","subtype":"success","result":"Follow-up answer"}'
    exit 0 ;;
esac
for id in a b; do
  cat <<JSON
{"type":"assistant","message":{"id":"launch-$id","content":[{"type":"tool_use","name":"Agent","id":"$id","input":{"description":"Check $id","prompt":"Inspect $id","run_in_background":true}}]}}
{"type":"system","subtype":"task_started","task_type":"local_agent","is_backgrounded":true,"task_id":"task-$id","tool_use_id":"$id"}
{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"$id","content":"Agent launched"}]},"tool_use_result":{"status":"async_launched","agentId":"task-$id","isAsync":true}}
JSON
done
cat <<'JSON'
{"type":"assistant","message":{"id":"parent","content":[{"type":"text","text":"Agents started"}]}}
{"type":"result","subtype":"success","session_id":"bg-session","result":"Agents started"}
{"type":"system","subtype":"task_progress","task_id":"task-a","last_tool_name":"Read"}
JSON
if [ "$T3_PROVIDER_TEST_SCENARIO" = steer ]; then
  IFS= read -r steer
  case "$steer" in *'Include both reports'*) ;; *) exit 42 ;; esac
  uuid=${steer#*'"uuid":"'}
  uuid=${uuid%%'"'*}
  [ -n "$uuid" ] && [ "$uuid" != "$steer" ] || exit 43
  cat <<JSON
{"type":"assistant","user_message_uuid":"$uuid","message":{"id":"steered","content":[{"type":"text","text":"Including both"}]}}
{"type":"result","subtype":"success","user_message_uuid":"$uuid","session_id":"bg-session","result":"Including both"}
JSON
fi
if [ "$T3_PROVIDER_TEST_SCENARIO" = cancel ]; then
  IFS= read -r interrupt
  exit 0
fi
cat <<'JSON'
{"type":"system","subtype":"task_notification","task_id":"task-a","status":"completed","result":"Report A"}
{"type":"system","subtype":"task_notification","task_id":"task-a","status":"completed","result":"Report A"}
{"type":"system","subtype":"task_progress","task_id":"task-b","last_tool_name":"Bash"}
{"type":"system","subtype":"task_notification","task_id":"task-b","status":"completed","result":"Report B"}
JSON
if [ "$T3_PROVIDER_TEST_SCENARIO" = idle ]; then
  IFS= read -r unexpected
  printf '%s\n' '{"type":"result","subtype":"error_during_execution","is_error":true,"result":"unexpected input"}'
  exit 1
fi
cat <<'JSON'
{"type":"assistant","message":{"id":"summary","content":[{"type":"text","text":"Combined summary"}]}}
{"type":"result","subtype":"success","session_id":"bg-session","result":"Combined summary"}
JSON
`
	path := filepath.Join(req.Cwd, "background-cli")
	if err := os.WriteFile(path, []byte(cli), 0700); err != nil {
		t.Fatal(err)
	}
	req.Instance["config"].(map[string]any)["binaryPath"] = path
	return m, req
}

func backgroundEvents(got *[]string) func(Event) {
	return func(e Event) {
		id, _ := e.Data["id"].(string)
		switch e.Type {
		case "turn.started", "turn.interrupted", "error":
			*got = append(*got, e.Type)
		case "subagent.started":
			*got = append(*got, "start "+id)
		case "subagent.progress":
			if label, _ := e.Data["progress"].(string); label == "Read" || label == "Bash" {
				*got = append(*got, id+" "+label)
			}
		case "subagent.completed":
			status, _ := e.Data["status"].(string)
			result, _ := e.Data["result"].(string)
			*got = append(*got, id+" "+status+" "+result)
		case "text.delta":
			*got = append(*got, e.Data["delta"].(string))
		case "turn.completed":
			result, _ := e.Data["result"].(string)
			*got = append(*got, "done "+result)
		}
	}
}

func TestClaudeBackgroundAgentsSteer(t *testing.T) {
	m, req := backgroundClaudeFixture(t, "steer")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var got []string
	record := backgroundEvents(&got)
	ready := make(chan struct{}, 1)
	done := make(chan error, 1)
	go func() {
		done <- m.Run(ctx, req, func(e Event) {
			record(e)
			if e.Type == "subagent.progress" && e.Data["progress"] == "Read" {
				ready <- struct{}{}
			}
		})
	}()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("turn ended before steer: %q, err = %v", got, err)
	}
	steerErr := m.Steer(ctx, req.RunID, Request{Prompt: "Include both reports"})
	if steerErr != nil {
		cancel()
	}
	err := <-done
	want := []string{"turn.started", "start a", "start b", "Agents started", "a Read", "Including both", "a completed Report A", "b Bash", "b completed Report B", "Combined summary", "done Combined summary"}
	if steerErr != nil || err != nil || !slices.Equal(got, want) {
		t.Fatalf("steer = %v, events = %q, want %q; run = %v", steerErr, got, want, err)
	}
}

func TestClaudeBackgroundAgentsWaitForSummary(t *testing.T) {
	m, req := backgroundClaudeFixture(t, "complete")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var got []string
	emit := backgroundEvents(&got)
	want := []string{"turn.started", "start a", "start b", "Agents started", "a Read", "a completed Report A", "b Bash", "b completed Report B", "Combined summary", "done Combined summary"}
	if err := m.Run(ctx, req, emit); err != nil || !slices.Equal(got, want) {
		t.Fatalf("background events = %q, want %q; err = %v", got, want, err)
	}
	got = nil
	req.RunID, req.ResumeID, req.Prompt = "run-2", "bg-session", "Follow up"
	want = []string{"turn.started", "Follow-up answer", "done Follow-up answer"}
	if err := m.Run(ctx, req, emit); err != nil || !slices.Equal(got, want) {
		t.Fatalf("follow-up events = %q, want %q; err = %v", got, want, err)
	}
}

func TestClaudeBackgroundAgentsIdleAfterNotifications(t *testing.T) {
	m, req := backgroundClaudeFixture(t, "idle")
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	var results []string
	err := m.Run(ctx, req, backgroundEvents(&results))
	want := []string{"turn.started", "start a", "start b", "Agents started", "a Read", "a completed Report A", "b Bash", "b completed Report B", "done Agents started"}
	if err != nil || !slices.Equal(results, want) {
		t.Fatalf("idle CLI results = %q, want %q; err = %v", results, want, err)
	}
}

func TestClaudeBackgroundAgentsCancel(t *testing.T) {
	m, req := backgroundClaudeFixture(t, "cancel")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var terminals []string
	err := m.Run(ctx, req, func(e Event) {
		switch e.Type {
		case "subagent.progress":
			if e.Data["progress"] == "Read" {
				cancel()
			}
		case "subagent.completed":
			terminals = append(terminals, e.Data["id"].(string)+" "+e.Data["status"].(string))
		case "turn.completed", "turn.interrupted", "error":
			terminals = append(terminals, e.Type)
		}
	})
	slices.Sort(terminals)
	if !errors.Is(err, context.Canceled) || !slices.Equal(terminals, []string{"a interrupted", "b interrupted", "turn.interrupted"}) {
		t.Fatalf("cancelled while agents pending: terminals = %q, err = %v", terminals, err)
	}
}
