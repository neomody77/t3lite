package terminal

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"
)

func terminalFixture(t *testing.T) (*Manager, map[string]any) {
	t.Helper()
	cwd := t.TempDir()
	m, e := New(Config{BaseDir: cwd, Shell: "/bin/sh", ShellArgs: []string{"-i"}})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = m.Close() })
	return m, map[string]any{"threadId": "fixture-thread", "terminalId": "term-1", "cwd": cwd, "env": map[string]any{"HOME": cwd, "ENV": ""}, "cols": 80, "rows": 24}
}
func invoke(t *testing.T, m *Manager, method string, p map[string]any) any {
	t.Helper()
	v, e := m.Dispatch(context.Background(), method, p)
	if e != nil {
		t.Fatalf("%s: %v", method, e)
	}
	return v
}
func eventUntil(t *testing.T, ctx context.Context, ch <-chan map[string]any, predicate func(map[string]any) bool) map[string]any {
	t.Helper()
	for {
		select {
		case <-ctx.Done():
			t.Fatalf("terminal event deadline: %v", ctx.Err())
		case event, ok := <-ch:
			if !ok {
				t.Fatal("terminal subscription closed")
			}
			if predicate(event) {
				return event
			}
		}
	}
}
func TestDrainGuardsTerminalOpenAndAttachAcrossProviderResolution(t *testing.T) {
	m, p := terminalFixture(t)
	p["providerInstanceId"] = "fixture"
	calls := 0
	m.config.ResolveProviderEnvironment = func(_ context.Context, _ string, env map[string]string) (map[string]string, bool, error) {
		calls++
		if _, err := m.TryDrain(); err == nil {
			t.Fatal("drained during launch")
		}
		return env, true, nil
	}
	invoke(t, m, "terminal.open", p)
	if _, err := m.TryDrain(); err == nil {
		t.Fatal("drained with a running PTY")
	}
	invoke(t, m, "terminal.close", p)
	resume, err := m.TryDrain()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Dispatch(t.Context(), "terminal.open", p); err == nil {
		t.Fatal("open bypassed drain")
	}
	if _, err := m.Subscribe(t.Context(), "terminal.attach", p); err == nil || calls != 1 {
		t.Fatal("attach bypassed drain")
	}
	resume()
	if _, err := m.Subscribe(t.Context(), "terminal.attach", p); err != nil || calls != 2 {
		t.Fatalf("attach after resume: %v", err)
	}
}

func TestPTYUnicodeResizeSnapshotAndCleanup(t *testing.T) {
	m, p := terminalFixture(t)
	p["env"].(map[string]any)["PS1"] = "__PTY_IDLE_PROMPT__ "
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	rpc, cancelRPC := context.WithCancel(context.Background())
	value, e := m.Dispatch(rpc, "terminal.open", p)
	if e != nil {
		t.Fatal(e)
	}
	cancelRPC()
	snapshot := value.(map[string]any)
	pid := snapshot["pid"].(int)
	if snapshot["status"] != "running" || snapshot["cols"] != 80 {
		t.Fatal(snapshot)
	}
	ch, e := m.Subscribe(ctx, "terminal.observe", p)
	if e != nil {
		t.Fatal(e)
	}
	initial := <-ch
	if initial["type"] != "snapshot" {
		t.Fatal(initial)
	}
	p["cols"], p["rows"] = 104, 37
	invoke(t, m, "terminal.resize", p)
	eventUntil(t, ctx, ch, func(e map[string]any) bool { return e["type"] == "activity" && e["cols"] == 104 && e["rows"] == 37 })
	p["data"] = "stty -echo\nprintf '%s\\n' '中文输入输出'; stty size; printf '__DONE__\\n'\n"
	invoke(t, m, "terminal.write", p)
	var output strings.Builder
	lastSequence := 0
	eventUntil(t, ctx, ch, func(e map[string]any) bool {
		if seq, ok := e["sequence"].(int); ok {
			if seq <= lastSequence {
				t.Errorf("out of order sequence: %d after %d", seq, lastSequence)
			}
			lastSequence = seq
		}
		if e["type"] == "output" {
			data := e["data"].(string)
			if !utf8.ValidString(data) {
				t.Error("invalid UTF-8 output")
			}
			output.WriteString(data)
		}
		_, afterDone, done := strings.Cut(output.String(), "\r\n__DONE__\r\n")
		return done && strings.Contains(afterDone, "__PTY_IDLE_PROMPT__ ")
	})
	if !strings.Contains(output.String(), "中文输入输出\r\n") || !strings.Contains(output.String(), "37 104\r\n") {
		t.Fatalf("PTY output missing Chinese or resized geometry: %q", output.String())
	}
	history := invoke(t, m, "terminal.getSnapshot", p).(map[string]any)["history"].(string)
	if !strings.Contains(history, "中文输入输出") {
		t.Fatal("history lost Unicode")
	}
	invoke(t, m, "terminal.clear", p)
	eventUntil(t, ctx, ch, func(e map[string]any) bool { return e["type"] == "cleared" })
	if invoke(t, m, "terminal.getSnapshot", p).(map[string]any)["history"] != "" {
		t.Fatal("clear retained history")
	}
	invoke(t, m, "terminal.close", p)
	eventUntil(t, ctx, ch, func(e map[string]any) bool { return e["type"] == "closed" })
	if e := syscall.Kill(pid, 0); !errors.Is(e, syscall.ESRCH) {
		t.Fatalf("owned shell still exists after close: %v", e)
	}
}

