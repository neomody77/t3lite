package orchestration

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"t3lite.local/server/internal/store"
)

type gitTrimFixture struct {
	engine            *Engine
	cwd, base, marker string
	cancel            context.CancelFunc
	history           Object
	disk              map[string]string
}

func gitTrimDisk(t *testing.T, root string) map[string]string {
	t.Helper()
	files := map[string]string{}
	if err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		st, err := d.Info()
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		relative, _ := filepath.Rel(root, path)
		files[relative] = fmt.Sprintf("%v:%d:%s", st.Mode(), st.ModTime().UnixNano(), data)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return files
}
func gitTrimProjection(t *testing.T, e *Engine) Object {
	t.Helper()
	detail, err := e.GetThread(context.Background(), "git-trim-thread")
	if err != nil {
		t.Fatal(err)
	}
	return Obj(detail["projection"])
}
func gitTrimLegacyState(t *testing.T, e *Engine) Object {
	t.Helper()
	p := gitTrimProjection(t, e)
	out := Object{"checkpointScopes": p["checkpointScopes"], "checkpoints": p["checkpoints"], "node": find(p, "nodes", "historical-root"), "run": find(p, "runs", "historical-run")}
	err := e.Store.View(context.Background(), func(tx *store.Tx) error {
		value, err := tx.Get(CheckpointRunRecordKind, "historical-run")
		out["record"] = value
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}
func newGitTrimFixture(t *testing.T, allowCLI bool) *gitTrimFixture {
	t.Helper()
	f := &gitTrimFixture{cwd: t.TempDir(), base: t.TempDir(), marker: filepath.Join(t.TempDir(), "git-calls")}
	bin := t.TempDir()
	exit := "87"
	if allowCLI {
		exit = "0"
	}
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$T3LITE_GIT_SENTINEL_FILE\"\nexit " + exit + "\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("T3LITE_GIT_SENTINEL_FILE", f.marker)
	for path, data := range map[string]string{"code.txt": "existing dirty worktree\n", ".git/HEAD": "ref: refs/heads/preserved\n", ".git/index": "existing user index", ".git/refs/heads/preserved": "historical-commit\n", ".git/refs/t3/checkpoints/historical": "historical-checkpoint-ref\n", ".git/worktrees/existing/gitdir": "existing checkout\n"} {
		target := filepath.Join(f.cwd, path)
		if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	db, err := store.Open(f.base)
	if err != nil {
		t.Fatal(err)
	}
	e := New(db)
	f.engine = e
	ctx := context.Background()
	if _, err = e.MutateProject(ctx, Object{"type": "project.create", "commandId": "trim-project", "projectId": "trim-project", "workspaceRoot": f.cwd, "title": "Fixture"}); err != nil {
		t.Fatal(err)
	}
	if _, err = e.Dispatch(ctx, Object{"type": "thread.create", "commandId": "trim-thread", "threadId": "git-trim-thread", "projectId": "trim-project", "title": "Fixture", "modelSelection": Object{"instanceId": "codex", "model": "fixture"}}); err != nil {
		t.Fatal(err)
	}
	_, err = db.Update(ctx, "", nil, func(tx *store.Tx) (any, error) {
		p, err := tx.Get("thread", "git-trim-thread")
		if err != nil {
			return nil, err
		}
		node := newNode("historical-root", "git-trim-thread", "historical-run", "historical-root", "root_turn")
		node["status"] = "completed"
		node["completedAt"] = "2026-01-01T00:00:00Z"
		node["checkpointScopeId"] = "historical-scope"
		node["nativeItemRef"] = Object{"driver": "codex", "nativeId": "preserved-native-node", "strength": "strong"}
		upsert(p, "nodes", node)
		upsert(p, "runs", Object{"id": "historical-run", "threadId": "git-trim-thread", "ordinal": 1, "rootNodeId": "historical-root", "status": "completed", "checkpointId": "historical-checkpoint", "requestedAt": "2026-01-01T00:00:00Z", "completedAt": "2026-01-01T00:00:00Z"})
		p["checkpointScopes"] = []any{Object{"id": "historical-scope", "threadId": "git-trim-thread", "nodeId": "historical-root", "cwd": f.cwd, "kind": "root_run"}}
		p["checkpoints"] = []any{Object{"id": "historical-checkpoint", "threadId": "git-trim-thread", "scopeId": "historical-scope", "runId": "historical-run", "ref": "refs/t3/checkpoints/historical", "ordinalWithinScope": 1, "status": "ready", "files": []any{Object{"path": "code.txt", "kind": "modified", "additions": 1, "deletions": 0}}, "capturedAt": "2026-01-01T00:00:00Z"}}
		if err = tx.Put(CheckpointRunRecordKind, "historical-run", Object{"threadId": "git-trim-thread", "runId": "historical-run", "cwd": f.cwd, "state": "ready", "afterState": "working", "beforeRef": "refs/t3/checkpoints/old-before", "projectionBaselineId": "historical-checkpoint"}); err != nil {
			return nil, err
		}
		for _, id := range []string{"old-checkpoint-pending", "old-checkpoint-working"} {
			if err = tx.Enqueue(id, CheckpointAfterEffectKind, Object{"threadId": "git-trim-thread", "runId": "historical-run", "cwd": f.cwd}); err != nil {
				return nil, err
			}
		}
		return nil, persist(tx, p)
	})
	if err != nil {
		t.Fatal(err)
	}
	if claimed, err := db.ClaimEffect(ctx, "old-checkpoint-working"); err != nil || !claimed {
		t.Fatal(err)
	}
	f.history = gitTrimLegacyState(t, e)
	f.disk = gitTrimDisk(t, f.cwd)
	t.Cleanup(func() {
		if f.cancel != nil {
			f.cancel()
			f.engine.Wait()
		}
		_ = f.engine.Store.Close()
	})
	return f
}
func gitTrimStart(t *testing.T, f *gitTrimFixture, runner Runner) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	f.cancel = cancel
	f.engine.Runner = runner
	if err := f.engine.Start(ctx); err != nil {
		t.Fatal(err)
	}
}
func gitTrimSendAndWait(t *testing.T, e *Engine, id string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	wake, unsubscribe := e.Store.Subscribe()
	defer unsubscribe()
	if _, err := e.Dispatch(ctx, Object{"type": "message.dispatch", "commandId": id, "threadId": "git-trim-thread", "messageId": id, "text": "fixture", "attachments": []any{}, "dispatchMode": Object{"type": "queue_after_active"}}); err != nil {
		t.Fatal(err)
	}
	for {
		p := gitTrimProjection(t, e)
		for _, v := range Arr(p["runs"]) {
			r := Obj(v)
			if r["userMessageId"] == id && (r["status"] == "completed" || r["status"] == "failed") {
				if r["status"] != "completed" {
					t.Fatal("fixture runner failed")
				}
				if r["checkpointId"] != nil {
					t.Fatal("new run acquired a Git checkpoint")
				}
				return
			}
		}
		select {
		case <-wake:
		case <-ctx.Done():
			t.Fatal("run did not complete", ctx.Err())
		}
	}
}
func gitTrimAssertPreserved(t *testing.T, f *gitTrimFixture) {
	t.Helper()
	if !reflect.DeepEqual(f.history, gitTrimLegacyState(t, f.engine)) {
		t.Fatal("agent lifecycle rewrote historical checkpoint projection or stored capture record")
	}
	if !reflect.DeepEqual(f.disk, gitTrimDisk(t, f.cwd)) {
		t.Fatal("agent lifecycle changed existing user repository/index/worktree bytes or mtimes")
	}
	effects, err := f.engine.Store.Effects(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	states := map[string]string{}
	for _, effect := range effects {
		if effect.Kind == CheckpointAfterEffectKind {
			states[effect.ID] = effect.Status
		}
	}
	if !reflect.DeepEqual(states, map[string]string{"old-checkpoint-pending": "pending", "old-checkpoint-working": "working"}) {
		t.Fatalf("legacy capture effects were executed or rewritten: %#v", states)
	}
}

func TestAgentRunsAndRestartDoNotInvokeGitOrRewriteCheckpointHistory(t *testing.T) {
	f := newGitTrimFixture(t, false)
	var calls atomic.Int32
	runner := func(_ context.Context, _ RunRequest, emit func(RunEvent) error) error {
		calls.Add(1)
		return emit(RunEvent{Type: "text.delta", Data: Object{"delta": "fixture complete"}})
	}
	gitTrimStart(t, f, runner)
	gitTrimSendAndWait(t, f.engine, "normal-run")
	gitTrimAssertPreserved(t, f)
	f.cancel()
	f.engine.Wait()
	if err := f.engine.Store.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(f.base)
	if err != nil {
		t.Fatal(err)
	}
	f.engine = New(db)
	gitTrimStart(t, f, runner)
	gitTrimSendAndWait(t, f.engine, "run-after-restart")
	gitTrimAssertPreserved(t, f)
	if calls.Load() != 2 {
		t.Fatalf("provider replayed unexpectedly: %d calls", calls.Load())
	}
	if _, err = os.Stat(f.marker); !os.IsNotExist(err) {
		t.Fatal("engine spawned Git before/after an agent run or during recovery")
	}
	if path := os.Getenv("T3LITE_GIT_TRIM_ORCHESTRATION_EVIDENCE"); path != "" {
		body, _ := json.MarshalIndent(Object{"runnerCalls": calls.Load(), "gitCalls": 0, "legacyProjectionPreserved": true, "legacyEffects": Object{"old-checkpoint-pending": "pending", "old-checkpoint-working": "working"}, "repositoryBytesAndMtimesPreserved": true}, "", "  ")
		if err = os.WriteFile(path, body, 0600); err != nil {
			t.Fatal(err)
		}
	}
}
func TestAgentCanStillInvokeGitCLIDirectly(t *testing.T) {
	f := newGitTrimFixture(t, true)
	gitTrimStart(t, f, func(ctx context.Context, req RunRequest, _ func(RunEvent) error) error {
		command := exec.CommandContext(ctx, "git", "status", "--short")
		command.Dir = req.Cwd
		return command.Run()
	})
	gitTrimSendAndWait(t, f.engine, "agent-owned-cli")
	gitTrimAssertPreserved(t, f)
	body, err := os.ReadFile(f.marker)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(body)) != "status --short" {
		t.Fatalf("Git invocation was blocked or engine added its own calls: %q", body)
	}
}
