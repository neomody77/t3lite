package checkpoint

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestDiffScopesWhitespaceAndUTF8Truncation(t *testing.T) {
	m, cwd := fixture(t, true)
	write(t, cwd, "nested/code.txt", "value one\n")
	write(t, cwd, "outside.txt", "outside base\n")
	git(t, cwd, "add", ".")
	git(t, cwd, "commit", "-m", "nested fixture")
	nested := filepath.Join(cwd, "nested")
	before := capture(t, m, nested, "scoped", BeforeRun)
	write(t, cwd, "nested/code.txt", "value   one\n")
	write(t, cwd, "outside.txt", "outside must not appear\n")
	after := capture(t, m, nested, "scoped", AfterRun)
	opts := DiffOptions{ThreadID: "fixture-thread", ToTurnCount: 1}
	normal, e := m.Diff(context.Background(), nested, before.Commit, after.Commit, opts)
	if e != nil {
		t.Fatal(e)
	}
	if !strings.Contains(normal.Diff, "a/code.txt") || strings.Contains(normal.Diff, "outside") || strings.Contains(normal.Diff, "nested/code.txt") {
		t.Fatal("diff escaped or failed to anchor cwd")
	}
	opts.IgnoreWhitespace = true
	ignored, e := m.Diff(context.Background(), nested, before.Commit, after.Commit, opts)
	if e != nil || ignored.Diff != "" {
		t.Fatalf("ignoreWhitespace: %#v %v", ignored, e)
	}
	next := capture(t, m, nested, "large", BeforeRun)
	write(t, cwd, "nested/code.txt", strings.Repeat("中文😀\n", 200))
	large := capture(t, m, nested, "large", AfterRun)
	opts.IgnoreWhitespace = false
	opts.MaxOutputBytes = 180
	limited, e := m.Diff(context.Background(), nested, next.Commit, large.Commit, opts)
	if e != nil {
		t.Fatal(e)
	}
	if len(limited.Diff) > 180 || !utf8.ValidString(limited.Diff) || !strings.HasSuffix(limited.Diff, TruncatedMarker) {
		t.Fatalf("invalid capped patch: bytes=%d valid=%v", len(limited.Diff), utf8.ValidString(limited.Diff))
	}
	opts.ThreadID = "another-thread"
	_, e = m.Diff(context.Background(), nested, before.Commit, after.Commit, opts)
	var tagged *Error
	if !errors.As(e, &tagged) || tagged.Category != "checkpoint_scope_mismatch" {
		t.Fatalf("cross-thread checkpoint was accepted: %v", e)
	}
	opts.ThreadID = "fixture-thread"
	_, e = m.Diff(context.Background(), cwd, before.Commit, after.Commit, opts)
	if !errors.As(e, &tagged) || tagged.Category != "checkpoint_scope_mismatch" {
		t.Fatalf("wrong checkpoint cwd was accepted: %v", e)
	}
}

func TestCaptureIgnoresInheritedGitObjectAndIndexSelectors(t *testing.T) {
	m, cwd := fixture(t, true)
	original := userState(t, cwd)
	decoy := t.TempDir()
	t.Setenv("GIT_DIR", filepath.Join(decoy, "not-a-repository"))
	t.Setenv("GIT_WORK_TREE", decoy)
	t.Setenv("GIT_INDEX_FILE", filepath.Join(decoy, "index"))
	t.Setenv("GIT_OBJECT_DIRECTORY", filepath.Join(decoy, "objects"))
	t.Setenv("GIT_ALTERNATE_OBJECT_DIRECTORIES", filepath.Join(decoy, "alternate"))
	capture(t, m, cwd, "selectors", BeforeRun)
	for _, key := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES"} {
		t.Setenv(key, "")
		if e := os.Unsetenv(key); e != nil {
			t.Fatal(e)
		}
	}
	assertUnchanged(t, cwd, original)
	entries, e := os.ReadDir(decoy)
	if e != nil || len(entries) != 0 {
		t.Fatal("capture wrote into inherited Git selector paths")
	}
}
