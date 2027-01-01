package provider

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestClaudeShouldRotateSession(t *testing.T) {
	base := t.TempDir()
	proj := filepath.Join(base, "projects", "-tmp-work")
	if err := os.MkdirAll(proj, 0o700); err != nil {
		t.Fatal(err)
	}

	smallID := "small-session"
	if err := os.WriteFile(filepath.Join(proj, smallID+".jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if rotate, _ := claudeShouldRotateSession(base, smallID); rotate {
		t.Fatal("small session must not rotate")
	}

	// Non-claude driver never rotates.
	if rotate, _ := ShouldRotateSession(map[string]any{"driver": "codex"}, smallID); rotate {
		t.Fatal("codex driver must not rotate")
	}
	// Invalid session id never rotates.
	if rotate, _ := claudeShouldRotateSession(base, "../escape"); rotate {
		t.Fatal("invalid session id must not rotate")
	}

	// Oversized JSONL triggers rotation.
	bigID := "big-session"
	bigPath := filepath.Join(proj, bigID+".jsonl")
	f, err := os.Create(bigPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(claudeRotateMaxSessionBytes + 1); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	_ = f.Close()
	if rotate, reason := claudeShouldRotateSession(base, bigID); !rotate || reason == "" {
		t.Fatalf("expected oversized session to rotate, got rotate=%t reason=%q", rotate, reason)
	}

	// Too many subagent files triggers rotation even when JSONL is small.
	subID := "sub-session"
	if err := os.WriteFile(filepath.Join(proj, subID+".jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	subDir := filepath.Join(proj, subID, "subagents")
	if err := os.MkdirAll(subDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for i := 0; i <= claudeRotateMaxSubagents; i++ {
		if err := os.WriteFile(filepath.Join(subDir, fmt.Sprintf("a-%d.jsonl", i)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if rotate, reason := claudeShouldRotateSession(base, subID); !rotate || reason == "" {
		t.Fatalf("expected subagent-heavy session to rotate, got rotate=%t reason=%q", rotate, reason)
	}
}
