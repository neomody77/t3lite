package provider

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestClaudeEmptyDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var w claudeReplyWait
		w.observeEmpty(map[string]any{"stop_reason": "private-sentinel", "duration_api_ms": float64(10), "num_turns": float64(0), "usage": map[string]any{"output_tokens": float64(0)}}, true)
		start := time.Now()
		time.Sleep(12 * time.Second)
		w.observeEmpty(nil, false)
		<-w.deadline
		if time.Since(start) != 15*time.Second {
			t.Fatal("repeated result extended grace period")
		}
		msg := w.failure("timeout", true).Error()
		for _, field := range []string{"end=timeout", "matched=true", "empty=2", "turns=0", "input_tokens=unknown", "output_tokens=0", "api_ms=10", "stop=unknown"} {
			if !strings.Contains(msg, field) || strings.Contains(msg, "private-sentinel") {
				t.Fatalf("diagnostic field %s: %s", field, msg)
			}
		}
	})
}

func TestClaudeEmptyFollowup(t *testing.T) {
	for _, scenario := range []string{"claude-empty-rejected", "claude-empty-hang"} {
		t.Run(scenario, func(t *testing.T) {
			m, req, _ := fixture(t, "claudeAgent", scenario)
			req.ResumeID = "previous-session"
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			err := m.Run(ctx, req, func(e Event) {
				if e.Type == "turn.completed" {
					t.Error("unexpected success")
				}
			})
			if scenario == "claude-empty-rejected" {
				if err == nil || !strings.Contains(err.Error(), "synthetic failure") {
					t.Fatalf("lost upstream failure: %v", err)
				}
			} else if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("did not honor cancellation: %v", err)
			}
		})
	}
}