func TestExplicitOpenReplacesChangedLaunchContextOnly(t *testing.T) {
	m, p := terminalFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	p["stopOnSettle"] = true
	env := p["env"].(map[string]any)
	env["T3_TEST_VALUE"] = "first"
	current := invoke(t, m, "terminal.open", p).(map[string]any)
	delete(p, "stopOnSettle")
	ch, err := m.Subscribe(ctx, "terminal.observe", p)
	if err != nil {
		t.Fatal(err)
	}
	checkShell := func(value string) {
		t.Helper()
		p["data"] = `printf 'actual=%s/%s\n' "${PWD##*/}" "$T3_TEST_VALUE"` + "\n"
		invoke(t, m, "terminal.write", p)
		var output strings.Builder
		eventUntil(t, ctx, ch, func(event map[string]any) bool {
			if event["type"] == "output" {
				output.WriteString(event["data"].(string))
			}
			return strings.Contains(output.String(), "actual="+filepath.Base(p["cwd"].(string))+"/"+value)
		})
	}
	replace := func() {
		t.Helper()
		pid := current["pid"].(int)
		current = invoke(t, m, "terminal.open", p).(map[string]any)
		if current["pid"] == pid || current["cwd"] != p["cwd"] || current["history"] != "" {
			t.Fatalf("expected fresh shell, got %v", current)
		}
		if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
			t.Fatalf("previous shell still exists: %v", err)
		}
	}
	checkShell("first")
	p["cwd"] = t.TempDir()
	if attached := invoke(t, m, "terminal.attach", p).(map[string]any)["snapshot"].(map[string]any); attached["pid"] != current["pid"] {
		t.Fatal("attach replaced running shell")
	}
	replace()
	checkShell("first")
	env["T3_TEST_VALUE"] = "second"
	replace()
	checkShell("second")
	p["worktreePath"] = t.TempDir()
	replace()
	checkShell("second")
	delete(p, "worktreePath")
	same := invoke(t, m, "terminal.open", p).(map[string]any)
	if same["pid"] != current["pid"] || same["worktreePath"] != current["worktreePath"] {
		t.Fatal("omitted worktree changed launch context")
	}
	p["worktreePath"] = nil
	replace()
	m.StopOnSettle("fixture-thread")
	if _, err := m.Dispatch(ctx, "terminal.getSnapshot", p); err == nil {
		t.Fatal("replacement lost stopOnSettle")
	}
}

