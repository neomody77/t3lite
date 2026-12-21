package provider

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestNativeSteer(t *testing.T) {
	for driver, scenario := range map[string]string{"codex": "codex-steer", "claudeAgent": "claude-steer"} {
		t.Run(driver, func(t *testing.T) {
			m, req, path := fixture(t, driver, scenario)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			done := make(chan error, 1)
			ready := make(chan struct{})
			starts, ends := 0, 0
			go func() {
				done <- m.Run(ctx, req, func(e Event) {
					switch e.Type {
					case "session.started":
						if err := m.Steer(ctx, req.RunID, Request{Prompt: "early"}); err == nil {
							t.Error("steered before turn started")
						}
					case "turn.started":
						starts++
						if starts == 1 {
							close(ready)
						}
					case "turn.completed":
						ends++
					}
				})
			}()
			select {
			case <-ready:
			case err := <-done:
				t.Fatalf("early exit: %v", err)
			}
			for _, bad := range []Request{{Prompt: "wrong", ThreadID: "other"}, {Prompt: "wrong", ProviderInstanceID: "other"}, {Attachments: []any{map[string]any{"id": "unresolved"}}}} {
				if err := m.Steer(ctx, req.RunID, bad); err == nil {
					t.Fatal("accepted invalid steer")
				}
			}
			firstErr := m.Steer(ctx, req.RunID, Request{Prompt: "first"})
			if driver == "codex" && (firstErr == nil || !strings.Contains(firstErr.Error(), "rejected")) {
				t.Fatalf("rejection: %v", firstErr)
			}
			if driver == "claudeAgent" && firstErr != nil {
				t.Fatalf("Claude response correlation: %v", firstErr)
			}
			err := m.Steer(ctx, req.RunID, Request{Prompt: "second", Context: map[string]any{"note": "extra"}, Attachments: []any{map[string]any{"path": path, "mimeType": "image/png"}}})
			if err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil || starts != 1 || ends != 1 {
				t.Fatalf("run: %v starts=%d ends=%d", err, starts, ends)
			}
			if err := m.Steer(ctx, req.RunID, Request{Prompt: "late"}); err == nil {
				t.Fatal("steered finished run")
			}
			frames := readCapture(t, path)
			last := frames[len(frames)-1]
			prev := frames[len(frames)-2]
			var input any
			if driver == "codex" {
				params := obj(last["params"])
				input = params["input"]
				if len(frames) != 7 || last["method"] != "turn/steer" || prev["method"] != "turn/steer" || prev["id"] == last["id"] || params["threadId"] != "native-thread" || params["expectedTurnId"] != "native-turn" {
					t.Fatal(frames)
				}
			} else {
				input = obj(last["message"])["content"]
				if len(frames) != 4 || last["type"] != "user" || last["priority"] != nil || prev["uuid"] == last["uuid"] || last["session_id"] != "native-session" {
					t.Fatal(frames)
				}
			}
			text := attachmentInputText(t, driver, input)
			if strings.Count(text, "file:///") != 1 || !strings.Contains(text, "image/png") {
				t.Fatalf("missing attachment reference: %v", input)
			}
			for _, value := range []string{"extra", "second"} {
				if !strings.Contains(fmt.Sprint(input), value) {
					t.Fatalf("missing %s in %v", value, input)
				}
			}
		})
	}
}

func TestClaudeSteerRequiresCorrelatedReply(t *testing.T) {
	for _, msg := range []map[string]any{
		{"type": "command_lifecycle", "state": "started", "command_uuid": "steer"},
		{"type": "user", "uuid": "steer", "isReplay": true},
		{"type": "result", "user_message_uuids": []any{"original"}},
	} {
		if claudeAccepted(msg, "steer") {
			t.Fatalf("false confirmation: %v", msg)
		}
	}
	if !claudeAccepted(map[string]any{"type": "result", "user_message_uuid": "original", "user_message_uuids": []any{"original", "steer"}}, "steer") {
		t.Fatal("missed merged reply")
	}
}

func TestSteerDoesNotBlockTurnCompletion(t *testing.T) {
	m, req, _ := fixture(t, "codex", "codex-blocked-steer")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ready := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- m.Run(ctx, req, func(e Event) {
			if e.Type == "turn.started" {
				close(ready)
			}
		})
	}()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("early exit: %v", err)
	}
	if err := m.Steer(ctx, req.RunID, Request{Prompt: strings.Repeat("x", 2<<20)}); !errors.Is(err, ErrSteerUnconfirmed) {
		t.Fatalf("unacknowledged steer: %v", err)
	}
	if err := <-done; err != nil || ctx.Err() != nil {
		t.Fatalf("terminal frame was blocked: %v (%v)", err, ctx.Err())
	}
}

