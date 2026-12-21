package orchestration

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"t3lite.local/server/internal/store"
)

func TestProjectDeleteNonEmpty(t *testing.T) {
	for _, state := range []string{"active", "archived"} {
		t.Run(state, func(t *testing.T) {
			e, ctx := coreEngineFixture(t)
			if state == "archived" {
				if _, err := e.Dispatch(ctx, Object{"type": "thread.archive", "threadId": "thread", "commandId": "archive"}); err != nil {
					t.Fatal(err)
				}
			}
			before, err := e.Shell(ctx)
			if err != nil {
				t.Fatal(err)
			}
			cmd := Object{"type": "project.delete", "projectId": "project", "commandId": "delete"}
			for range 2 {
				if _, err := e.MutateProject(ctx, cmd); err == nil {
					t.Fatal("accepted nonempty project")
				}
				cmd["force"] = false
			}
			after, err := New(e.Store).Shell(ctx)
			if err != nil || !reflect.DeepEqual(before, after) {
				t.Fatalf("rejected delete changed snapshot: %v", err)
			}
		})
	}
}

func TestProjectDeleteForceRetiresOnce(t *testing.T) {
	e, ctx := coreEngineFixture(t)
	if _, err := e.MutateProject(ctx, Object{"type": "project.create", "projectId": "other", "commandId": "other", "workspaceRoot": t.TempDir(), "title": "Other"}); err != nil {
		t.Fatal(err)
	}
	for id, project := range map[string]string{"archived": "project", "unrelated": "other"} {
		if _, err := e.Dispatch(ctx, Object{"type": "thread.create", "projectId": project, "threadId": id, "commandId": "create-" + id, "title": id, "modelSelection": Object{"instanceId": "codex", "model": "fixture"}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.Dispatch(ctx, Object{"type": "thread.archive", "threadId": "archived", "commandId": "archive"}); err != nil {
		t.Fatal(err)
	}
	started, stopped := make(chan struct{}), make(chan struct{})
	e.Runner = func(ctx context.Context, req RunRequest, emit func(RunEvent) error) error {
		if req.Prompt != "first" {
			t.Error("queued work started during deletion")
			return nil
		}
		close(started)
		<-ctx.Done()
		close(stopped)
		return ctx.Err()
	}
	closed := map[string]int{}
	e.OnThreadRetired = func(id string) { closed[id]++ }
	if err := e.Start(ctx); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	coreSend(t, e, ctx, "first", "first", false)
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	coreSend(t, e, ctx, "pending", "queued", false)
	cmd := Object{"type": "project.delete", "projectId": "project", "commandId": "delete", "force": true}
	for range 2 {
		if _, err := e.MutateProject(ctx, cmd); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case <-stopped:
	case <-ctx.Done():
		t.Fatal("runner did not stop")
	}
	if !reflect.DeepEqual(closed, map[string]int{"thread": 1, "archived": 1}) {
		t.Fatalf("retired=%v", closed)
	}
	p := coreProjection(t, e)
	if find(p, "runs", coreRunID(1))["status"] != "cancelled" || find(p, "runs", coreRunID(2))["status"] != "cancelled" {
		t.Fatal("active or queued run survived deletion")
	}
	shell, err := New(e.Store).Shell(ctx)
	if err != nil {
		t.Fatal(err)
	}
	threads := shell["threads"].([]Object)
	projects := shell["projects"].([]Object)
	if len(threads) != 1 || threads[0]["id"] != "unrelated" || len(shell["archivedThreads"].([]Object)) != 0 || len(projects) != 1 || projects[0]["id"] != "other" {
		t.Fatal("unexpected surviving threads or projects")
	}
}

func TestProjectDeleteConcurrentThreadCreate(t *testing.T) {
	e, ctx := coreEngineFixture(t)
	if _, err := e.Dispatch(ctx, Object{"type": "thread.delete", "threadId": "thread", "commandId": "remove-original"}); err != nil {
		t.Fatal(err)
	}
	created := make(chan error, 1)
	go func() {
		_, err := e.Dispatch(ctx, Object{"type": "thread.create", "projectId": "project", "threadId": "new", "commandId": "new", "title": "New", "modelSelection": Object{"instanceId": "codex", "model": "fixture"}})
		created <- err
	}()
	_, deleteErr := e.MutateProject(ctx, Object{"type": "project.delete", "projectId": "project", "commandId": "delete"})
	createErr := <-created
	if (createErr == nil) == (deleteErr == nil) {
		t.Fatalf("exactly one operation must succeed, create=%v delete=%v", createErr, deleteErr)
	}
	shell, err := New(e.Store).Shell(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(shell["threads"].([]Object)) != len(shell["projects"].([]Object)) {
		t.Fatal("project and thread presence diverged after reconnect")
	}
}

func TestProjectCreateReceiptBeforeFilesystem(t *testing.T) {
	e, ctx := coreEngineFixture(t)
	root := filepath.Join(t.TempDir(), "workspace")
	cmd := Object{"type": "project.create", "projectId": "new", "commandId": "create", "workspaceRoot": root, "createWorkspaceRootIfMissing": true, "title": "New"}
	if _, err := e.MutateProject(ctx, cmd); err != nil {
		t.Fatal(err)
	}
	if _, err := e.MutateProject(ctx, Object{"type": "project.delete", "projectId": "new", "commandId": "delete"}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(root); err != nil {
		t.Fatal(err)
	}
	if _, err := New(e.Store).MutateProject(ctx, cmd); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("replay recreated workspace: %v", err)
	}
	cmd["workspaceRoot"] = root + "-conflict"
	if _, err := e.MutateProject(ctx, cmd); !errors.Is(err, store.ErrReceiptConflict) {
		t.Fatal(err)
	}
	if _, err := os.Stat(root + "-conflict"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("conflict created workspace: %v", err)
	}
}
