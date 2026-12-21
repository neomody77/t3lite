package host

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"t3lite.local/server/internal/orchestration"
	"t3lite.local/server/internal/store"
	"t3lite.local/server/internal/workspace"
)

func TestStackedGitStreamReturnsDisabledFailure(t *testing.T) {
	service, err := workspace.New(workspace.Config{BaseDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{Workspace: service}
	err = s.stream(context.Background(), "git.runStackedAction", Object{"cwd": t.TempDir(), "action": "commit"}, nil, func(any) error {
		t.Fatal("disabled Git stream emitted a successful item")
		return nil
	})
	if err == nil {
		t.Fatal("disabled Git stream completed successfully")
	}
	if _, unsupported := err.(*UnsupportedRPCError); unsupported {
		t.Fatal("known Git stream was not routed to its disabled adapter")
	}
	wire := s.rpcError("git.runStackedAction", Object{}, err)
	if wire == nil || wire["_tag"] != "GitCommandError" {
		t.Fatalf("wrong disabled Git failure: %v", wire)
	}
}

func TestGitLaunchStrategiesFailBeforeAccessingState(t *testing.T) {
	s := &Server{}
	for _, strategy := range []Object{
		{"type": "worktree", "baseRef": "main"},
		{"type": "root", "branch": "main"},
		{"type": "root", "startFromOrigin": true},
	} {
		input := Object{"commandId": "launch-disabled", "projectId": "project", "workspaceStrategy": strategy, "reuseExistingThread": true}
		_, err := s.launchThread(context.Background(), input)
		if !errors.Is(err, errGitDisabled) {
			t.Fatalf("strategy %v: got %v", strategy, err)
		}
		wire := s.rpcError("orchestration.launchThread", input, err)
		if wire["_tag"] != "OrchestrationV2ThreadLaunchError" || wire["commandId"] != input["commandId"] || wire["projectId"] != input["projectId"] {
			t.Fatalf("wrong launch refusal: %v", wire)
		}
	}
}

func TestDiffRequestsFailWithoutOpeningState(t *testing.T) {
	s := &Server{}
	for _, full := range []bool{false, true} {
		_, err := s.threadDiff(context.Background(), Object{"threadId": "legacy-thread"}, full)
		if !errors.Is(err, errGitDisabled) {
			t.Fatal(err)
		}
		method, tag := "orchestration.getTurnDiff", "OrchestrationGetTurnDiffError"
		if full {
			method, tag = "orchestration.getFullThreadDiff", "OrchestrationGetFullThreadDiffError"
		}
		if wire := s.rpcError(method, Object{}, err); wire["_tag"] != tag {
			t.Fatalf("wrong diff refusal: %v", wire)
		}
	}
}

func TestOrdinaryDirectoryLaunchDoesNotRunGit(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	gitBin := t.TempDir()
	marker := filepath.Join(base, "unexpected-git")
	if err := os.WriteFile(filepath.Join(gitBin, "git"), []byte("#!/bin/sh\nprintf unexpected > \"$T3LITE_TEST_GIT_MARKER\"\nexit 91\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", gitBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("T3LITE_TEST_GIT_MARKER", marker)
	st, err := store.Open(base)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	engine := orchestration.New(st)
	root := t.TempDir()
	if _, err = engine.MutateProject(ctx, Object{"type": "project.create", "commandId": "project", "projectId": "project", "workspaceRoot": root, "title": "Project"}); err != nil {
		t.Fatal(err)
	}
	s := &Server{Store: st, Engine: engine}
	existing := t.TempDir()
	for index, strategy := range []Object{{"type": "root"}, {"type": "existing_worktree", "worktreePath": existing, "branch": "legacy-label"}} {
		commandID := "root-launch"
		if index == 1 {
			commandID = "directory-launch"
		}
		value, err := s.launchThread(ctx, Object{"commandId": commandID, "projectId": "project", "title": "Directory task", "workspaceStrategy": strategy, "modelSelection": Object{"instanceId": "codex", "model": "fixture"}, "runtimeMode": "full-access", "interactionMode": "default"})
		if err != nil {
			t.Fatal(err)
		}
		thread := orchestration.Obj(orchestration.Obj(orchestration.Obj(value)["projection"])["thread"])
		if (index == 0 && thread["branch"] != nil) || (index == 1 && (thread["worktreePath"] != existing || thread["branch"] != "legacy-label")) {
			t.Fatalf("wrong directory binding: %v", thread)
		}
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ordinary launch invoked Git: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, ".git")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ordinary project creation initialized a repository: %v", err)
	}
}
