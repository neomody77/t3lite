package orchestration

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestProviderExtensionsDoNotTerminateRun(t *testing.T) {
	for _, tc := range []struct {
		name  string
		event RunEvent
	}{
		{"codex-notification", RunEvent{Type: "provider.notification", Data: Object{"method": "thread/status/changed", "params": Object{"threadId": "native-parent", "status": Object{"type": "active"}, "private": "EXTENSION_RAW_SECRET_SENTINEL"}}}},
		{"opaque-error-shaped-params", RunEvent{Type: "provider.notification", Data: Object{"method": "fixture/telemetry", "params": Object{"status": "failed", "error": Object{"message": "EXTENSION_RAW_SECRET_SENTINEL"}}}}},
		{"claude-system", RunEvent{Type: "provider.notification", Data: Object{"type": "system", "subtype": "init", "private": "EXTENSION_RAW_SECRET_SENTINEL"}}},
		{"retry-warning", RunEvent{Type: "provider.warning", Data: Object{"willRetry": true, "error": Object{"message": "EXTENSION_RAW_SECRET_SENTINEL"}}}},
		{"rate-warning", RunEvent{Type: "provider.warning", Data: Object{"type": "rate_limit_event", "rate_limit_info": Object{"status": "allowed"}, "private": "EXTENSION_RAW_SECRET_SENTINEL"}}},
		{"codex-child", RunEvent{Type: "provider.child_event", Data: Object{"method": "turn/completed", "params": Object{"threadId": "native-child", "turn": Object{"status": "failed"}, "private": "EXTENSION_RAW_SECRET_SENTINEL"}}}},
		{"claude-child", RunEvent{Type: "provider.child_event", Data: Object{"type": "assistant", "parent_tool_use_id": "child-tool", "message": Object{"content": "EXTENSION_RAW_SECRET_SENTINEL"}}}},
		{"claude-tool-progress", RunEvent{Type: "provider.notification", Data: Object{"type": "tool_progress", "tool_use_id": "tool-1", "private": "EXTENSION_RAW_SECRET_SENTINEL"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			e, ctx := fixtureEngine(t, func(ctx context.Context, _ RunRequest, emit func(RunEvent) error) error {
				calls.Add(1)
				if err := emit(RunEvent{Type: "session.started", Data: Object{"nativeThreadId": "native-parent"}}); err != nil {
					return err
				}
				if err := emit(tc.event); err != nil {
					return err
				}
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if err := emit(RunEvent{Type: "text.delta", Data: Object{"delta": "normal completion after extension"}}); err != nil {
					return err
				}
				return emit(RunEvent{Type: "turn.completed", Data: Object{}})
			})
			ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			wake, unsub := e.Store.Subscribe()
			defer unsub()
			if _, err := e.Dispatch(ctx, sendCommand("send-extension", "user-message")); err != nil {
				t.Fatal(err)
			}
			p := waitProjection(t, ctx, e, wake, func(p Object) bool {
				runs := Arr(p["runs"])
				if len(runs) != 1 {
					return false
				}
				status := Text(Obj(runs[0])["status"])
				return status == "completed" || status == "failed" || status == "interrupted"
			})
			if status := Text(Obj(Arr(p["runs"])[0])["status"]); status != "completed" {
				t.Fatalf("extension terminated run: status=%s", status)
			}
			if calls.Load() != 1 {
				t.Fatal("extension replayed Runner")
			}
			found := false
			for _, raw := range Arr(p["messages"]) {
				if Obj(raw)["role"] == "assistant" && Obj(raw)["text"] == "normal completion after extension" {
					found = true
				}
			}
			if !found {
				t.Fatal("normal delta lost after extension")
			}
			events, err := e.Store.Events(ctx, 0, "thread", 4096)
			if err != nil {
				t.Fatal(err)
			}
			fixtures := []Object{{"name": tc.name + "-projection", "projection": p}}
			fixtures = append(fixtures, failureStreamFixtures(tc.name+"-events", events)...)
			serialized, _ := json.Marshal(Object{"projection": p, "events": events})
			if strings.Contains(string(serialized), "EXTENSION_RAW_SECRET_SENTINEL") {
				t.Fatal("raw extension params leaked into state/events")
			}
			if os.Getenv("T3LITE_TS_ORACLE") == "1" {
				failureOracle(t, fixtures)
			}
		})
	}
}

func TestProviderExtensionsPreserveCriticalEventsAndFailures(t *testing.T) {
	release := make(chan struct{})
	e, ctx := fixtureEngine(t, func(ctx context.Context, _ RunRequest, emit func(RunEvent) error) error {
		for _, event := range []RunEvent{
			{Type: "session.started", Data: Object{"nativeThreadId": "native-parent"}},
			{Type: "turn.started", Data: Object{"nativeTurnId": "native-turn"}},
			{Type: "provider.notification", Data: Object{"method": "account/updated", "params": Object{}}},
			{Type: "tool.started", Data: Object{"itemId": "tool-1", "toolName": "fixture-tool", "input": Object{"command": "fixture"}}},
			{Type: "approval.requested", Data: Object{"requestId": "approval-1", "method": "item/commandExecution/requestApproval", "command": "fixture"}},
			{Type: "question.requested", Data: Object{"requestId": "question-1", "questions": []any{Object{"id": "question", "header": "Fixture", "question": "Choose an offline fixture option", "options": []any{}}}}},
		} {
			if err := emit(event); err != nil {
				return err
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-release:
		}
		if err := emit(RunEvent{Type: "tool.completed", Data: Object{"itemId": "tool-1", "toolName": "fixture-tool", "result": "fixture tool result"}}); err != nil {
			return err
		}
		return emit(RunEvent{Type: "error", Data: Object{"message": "real provider failure survives extensions", "failureClass": "provider_error"}})
	})
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	wake, unsub := e.Store.Subscribe()
	defer unsub()
	if _, err := e.Dispatch(ctx, sendCommand("send-critical", "user-message")); err != nil {
		t.Fatal(err)
	}
	p := waitProjection(t, ctx, e, wake, func(p Object) bool {
		return len(Arr(p["runtimeRequests"])) == 2 || Text(Obj(Arr(p["runs"])[0])["status"]) == "failed"
	})
	requests := Arr(p["runtimeRequests"])
	if len(requests) != 2 || Obj(requests[0])["status"] != "pending" || Obj(requests[1])["status"] != "pending" {
		t.Fatal("approval or user-input request was lost or automatically resolved")
	}
	close(release)
	p = waitProjection(t, ctx, e, wake, func(p Object) bool { return Text(Obj(Arr(p["runs"])[0])["status"]) == "failed" })
	tool, errorFound := false, false
	for _, raw := range Arr(p["turnItems"]) {
		item := Obj(raw)
		if item["type"] == "dynamic_tool" && item["status"] == "completed" {
			tool = true
		}
		if item["type"] == "error" && Obj(item["failure"])["message"] == "real provider failure survives extensions" {
			errorFound = true
		}
	}
	if !tool || !errorFound {
		t.Fatal("tool completion or genuine provider failure was swallowed")
	}
	events, err := e.Store.Events(ctx, 0, "thread", 4096)
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv("T3LITE_TS_ORACLE") == "1" {
		failureOracle(t, append([]Object{{"name": "critical-state", "projection": p}}, failureStreamFixtures("critical-events", events)...))
	}
}

func TestUnsupportedCriticalAndMalformedProviderExtensionsFailClosed(t *testing.T) {
	for _, tc := range []struct {
		name  string
		event RunEvent
	}{
		{"unknown-worker-event", RunEvent{Type: "provider.new_critical", Data: Object{}}},
		{"secret-request-not-extension", RunEvent{Type: "secret.requested", Data: Object{}}},
		{"empty-notification", RunEvent{Type: "provider.notification", Data: Object{}}},
		{"malformed-params", RunEvent{Type: "provider.notification", Data: Object{"method": "account/updated", "params": "PRIVATE_EXTENSION_SENTINEL"}}},
		{"misclassified-error", RunEvent{Type: "provider.notification", Data: Object{"method": "error", "params": Object{"error": "PRIVATE_EXTENSION_SENTINEL"}}}},
		{"misclassified-failed", RunEvent{Type: "provider.notification", Data: Object{"method": "turn/failed", "params": Object{}}}},
		{"misclassified-approval", RunEvent{Type: "provider.notification", Data: Object{"method": "item/commandExecution/requestApproval", "params": Object{"requestId": "pending"}}}},
		{"misclassified-tool", RunEvent{Type: "provider.notification", Data: Object{"type": "tool_use", "input": "PRIVATE_EXTENSION_SENTINEL"}}},
		{"misclassified-secret", RunEvent{Type: "provider.notification", Data: Object{"method": "secrets/request", "params": Object{}}}},
		{"misclassified-question", RunEvent{Type: "provider.notification", Data: Object{"method": "item/tool/requestUserInput", "params": Object{}}}},
		{"malformed-tool", RunEvent{Type: "tool.started", Data: Object{"toolName": "missing-native-id"}}},
		{"fatal-warning", RunEvent{Type: "provider.warning", Data: Object{"willRetry": false, "error": "PRIVATE_EXTENSION_SENTINEL"}}},
		{"child-control-not-extension", RunEvent{Type: "provider.child_event", Data: Object{"type": "control_request", "parent_tool_use_id": "child", "request_id": "pending"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, ctx := fixtureEngine(t, func(_ context.Context, _ RunRequest, emit func(RunEvent) error) error { return emit(tc.event) })
			ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			wake, unsub := e.Store.Subscribe()
			defer unsub()
			if _, err := e.Dispatch(ctx, sendCommand("send-bad-extension", "message")); err != nil {
				t.Fatal(err)
			}
			p := waitProjection(t, ctx, e, wake, func(p Object) bool {
				status := Text(Obj(Arr(p["runs"])[0])["status"])
				return status == "failed" || status == "completed"
			})
			if Text(Obj(Arr(p["runs"])[0])["status"]) != "failed" {
				t.Fatal("unsupported critical/malformed event treated as success")
			}
			raw, _ := json.Marshal(p)
			if strings.Contains(string(raw), "PRIVATE_EXTENSION_SENTINEL") {
				t.Fatal("malformed raw payload leaked into failure")
			}
		})
	}
}