func TestAttachMetadataExitAndValidation(t *testing.T) {
	m, p := terminalFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	metadata, e := m.Subscribe(ctx, "subscribeTerminalMetadata", nil)
	if e != nil {
		t.Fatal(e)
	}
	if initial := <-metadata; initial["type"] != "snapshot" {
		t.Fatal(initial)
	}
	ch, e := m.Subscribe(ctx, "terminal.attach", p)
	if e != nil {
		t.Fatal(e)
	}
	if initial := <-ch; initial["type"] != "snapshot" {
		t.Fatal(initial)
	}
	eventUntil(t, ctx, metadata, func(e map[string]any) bool { return e["type"] == "upsert" })
	p["data"] = "exit 7\n"
	invoke(t, m, "terminal.write", p)
	exit := eventUntil(t, ctx, ch, func(e map[string]any) bool { return e["type"] == "exited" })
	if exit["exitCode"] != 7 {
		t.Fatal(exit)
	}
	p["resume"] = true
	p["restartIfNotRunning"] = true
	resumed, e := m.Subscribe(ctx, "terminal.attach", p)
	if e != nil {
		t.Fatal(e)
	}
	attached := receiveFrame(t, ctx, resumed)["snapshot"].(map[string]any)
	if attached["status"] != "exited" || attached["exitCode"] != 7 || attached["pid"] != nil {
		t.Fatal("resume restarted exited terminal")
	}
	_, e = m.Dispatch(context.Background(), "terminal.write", p)
	var tagged *Error
	if !errors.As(e, &tagged) || tagged.Tag != "TerminalNotRunningError" {
		t.Fatalf("expected tagged not-running error, got %v", e)
	}
	p["resume"] = false
	restarted := invoke(t, m, "terminal.attach", p).(map[string]any)["snapshot"].(map[string]any)
	if restarted["status"] != "running" || restarted["history"] != "" {
		t.Fatalf("explicit restart failed: %v", restarted)
	}
	p["terminalId"] = "unknown"
	_, e = m.Dispatch(context.Background(), "terminal.observe", p)
	if !errors.As(e, &tagged) || tagged.Tag != "TerminalSessionLookupError" {
		t.Fatalf("expected unknown-session error, got %v", e)
	}
}
func TestStopOnSettleClosesOnlyOptedInPTYs(t *testing.T) {
	m, p := terminalFixture(t)
	p["stopOnSettle"] = true
	invoke(t, m, "terminal.open", p)
	delete(p, "stopOnSettle")
	invoke(t, m, "terminal.attach", p)
	m.mu.Lock()
	stopped := m.sessions[key("fixture-thread", "term-1")].done
	m.mu.Unlock()
	p["terminalId"] = "keep"
	invoke(t, m, "terminal.open", p)
	p["threadId"] = "other"
	p["stopOnSettle"] = true
	invoke(t, m, "terminal.open", p)

	m.StopOnSettle("fixture-thread")
	select {
	case <-stopped:
	default:
		t.Fatal("opted-in PTY still running after settlement")
	}
	invoke(t, m, "terminal.getSnapshot", p)
	p["threadId"] = "fixture-thread"
	invoke(t, m, "terminal.getSnapshot", p)
	p["terminalId"] = "term-1"
	if _, err := m.Dispatch(context.Background(), "terminal.getSnapshot", p); err == nil {
		t.Fatal("settlement retained opted-in session")
	}

	p["threadId"] = "other"
	p["terminalId"] = "keep"
	p["stopOnSettle"] = false
	invoke(t, m, "terminal.attach", p)
	m.StopOnSettle("other")
	invoke(t, m, "terminal.getSnapshot", p)
}

func TestCloseThreadPreventsResumeOnlyForItsSessions(t *testing.T) {
	m, p := terminalFixture(t)
	p["resume"], p["restartIfNotRunning"] = true, true
	attach := func() map[string]any {
		t.Helper()
		return invoke(t, m, "terminal.attach", p).(map[string]any)
	}
	p["threadId"] = "other"
	other := attach()["snapshot"].(map[string]any)["pid"]
	p["threadId"] = "fixture-thread"
	ids := []string{"term-1", "term-2"}
	for _, id := range ids {
		p["terminalId"] = id
		if frame := attach(); frame["type"] != "snapshot" {
			t.Fatalf("unknown terminal did not recover on resume: %v", frame)
		}
	}
	m.CloseThread("fixture-thread")
	for _, id := range ids {
		p["terminalId"] = id
		if frame := attach(); frame["type"] != "closed" || frame["terminalId"] != id {
			t.Fatalf("closed thread resumed: %v", frame)
		}
	}
	p["threadId"], p["terminalId"] = "other", "term-1"
	if attach()["snapshot"].(map[string]any)["pid"] != other {
		t.Fatal("closing a thread replaced another thread's shell")
	}
}

func TestRetainedHistoryBoundaries(t *testing.T) {
	for _, tc := range []struct {
		history string
		limit   int
		want    string
	}{{"abc中文", 5, "文"}, {"hello\x1b[31mred", 6, "red"}, {"hello\x1b]title\aok", 5, "ok"}, {"hello\x1bPdata\x1b\\ok", 5, "ok"}, {"abc", 0, ""}} {
		if got := retainHistory(tc.history, tc.limit); got != tc.want {
			t.Errorf("retain %q (%d): got %q want %q", tc.history, tc.limit, got, tc.want)
		}
	}
}
