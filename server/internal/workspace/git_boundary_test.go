package workspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGitRPCsAreTypedDisabledAndFilesNeedNoGit(t *testing.T) {
	s, cwd := fixture(t)
	bin := t.TempDir()
	marker := filepath.Join(t.TempDir(), "called")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$T3LITE_GIT_SENTINEL_FILE\"\nexit 87\n"
	if e := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0700); e != nil {
		t.Fatal(e)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("T3LITE_GIT_SENTINEL_FILE", marker)
	historical := map[string]string{".git/HEAD": "ref: refs/heads/kept\n", ".git/index": "existing-index", ".git/refs/heads/kept": "existing-commit\n", ".git/refs/t3/checkpoints/old": "historical-checkpoint\n", ".git/worktrees/kept/gitdir": "existing-worktree"}
	for path, data := range historical {
		if e := os.MkdirAll(filepath.Dir(filepath.Join(cwd, path)), 0755); e != nil {
			t.Fatal(e)
		}
		if e := os.WriteFile(filepath.Join(cwd, path), []byte(data), 0600); e != nil {
			t.Fatal(e)
		}
	}
	methods := []string{"vcs.init", "vcs.refreshStatus", "vcs.refreshBranch", "vcs.listRefs", "vcs.createRef", "vcs.switchRef", "vcs.createWorktree", "vcs.removeWorktree", "vcs.pull", "git.runStackedAction", "git.resolvePullRequest", "git.preparePullRequestThread", "git.unrecognized", "review.getBranchCommits", "review.getDiffPreview", "review.getDiffFileContents", "projects.listIgnoredFiles"}
	for _, method := range methods {
		_, err := s.Dispatch(context.Background(), method, map[string]any{"cwd": cwd, "refName": "must-not-create", "path": cwd})
		var typed *Error
		if !errors.As(err, &typed) || typed.Category != "feature_disabled" || !strings.Contains(typed.Error(), "agent terminal") {
			t.Fatalf("%s did not return accurate disabled error: %v", method, err)
		}
		wire := typed.Wire()
		if wire["_tag"] == "GitCommandError" && (wire["operation"] != method || wire["cwd"] != cwd) {
			t.Fatal(wire)
		}
	}
	call(t, s, cwd, "projects.writeFile", map[string]any{"relativePath": "plain.txt", "contents": "中文 contents"})
	call(t, s, cwd, "projects.writeFile", map[string]any{"relativePath": ".gitignore", "contents": "plain.txt\n"})
	entries := call(t, s, cwd, "projects.searchEntries", map[string]any{"query": "plain", "limit": 10})
	if len(entries["entries"].([]map[string]any)) != 0 {
		t.Fatal("ordinary search did not honor local .gitignore rules")
	}
	matches := call(t, s, cwd, "projects.searchContents", map[string]any{"query": "contents", "limit": 10})
	if len(matches["matches"].([]map[string]any)) != 0 {
		t.Fatal(matches)
	}
	listing := call(t, s, cwd, "projects.listEntries", nil)
	for _, entry := range listing["entries"].([]map[string]any) {
		if entry["path"] == ".git" {
			t.Fatal("metadata exposed in file listing")
		}
	}
	call(t, s, cwd, "filesystem.getMetadata", map[string]any{"paths": []any{filepath.Join(cwd, "plain.txt")}})
	call(t, s, cwd, "filesystem.browse", map[string]any{"partialPath": cwd})
	call(t, s, cwd, "projects.moveFile", map[string]any{"relativePath": "plain.txt", "newRelativePath": "moved.txt"})
	call(t, s, cwd, "projects.deleteFile", map[string]any{"relativePath": "moved.txt"})
	for path, want := range historical {
		got, e := os.ReadFile(filepath.Join(cwd, path))
		if e != nil || string(got) != want {
			t.Fatalf("historical metadata changed: %s", path)
		}
	}
	if _, e := os.Stat(marker); !os.IsNotExist(e) {
		t.Fatal("workspace spawned Git")
	}
}
