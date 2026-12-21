package checkpoint

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func fixture(t *testing.T, commit bool) (*Manager, string) {
	t.Helper()
	cwd := t.TempDir()
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_AUTHOR_NAME", "Fixture")
	t.Setenv("GIT_AUTHOR_EMAIL", "fixture@localhost.invalid")
	t.Setenv("GIT_COMMITTER_NAME", "Fixture")
	t.Setenv("GIT_COMMITTER_EMAIL", "fixture@localhost.invalid")
	git(t, cwd, "init", "-b", "main")
	if commit {
		write(t, cwd, "tracked.txt", "base\n")
		write(t, cwd, "deleted.txt", "delete me\n")
		write(t, cwd, ".gitignore", "ignored.txt\n")
		git(t, cwd, "add", ".")
		git(t, cwd, "commit", "-m", "base")
	}
	m, e := New(Config{BaseDir: cwd})
	if e != nil {
		t.Fatal(e)
	}
	return m, cwd
}
func git(t *testing.T, cwd string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = cwd
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0")
	b, e := cmd.CombinedOutput()
	if e != nil {
		t.Fatalf("fixture git %s: %v: %s", args[0], e, b)
	}
	return strings.TrimSpace(string(b))
}
func write(t *testing.T, cwd, path, contents string) {
	t.Helper()
	full := filepath.Join(cwd, path)
	if e := os.MkdirAll(filepath.Dir(full), 0755); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(full, []byte(contents), 0644); e != nil {
		t.Fatal(e)
	}
}
func capture(t *testing.T, m *Manager, cwd, run string, phase Phase) Snapshot {
	t.Helper()
	s, e := m.Capture(context.Background(), CaptureInput{Cwd: cwd, ThreadID: "fixture-thread", RunID: run, Phase: phase})
	if e != nil {
		t.Fatal(e)
	}
	return s
}

type state struct {
	head, branch, status, stages string
	index                        []byte
	indexTime                    time.Time
	files                        map[string]string
}

