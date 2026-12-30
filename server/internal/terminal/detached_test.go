package terminal

import (
	"context"
	"fmt"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	if len(os.Args) >= 2 && os.Args[1] == InternalPTYRunnerFlag {
		if err := RunPTYRunner(context.Background(), os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func waitForHistory(t *testing.T, m *Manager, threadID, terminalID, needle string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		raw, err := m.Dispatch(context.Background(), "terminal.getSnapshot", map[string]any{
			"threadId":   threadID,
			"terminalId": terminalID,
		})
		if err == nil {
			snap := raw.(map[string]any)
			if strings.Contains(stringValue(snap, "history"), needle) {
				return snap
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %q in terminal history (last=%v, err=%v)", needle, raw, err)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func TestDetachedPTYSurvivesUpgradeAndCleansUpOnClose(t *testing.T) {
	base := t.TempDir()
	cwd := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	m1, err := New(Config{BaseDir: base, RunnerBinary: exe, Shell: "/bin/sh", ShellArgs: []string{"-i"}})
	if err != nil {
		t.Fatal(err)
	}
	opened, err := m1.Dispatch(context.Background(), "terminal.open", map[string]any{
		"threadId":   "thread-1",
		"terminalId": "term-1",
		"cwd":        cwd,
		"cols":       80,
		"rows":       24,
	})
	if err != nil {
		t.Fatal(err)
	}
	pid := intValue(opened.(map[string]any), "pid", 0)
	if pid <= 0 {
		t.Fatalf("expected live shell pid, got %+v", opened)
	}

	if _, err := m1.Dispatch(context.Background(), "terminal.write", map[string]any{
		"threadId":   "thread-1",
		"terminalId": "term-1",
		"data":       "echo BEFORE_UPGRADE\n",
	}); err != nil {
		t.Fatal(err)
	}
	waitForHistory(t, m1, "thread-1", "term-1", "BEFORE_UPGRADE")

	resume, err := m1.TryDrain()
	if err != nil {
		t.Fatalf("expected detached PTY not to block TryDrain: %v", err)
	}
	_ = resume
	if err := m1.CloseForUpgrade(); err != nil {
		t.Fatal(err)
	}

	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("shell pid %d died during CloseForUpgrade: %v", pid, err)
	}

	m2, err := New(Config{BaseDir: base, RunnerBinary: exe, Shell: "/bin/sh", ShellArgs: []string{"-i"}})
	if err != nil {
		t.Fatal(err)
	}
	defer m2.Close()
	if err := m2.Recover(); err != nil {
		t.Fatal(err)
	}

	snap := waitForHistory(t, m2, "thread-1", "term-1", "BEFORE_UPGRADE")
	if gotPID := intValue(snap, "pid", 0); gotPID != pid {
		t.Fatalf("expected recovered shell pid %d, got %d", pid, gotPID)
	}
	if _, err := m2.Dispatch(context.Background(), "terminal.resize", map[string]any{
		"threadId":   "thread-1",
		"terminalId": "term-1",
		"cols":       100,
		"rows":       30,
	}); err != nil {
		t.Fatalf("resize after recover failed: %v", err)
	}
	if _, err := m2.Dispatch(context.Background(), "terminal.write", map[string]any{
		"threadId":   "thread-1",
		"terminalId": "term-1",
		"data":       "echo AFTER_UPGRADE\n",
	}); err != nil {
		t.Fatal(err)
	}
	after := waitForHistory(t, m2, "thread-1", "term-1", "AFTER_UPGRADE")
	if intValue(after, "cols", 0) != 100 || intValue(after, "rows", 0) != 30 {
		t.Fatalf("expected resized dimensions preserved, got %+v", after)
	}
	if err := m2.Close(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); err != nil {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("expected shell pid %d to exit after m2.Close()", pid)
}
