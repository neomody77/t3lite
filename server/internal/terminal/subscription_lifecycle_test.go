package terminal

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

func capturedSubscription(t *testing.T, m *Manager, ch <-chan map[string]any) *subscription {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	for sub := range m.subs {
		if sub.ch == ch {
			return sub
		}
	}
	t.Fatal("subscription not registered")
	return nil
}
func waitSubscriptionEnd(t *testing.T, ctx context.Context, sub *subscription) {
	t.Helper()
	select {
	case <-sub.done:
	case <-ctx.Done():
		t.Fatal("subscription pump did not stop", ctx.Err())
	}
	sub.mu.Lock()
	defer sub.mu.Unlock()
	if sub.bytes != 0 || len(sub.pending) != 0 {
		t.Fatal("stopped subscription retained its queued events")
	}
}

func TestSubscriptionByteOverflowTerminatesOnlySlowReader(t *testing.T) {
	m, s, p := subscriptionFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	slow, err := m.Subscribe(ctx, "terminal.observe", p)
	if err != nil {
		t.Fatal(err)
	}
	receiveFrame(t, ctx, slow)
	slowSub := capturedSubscription(t, m, slow)
	fast, err := m.Subscribe(ctx, "terminal.observe", p)
	if err != nil {
		t.Fatal(err)
	}
	receiveFrame(t, ctx, fast)
	payload := strings.Repeat("x", 64*1024)
	charged, sent := 0, 0
	overflow := false
	for i := 0; i < 256; i++ {
		m.mu.Lock()
		m.publishLocked(s, "output", map[string]any{"data": fmt.Sprintf("%03d:%s", i, payload)})
		m.mu.Unlock()
		event := receiveFrame(t, ctx, fast)
		if event["type"] != "output" || !strings.HasPrefix(event["data"].(string), fmt.Sprintf("%03d:", i)) {
			t.Fatal("healthy subscriber lost output order")
		}
		charged += eventBytes(event)
		sent++
		slowSub.mu.Lock()
		if slowSub.bytes > slowSub.limit {
			t.Error("queue exceeded its byte limit")
		}
		overflow = slowSub.stopped
		slowSub.mu.Unlock()
		if overflow {
			break
		}
	}
	if !overflow || charged <= DefaultMaxSubscriptionBytes {
		t.Fatalf("slow reader did not terminate on actual byte overflow: events=%d charged=%d", sent, charged)
	}
	// The blocked send may finish one prefix event at the overflow boundary, but
	// retained backlog must be dropped and followed by a schema-valid error.
	errorSeen := false
	for i := 0; i < 2; i++ {
		event := receiveFrame(t, ctx, slow)
		if event["type"] == "error" {
			if event["message"] != subscriptionOverflowMessage || event["threadId"] != s.thread || event["terminalId"] != s.id {
				t.Fatal(event)
			}
			errorSeen = true
			break
		}
		if event["type"] != "output" {
			t.Fatal(event)
		}
	}
	if !errorSeen {
		t.Fatal("byte overflow did not emit an explicit terminal error")
	}
	waitSubscriptionEnd(t, ctx, slowSub)
	if _, ok := <-slow; ok {
		t.Fatal("overflowed stream emitted events after its terminal error")
	}
	m.mu.Lock()
	m.publishLocked(s, "closed", nil)
	active := len(m.subs)
	m.mu.Unlock()
	if event := receiveFrame(t, ctx, fast); event["type"] != "closed" {
		t.Fatal("healthy subscriber lost lifecycle event")
	}
	if active != 1 {
		t.Fatal("overflow affected healthy subscriber")
	}
	t.Logf("isolated slow reader at %d charged bytes across %d events; healthy reader stayed ordered", charged, sent)
}

func TestSubscriptionCancellationAndManagerCloseReleaseBlockedPumps(t *testing.T) {
	m, s, p := subscriptionFixture(t)
	deadline, cancelDeadline := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelDeadline()
	ctx, cancel := context.WithCancel(deadline)
	events, err := m.Subscribe(ctx, "terminal.observe", p)
	if err != nil {
		t.Fatal(err)
	}
	receiveFrame(t, deadline, events)
	sub := capturedSubscription(t, m, events)
	m.mu.Lock()
	for i := 0; i < 200; i++ {
		m.publishLocked(s, "output", map[string]any{"data": "queued 中文"})
	}
	m.mu.Unlock()
	cancel()
	waitSubscriptionEnd(t, deadline, sub)
	// Close also stops an overflowed pump removed from Manager.subs while it is
	// waiting to deliver its explicit error to an abandoned reader.
	abandoned, err := m.Subscribe(deadline, "terminal.observe", p)
	if err != nil {
		t.Fatal(err)
	}
	receiveFrame(t, deadline, abandoned)
	abandonedSub := capturedSubscription(t, m, abandoned)
	m.mu.Lock()
	m.publishLocked(s, "output", map[string]any{"data": strings.Repeat("z", DefaultMaxSubscriptionBytes+1)})
	m.mu.Unlock()
	closed := make(chan struct{})
	go func() { _ = m.Close(); close(closed) }()
	select {
	case <-closed:
	case <-deadline.Done():
		t.Fatal("Manager.Close blocked behind slow subscriber")
	}
	waitSubscriptionEnd(t, deadline, abandonedSub)
	if _, ok := <-abandoned; ok {
		t.Fatal("closed manager left a delivery channel open")
	}
}

