package terminal

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func subscriptionFixture(t *testing.T) (*Manager, *session, map[string]any) {
	t.Helper()
	cwd := t.TempDir()
	m, err := New(Config{BaseDir: cwd, Shell: "/bin/sh"})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	close(done)
	s := &session{thread: "subscription-thread", id: "term-1", cwd: cwd, status: "exited", cols: 80, rows: 24, updated: now(), done: done}
	m.mu.Lock()
	m.sessions[key(s.thread, s.id)] = s
	m.mu.Unlock()
	t.Cleanup(func() { _ = m.Close() })
	return m, s, map[string]any{"threadId": s.thread, "terminalId": s.id}
}
func receiveFrame(t *testing.T, ctx context.Context, ch <-chan map[string]any) map[string]any {
	t.Helper()
	select {
	case event, ok := <-ch:
		if !ok {
			t.Fatal("terminal stream ended before all expected events")
		}
		return event
	case <-ctx.Done():
		t.Fatal("terminal frame deadline", ctx.Err())
	}
	return nil
}

func TestSubscriptionTinyBurstWaitsForACKWithoutCountDisconnect(t *testing.T) {
	m, s, p := subscriptionFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	events, err := m.Subscribe(ctx, "terminal.observe", p)
	if err != nil {
		t.Fatal(err)
	}
	// The transport reads one event, writes it, then waits for its Effect ACK.
	frames := make(chan map[string]any)
	acks := make(chan struct{})
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		defer close(frames)
		for {
			select {
			case <-ctx.Done():
				return
			case event, ok := <-events:
				if !ok {
					return
				}
				select {
				case frames <- event:
				case <-ctx.Done():
					return
				}
				select {
				case <-acks:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	initial := receiveFrame(t, ctx, frames)
	if initial["type"] != "snapshot" {
		t.Fatal(initial)
	}
	acks <- struct{}{}
	type expected struct{ kind, data string }
	want := []expected{{"output", "first 中文😀\n"}}
	m.mu.Lock()
	m.publishLocked(s, "output", map[string]any{"data": want[0].data})
	m.mu.Unlock()
	first := receiveFrame(t, ctx, frames)
	// Keep this first output unacknowledged while a legal, small-byte burst arrives.
	m.mu.Lock()
	for i := 0; i < 256; i++ {
		text := fmt.Sprintf("%03d 中文😀\n", i)
		m.publishLocked(s, "output", map[string]any{"data": text})
		want = append(want, expected{"output", text})
		if i == 127 {
			m.publishLocked(s, "activity", map[string]any{"hasRunningSubprocess": false, "label": s.id, "cols": 100, "rows": 30})
			want = append(want, expected{kind: "activity"})
		}
	}
	m.publishLocked(s, "cleared", nil)
	want = append(want, expected{kind: "cleared"})
	m.publishLocked(s, "output", map[string]any{"data": "after clear 中文\n"})
	want = append(want, expected{"output", "after clear 中文\n"})
	m.publishLocked(s, "exited", map[string]any{"exitCode": 0, "exitSignal": nil})
	want = append(want, expected{kind: "exited"})
	m.publishLocked(s, "closed", nil)
	want = append(want, expected{kind: "closed"})
	active := len(m.subs)
	m.mu.Unlock()
	if active != 1 {
		t.Fatalf("small byte burst disconnected ACK-paced subscriber after only 64 queued events: active=%d", active)
	}
	lastSequence := 0
	var combined strings.Builder
	for i, expected := range want {
		event := first
		if i > 0 {
			select {
			case acks <- struct{}{}:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			event = receiveFrame(t, ctx, frames)
		}
		if event["type"] != expected.kind {
			t.Fatalf("event %d: type=%v want=%s", i, event["type"], expected.kind)
		}
		sequence := event["sequence"].(int)
		if sequence != lastSequence+1 {
			t.Fatalf("event order changed: got=%d after=%d", sequence, lastSequence)
		}
		lastSequence = sequence
		if expected.kind == "output" {
			data := event["data"].(string)
			if data != expected.data || !utf8.ValidString(data) {
				t.Fatalf("Unicode output changed at event %d", i)
			}
			combined.WriteString(data)
		}
	}
	cancel()
	select {
	case <-readerDone:
	case <-time.After(5 * time.Second):
		t.Fatal("ACK reader did not stop")
	}
	t.Logf("delivered %d ordered events with %d UTF-8 output bytes while preserving lifecycle events", len(want), combined.Len())
}