func userState(t *testing.T, cwd string) state {
	t.Helper()
	index := git(t, cwd, "rev-parse", "--path-format=absolute", "--git-path", "index")
	b, e := os.ReadFile(index)
	if e != nil && !errors.Is(e, os.ErrNotExist) {
		t.Fatal(e)
	}
	var modified time.Time
	if st, e := os.Stat(index); e == nil {
		modified = st.ModTime()
	}
	files := map[string]string{}
	e = filepath.WalkDir(cwd, func(path string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if d.IsDir() && d.Name() == ".git" {
			return fs.SkipDir
		}
		if d.IsDir() {
			return nil
		}
		rel, e := filepath.Rel(cwd, path)
		if e != nil {
			return e
		}
		st, e := os.Lstat(path)
		if e != nil {
			return e
		}
		var data []byte
		if st.Mode()&os.ModeSymlink != 0 {
			target, e := os.Readlink(path)
			if e != nil {
				return e
			}
			data = []byte(target)
		} else {
			data, e = os.ReadFile(path)
			if e != nil {
				return e
			}
		}
		files[rel] = fmt.Sprintf("%v:%s", st.Mode(), data)
		return nil
	})
	if e != nil {
		t.Fatal(e)
	}
	return state{head: git(t, cwd, "rev-parse", "--verify", "HEAD"), branch: git(t, cwd, "symbolic-ref", "HEAD"), status: git(t, cwd, "status", "--porcelain=v2", "-z", "--untracked-files=all"), stages: git(t, cwd, "ls-files", "--stage", "-z"), index: b, indexTime: modified, files: files}
}
func assertUnchanged(t *testing.T, cwd string, before state) {
	t.Helper()
	after := userState(t, cwd)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("capture changed user state: head=%v branch=%v index=%v index-mtime=%v stages=%v status=%v files=%v", before.head == after.head, before.branch == after.branch, bytes.Equal(before.index, after.index), before.indexTime.Equal(after.indexTime), before.stages == after.stages, before.status == after.status, reflect.DeepEqual(before.files, after.files))
	}
}
func assertScratchClean(t *testing.T, cwd string) {
	t.Helper()
	common := git(t, cwd, "rev-parse", "--path-format=absolute", "--git-common-dir")
	entries, e := os.ReadDir(filepath.Join(common, scratchName))
	if errors.Is(e, os.ErrNotExist) {
		return
	}
	if e != nil {
		t.Fatal(e)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "capture-") {
			t.Fatalf("scratch capture left behind: %s", entry.Name())
		}
	}
}
func TestCapturePreservesHeadIndexAndDirtyWorktree(t *testing.T) {
	m, cwd := fixture(t, true)
	write(t, cwd, "tracked.txt", "staged version\n")
	git(t, cwd, "add", "tracked.txt")
	write(t, cwd, "tracked.txt", "dirty before\n")
	write(t, cwd, "staged.txt", "staged addition\n")
	git(t, cwd, "add", "staged.txt")
	write(t, cwd, "new 中文.txt", "untracked before\n")
	write(t, cwd, "ignored.txt", "ignored secret\n")
	write(t, cwd, " spaces\t\n.txt ", "odd filename\n")
	if e := os.Remove(filepath.Join(cwd, "deleted.txt")); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink("tracked.txt", filepath.Join(cwd, "link")); e != nil {
		t.Fatal(e)
	}
	stateBefore := userState(t, cwd)
	before := capture(t, m, cwd, "run-1", BeforeRun)
	assertUnchanged(t, cwd, stateBefore)
	if before.Status != "ready" || before.Stat.Count == 0 {
		t.Fatal(before)
	}
	if got := git(t, cwd, "show", before.Commit+":tracked.txt"); got != "dirty before" {
		t.Fatal("snapshot recorded staged contents instead of actual worktree")
	}
	if got := git(t, cwd, "show", before.Commit+":new 中文.txt"); got != "untracked before" {
		t.Fatal(got)
	}
	for _, f := range before.Files {
		if f.Path == "ignored.txt" {
			t.Fatal("ignored file captured")
		}
	}
	write(t, cwd, "tracked.txt", "dirty after\nnew run line\n")
	write(t, cwd, "new 中文.txt", "untracked after\n")
	write(t, cwd, "added.txt", "run addition\n")
	stateAfter := userState(t, cwd)
	after := capture(t, m, cwd, "run-1", AfterRun)
	assertUnchanged(t, cwd, stateAfter)
	diff, e := m.Diff(context.Background(), cwd, before.GitRef, after.GitRef, DiffOptions{ThreadID: "fixture-thread", FromTurnCount: 0, ToTurnCount: 1})
	if e != nil {
		t.Fatal(e)
	}
	if !strings.Contains(diff.Diff, "-dirty before") || !strings.Contains(diff.Diff, "+dirty after") || strings.Contains(diff.Diff, "staged version") || strings.Contains(diff.Diff, "ignored secret") {
		t.Fatal("diff did not compare before and after worktree contents")
	}
	write(t, cwd, "tracked.txt", "changed after settled run\n")
	retry := capture(t, m, cwd, "run-1", AfterRun)
	if retry.Commit != after.Commit {
		t.Fatal("retry overwrote the run checkpoint")
	}
	assertScratchClean(t, cwd)
	ordinal := 1
	projection, e := after.Checkpoint(CheckpointOptions{ScopeID: "scope:fixture", NodeID: "node:fixture", OrdinalWithinScope: 1, AppRunOrdinal: &ordinal})
	if e != nil {
		t.Fatal(e)
	}
	baseline, e := before.Checkpoint(CheckpointOptions{ScopeID: "scope:fixture", NodeID: "node:fixture", OrdinalWithinScope: 0})
	if e != nil {
		t.Fatal(e)
	}
	if path := os.Getenv("CHECKPOINT_WIRE_OUT"); path != "" {
		b, e := json.Marshal(map[string]any{"checkpoint": projection, "baseline": baseline, "turnDiff": diff, "fullThreadDiff": diff})
		if e != nil {
			t.Fatal(e)
		}
		if e = os.WriteFile(path, b, 0600); e != nil {
			t.Fatal(e)
		}
	}
}
func TestUnbornRepositoryAndExplicitMissingErrors(t *testing.T) {
	m, cwd := fixture(t, false)
	write(t, cwd, "new.txt", "before\n")
	git(t, cwd, "add", "new.txt")
	indexPath := git(t, cwd, "rev-parse", "--path-format=absolute", "--git-path", "index")
	indexBefore, e := os.ReadFile(indexPath)
	if e != nil {
		t.Fatal(e)
	}
	before := capture(t, m, cwd, "unborn", BeforeRun)
	write(t, cwd, "new.txt", "after\n")
	after := capture(t, m, cwd, "unborn", AfterRun)
	indexAfter, e := os.ReadFile(indexPath)
	if e != nil {
		t.Fatal(e)
	}
	if !bytes.Equal(indexBefore, indexAfter) || git(t, cwd, "symbolic-ref", "HEAD") != "refs/heads/main" {
		t.Fatal("unborn capture changed index or HEAD")
	}
	cmd := exec.Command("git", "rev-parse", "--verify", "HEAD")
	cmd.Dir = cwd
	if e = cmd.Run(); e == nil {
		t.Fatal("capture created user HEAD")
	}
	if _, e = m.Diff(context.Background(), cwd, before.Commit, after.Commit, DiffOptions{ThreadID: "fixture-thread", ToTurnCount: 1}); e != nil {
		t.Fatal(e)
	}
	_, e = m.Capture(context.Background(), CaptureInput{Cwd: cwd, ThreadID: "fixture-thread", RunID: "no-before", Phase: AfterRun})
	var tagged *Error
	if !errors.As(e, &tagged) || tagged.Tag != "CheckpointBaselineMissingError" {
		t.Fatalf("missing baseline was not explicit: %v", e)
	}
	_, e = m.Capture(context.Background(), CaptureInput{Cwd: t.TempDir(), ThreadID: "fixture-thread", RunID: "no-git", Phase: BeforeRun})
	if !errors.As(e, &tagged) || tagged.Tag != "NotGitRepositoryError" {
		t.Fatalf("nonrepository was not explicit: %v", e)
	}
	_, e = m.Diff(context.Background(), cwd, before.GitRef, RefPrefix+"missing", DiffOptions{ThreadID: "fixture-thread", ToTurnCount: 1})
	if !errors.As(e, &tagged) || tagged.Tag != "CheckpointRefUnavailableError" {
		t.Fatal(e)
	}
	assertScratchClean(t, cwd)
}
func TestSplitIndexAndConcurrentIdempotentCaptures(t *testing.T) {
	m, cwd := fixture(t, true)
	git(t, cwd, "update-index", "--split-index")
	write(t, cwd, "tracked.txt", "split index dirty\n")
	original := userState(t, cwd)
	const n = 4
	out := make(chan Snapshot, n)
	errs := make(chan error, n)
	start := make(chan struct{})
	var group sync.WaitGroup
	for i := 0; i < n; i++ {
		group.Add(1)
		go func() {
			defer group.Done()
			<-start
			s, e := m.Capture(context.Background(), CaptureInput{Cwd: cwd, ThreadID: "fixture-thread", RunID: "concurrent", Phase: BeforeRun})
			if e != nil {
				errs <- e
				return
			}
			out <- s
		}()
	}
	close(start)
	group.Wait()
	close(errs)
	close(out)
	for e := range errs {
		t.Error(e)
	}
	commit := ""
	for s := range out {
		if commit != "" && commit != s.Commit {
			t.Error("concurrent capture did not converge")
		}
		commit = s.Commit
	}
	assertUnchanged(t, cwd, original)
	assertScratchClean(t, cwd)
}
func TestCaptureFailureAndCancellationCleanPrivateIndex(t *testing.T) {
	m, cwd := fixture(t, true)
	write(t, cwd, ".gitattributes", "blocked.txt filter=block\n")
	git(t, cwd, "add", ".gitattributes")
	git(t, cwd, "commit", "-m", "attributes")
	write(t, cwd, "blocked.txt", "cannot hash\n")
	git(t, cwd, "config", "filter.block.required", "true")
	git(t, cwd, "config", "filter.block.clean", "false")
	before := userState(t, cwd)
	_, e := m.Capture(context.Background(), CaptureInput{Cwd: cwd, ThreadID: "fixture-thread", RunID: "failure", Phase: BeforeRun})
	if e == nil {
		t.Fatal("clean-filter failure was hidden")
	}
	assertUnchanged(t, cwd, before)
	assertScratchClean(t, cwd)
	ready := filepath.Join(t.TempDir(), "ready")
	if e = syscall.Mkfifo(ready, 0600); e != nil {
		t.Fatal(e)
	}
	fifo, e := os.OpenFile(ready, os.O_RDWR, 0600)
	if e != nil {
		t.Fatal(e)
	}
	defer fifo.Close()
	script := filepath.Join(t.TempDir(), "filter.sh")
	if e = os.WriteFile(script, []byte("#!/bin/sh\nprintf x > '"+strings.ReplaceAll(ready, "'", "'\\''")+"'\nsleep 60\ncat\n"), 0700); e != nil {
		t.Fatal(e)
	}
	git(t, cwd, "config", "filter.block.clean", "'"+strings.ReplaceAll(script, "'", "'\\''")+"'")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, e := m.Capture(ctx, CaptureInput{Cwd: cwd, ThreadID: "fixture-thread", RunID: "cancelled", Phase: BeforeRun})
		result <- e
	}()
	readyCh := make(chan error, 1)
	go func() { b := make([]byte, 1); _, e := io.ReadFull(fifo, b); readyCh <- e }()
	select {
	case e := <-readyCh:
		if e != nil {
			t.Fatal(e)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("capture filter did not start")
	}
	cancel()
	select {
	case e := <-result:
		if e == nil {
			t.Fatal("cancelled capture succeeded")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("cancelled capture did not stop")
	}
	assertUnchanged(t, cwd, before)
	assertScratchClean(t, cwd)
}
func TestCrashCleanupHelper(t *testing.T) {
	if os.Getenv("CHECKPOINT_CRASH_HELPER") != "1" {
		return
	}
	s, e := acquireScratch(context.Background(), os.Getenv("CHECKPOINT_COMMON_DIR"))
	if e != nil {
		os.Exit(42)
	}
	_ = os.WriteFile(filepath.Join(s.path, "index"), []byte("interrupted private index"), 0600)
	_ = os.WriteFile(filepath.Join(s.path, "index.lock"), []byte("interrupted private lock"), 0600)
	fmt.Fprintln(os.Stdout, s.path)
	os.Exit(41)
}
func TestCrashRecoveryRemovesOnlyInactiveOwnedScratch(t *testing.T) {
	m, cwd := fixture(t, true)
	prior := capture(t, m, cwd, "recovery", BeforeRun)
	common := git(t, cwd, "rev-parse", "--path-format=absolute", "--git-common-dir")
	active, e := acquireScratch(context.Background(), common)
	if e != nil {
		t.Fatal(e)
	}
	defer active.Close()
	if e = os.WriteFile(filepath.Join(active.path, "index"), []byte("active index"), 0600); e != nil {
		t.Fatal(e)
	}
	helper := exec.Command(os.Args[0], "-test.run=^TestCrashCleanupHelper$")
	helper.Env = append(os.Environ(), "CHECKPOINT_CRASH_HELPER=1", "CHECKPOINT_COMMON_DIR="+common)
	b, e := helper.Output()
	var exit *exec.ExitError
	if !errors.As(e, &exit) || exit.ExitCode() != 41 {
		t.Fatalf("crash helper did not exit at checkpoint: %v", e)
	}
	orphan := strings.TrimSpace(string(b))
	if !strings.HasPrefix(orphan, filepath.Join(common, scratchName, "capture-")) {
		t.Fatal("unexpected helper directory")
	}
	original := userState(t, cwd)
	recovered := capture(t, m, cwd, "recovery", BeforeRun)
	if recovered.Commit != prior.Commit {
		t.Fatal("crash recovery changed an existing checkpoint")
	}
	if _, e = os.Stat(orphan); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("orphan index and lock were not cleaned")
	}
	if b, e = os.ReadFile(filepath.Join(active.path, "index")); e != nil || string(b) != "active index" {
		t.Fatal("cleanup removed a live capture")
	}
	assertUnchanged(t, cwd, original)
}