func TestMetadataSmallBurstUsesByteBudgetAndStopsOnClose(t *testing.T) {
	m, s, _ := subscriptionFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	events, err := m.Subscribe(ctx, "subscribeTerminalMetadata", nil)
	if err != nil {
		t.Fatal(err)
	}
	if initial := receiveFrame(t, ctx, events); initial["type"] != "snapshot" {
		t.Fatal(initial)
	}
	sub := capturedSubscription(t, m, events)
	m.mu.Lock()
	for i := 0; i < 200; i++ {
		m.publishLocked(s, "activity", map[string]any{"hasRunningSubprocess": false, "label": s.id, "cols": 80, "rows": 24})
	}
	m.mu.Unlock()
	for i := 0; i < 200; i++ {
		if event := receiveFrame(t, ctx, events); event["type"] != "upsert" {
			t.Fatal(event)
		}
	}
	if err = m.Close(); err != nil {
		t.Fatal(err)
	}
	waitSubscriptionEnd(t, ctx, sub)
}

func TestRealPTYLongPATHCommandSurvivesACKPauseAndClose(t *testing.T) {
	cwd := t.TempDir()
	argsFile := filepath.Join(cwd, "git-args")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" > \"$PTY_ARGS_FILE\"\nprintf '%s\\n' '__LONG_PATH_中文_DONE__'\n"
	if err := os.WriteFile(filepath.Join(cwd, "git"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	ready := make(chan struct{})
	startup := make(chan struct{})
	var startupOnce sync.Once
	var once sync.Once
	var observed strings.Builder
	var outputEvents atomic.Int32
	m, err := New(Config{BaseDir: cwd, Shell: "/bin/sh", ShellArgs: []string{"-i"}, Emit: func(event map[string]any) {
		if event["type"] == "output" {
			outputEvents.Add(1)
			observed.WriteString(event["data"].(string))
			if strings.Contains(observed.String(), "fixture> ") {
				startupOnce.Do(func() { close(startup) })
			}
			if strings.Contains(observed.String(), "__LONG_PATH_中文_DONE__") {
				once.Do(func() { close(ready) })
			}
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	p := map[string]any{"threadId": "long-command-thread", "terminalId": "term-1", "cwd": cwd, "cols": 80, "rows": 24, "env": map[string]any{"HOME": cwd, "ENV": "", "PS1": "fixture> ", "PTY_ARGS_FILE": argsFile}}
	events, err := m.Subscribe(ctx, "terminal.attach", p)
	if err != nil {
		t.Fatal(err)
	}
	initial := receiveFrame(t, ctx, events)
	sequence := initial["snapshot"].(map[string]any)["sequence"].(int)
	select {
	case <-startup:
	case <-ctx.Done():
		t.Fatal("fixture shell did not initialize", ctx.Err())
	}
	command := "PATH=" + strings.Repeat("/fixture-dir:", 128) + ". git --version\n"
	if len(command) <= 1024 {
		t.Fatal("regression command was shortened")
	}
	p["data"] = command
	invoke(t, m, "terminal.write", p)
	// Hold the snapshot's ACK while the PTY executes the entire original long
	// command. The out-of-band manager callback observes progress independently.
	select {
	case <-ready:
	case <-ctx.Done():
		t.Fatal("long command did not execute while renderer awaited ACK", ctx.Err())
	}
	invoke(t, m, "terminal.close", p)
	var output strings.Builder
	for {
		event := receiveFrame(t, ctx, events)
		if event["type"] == "error" {
			t.Fatalf("legal command burst was disconnected: %v", event["message"])
		}
		if got := event["sequence"].(int); got != sequence+1 {
			t.Fatalf("real PTY event order changed: %d after %d", got, sequence)
		}
		sequence++
		if event["type"] == "output" {
			data := event["data"].(string)
			if !utf8.ValidString(data) {
				t.Fatal("PTY output lost Unicode boundary")
			}
			output.WriteString(data)
		}
		if event["type"] == "closed" {
			break
		}
	}
	if !strings.Contains(output.String(), "__LONG_PATH_中文_DONE__") {
		t.Fatal("PTY lost command output before close")
	}
	args, err := os.ReadFile(argsFile)
	if err != nil || strings.TrimSpace(string(args)) != "--version" {
		t.Fatal("agent-owned fixture CLI did not receive the unchanged business args")
	}
	t.Logf("long PATH command bytes=%d; real PTY output events=%d; output bytes=%d; CLI args=%q", len(command), outputEvents.Load(), output.Len(), strings.TrimSpace(string(args)))
}