func TestSteerCancellation(t *testing.T) {
	m, req, _ := fixture(t, "codex", "codex-cancel-steer")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	steerCtx, stop := context.WithCancel(ctx)
	defer stop()
	ready := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- m.Run(ctx, req, func(e Event) {
			switch e.Type {
			case "turn.started":
				close(ready)
			case "text.delta":
				stop()
			}
		})
	}()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("early exit: %v", err)
	}
	if err := m.Steer(steerCtx, req.RunID, Request{Prompt: "cancel"}); !errors.Is(err, context.Canceled) || !errors.Is(err, ErrSteerUnconfirmed) {
		t.Fatal(err)
	}
	if err := m.Steer(ctx, req.RunID, Request{Prompt: "next"}); err == nil || !strings.Contains(err.Error(), "turnId") {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// Each fixture waits for all three inputs before replying to any of them.
func TestSteerPipeline(t *testing.T) {
	for _, scenario := range []string{"claude-multi", "codex-multi", "steer-multi", "codex-multi-quit", "codex-multi-cancel"} {
		t.Run(scenario, func(t *testing.T) {
			var m *Manager
			var req Request
			var path string
			switch scenario {
			case "steer-multi":
				m, req, path = acpFixture(t, scenario)
			case "claude-multi":
				m, req, path = fixture(t, "claudeAgent", scenario)
			default:
				m, req, path = fixture(t, "codex", scenario)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			middle, stopMiddle := context.WithCancel(ctx)
			defer stopMiddle()
			cancelMiddle := scenario == "codex-multi-cancel"
			ready := make(chan struct{})
			done := make(chan error, 1)
			go func() {
				done <- m.Run(ctx, req, func(e Event) {
					if cancelMiddle && e.Type == "text.delta" {
						stopMiddle()
					}
					if e.Type == "turn.started" {
						close(ready)
					}
				})
			}()
			select {
			case <-ready:
			case err := <-done:
				t.Fatalf("early exit: %v", err)
			}
			if err := m.Steer(ctx, req.RunID, Request{OnSteerSubmitted: func() { t.Error("submitted invalid input") }}); err == nil {
				t.Fatal("accepted empty steer")
			}
			var results [3]chan error
			for i := range results {
				submitted := make(chan struct{})
				results[i] = make(chan error, 1)
				go func() {
					callCtx := ctx
					if i == 1 {
						callCtx = middle
					}
					results[i] <- m.Steer(callCtx, req.RunID, Request{Prompt: fmt.Sprintf("followup-%d", i), OnSteerSubmitted: func() { close(submitted) }})
				}()
				select {
				case <-submitted:
				case <-ctx.Done():
					t.Fatalf("submission %d stalled", i)
				}
				if i == 1 && cancelMiddle {
					if err := <-results[i]; !errors.Is(err, context.Canceled) || !errors.Is(err, ErrSteerUnconfirmed) {
						t.Fatalf("cancel middle: %v", err)
					}
				}
			}
			quit := scenario == "codex-multi-quit"
			for i, result := range results {
				if i == 1 && cancelMiddle {
					continue
				}
				err := <-result
				if quit {
					if !errors.Is(err, ErrSteerUnconfirmed) {
						t.Errorf("exit %d: %v", i, err)
					}
				} else if i == 1 {
					if err == nil || errors.Is(err, ErrSteerUnconfirmed) {
						t.Errorf("rejection: %v", err)
					}
				} else if err != nil {
					t.Errorf("ack %d: %v", i, err)
				}
			}
			if err := <-done; (err != nil) != quit || ctx.Err() != nil {
				t.Fatalf("run: %v (%v)", err, ctx.Err())
			}
			count := 0
			for _, frame := range readCapture(t, path) {
				text := fmt.Sprint(frame)
				if strings.Contains(text, "followup-") {
					if !strings.Contains(text, fmt.Sprintf("followup-%d", count)) {
						t.Fatalf("out of order: %s", text)
					}
					count++
				}
			}
			if count != len(results) {
				t.Fatalf("captured %d steers", count)
			}
		})
	}
}
