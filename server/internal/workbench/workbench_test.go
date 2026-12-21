package workbench

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"t3lite.local/server/internal/config"
	"t3lite.local/server/internal/orchestration"
	"t3lite.local/server/internal/store"
)

func testService(t *testing.T) *Service {
	t.Helper()
	base := t.TempDir()
	bin := filepath.Join(base, "bin")
	if err := os.MkdirAll(bin, 0755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(base, "unexpected-git-call")
	for _, name := range []string{"git", "gh"} {
		script := "#!/bin/sh\nprintf '%s\\n' \"$0 $*\" >> \"$T3LITE_GIT_SENTINEL_FILE\"\nexit 87\n"
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("T3LITE_GIT_SENTINEL_FILE", marker)
	db, err := store.Open(base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	settings, err := config.New(base)
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(Config{BaseDir: base, Cwd: base, Engine: orchestration.New(db), Settings: settings, Launch: func(context.Context, Launch) error { return nil }, LookPath: func(name string) (string, error) { return "/mock/" + name, nil }, HTTPClient: roundTripper(func(*http.Request) (*http.Response, error) {
		t.Error("unexpected HTTP request")
		return nil, errors.New("HTTP disabled")
	})})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		s.Close()
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Error("workbench spawned Git or a forge CLI")
		}
	})
	return s
}
func mustWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0644); err != nil {
		t.Fatal(err)
	}
}
func call(t *testing.T, s *Service, method string, p Object) any {
	t.Helper()
	value, handled, err := s.Dispatch(context.Background(), method, p)
	if !handled || err != nil {
		t.Fatalf("%s: handled=%v error=%v", method, handled, err)
	}
	return value
}
func wire(t *testing.T, err error) Object {
	t.Helper()
	var typed interface{ Wire() Object }
	if !errors.As(err, &typed) {
		t.Fatalf("expected typed failure, got %v", err)
	}
	return typed.Wire()
}
func seedProject(t *testing.T, s *Service, root string) Object {
	t.Helper()
	if err := os.MkdirAll(root, 0755); err != nil {
		t.Fatal(err)
	}
	value, err := s.cfg.Engine.MutateProject(context.Background(), Object{"type": "project.create", "commandId": orchestration.ID(), "projectId": orchestration.ID(), "title": "Fixture", "workspaceRoot": root})
	if err != nil {
		t.Fatal(err)
	}
	return obj(value)
}
func seedThread(t *testing.T, s *Service, projectID, path, branch string) string {
	t.Helper()
	id := orchestration.ID()
	cmd := Object{"type": "thread.create", "commandId": orchestration.ID(), "threadId": id, "projectId": projectID, "title": "Fixture thread", "modelSelection": Object{"instanceId": "codex", "model": "fixture"}}
	if path != "" {
		cmd["worktreePath"] = path
	}
	if branch != "" {
		cmd["branch"] = branch
	}
	if _, err := s.cfg.Engine.Dispatch(context.Background(), cmd); err != nil {
		t.Fatal(err)
	}
	return id
}
func editThread(t *testing.T, s *Service, id string, edit func(Object)) {
	t.Helper()
	_, err := s.cfg.Engine.Store.Update(context.Background(), "", nil, func(tx *store.Tx) (any, error) {
		p, err := tx.Get("thread", id)
		if err != nil {
			return nil, err
		}
		edit(p)
		return nil, tx.Put("thread", id, p)
	})
	if err != nil {
		t.Fatal(err)
	}
}
func thread(t *testing.T, s *Service, id string) Object {
	t.Helper()
	v, err := s.cfg.Engine.GetThread(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return obj(obj(v["projection"])["thread"])
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) Do(r *http.Request) (*http.Response, error) { return f(r) }

func TestNamedProjectIsFilesystemOnlyAndClaimsUniqueFolders(t *testing.T) {
	s := testService(t)
	first := obj(call(t, s, "projects.createNew", Object{"name": "Plain 中文 Project"}))
	root := text(first["workspaceRoot"])
	for _, path := range []string{"README.md", "assets/icon.svg"} {
		if _, err := os.Stat(filepath.Join(root, path)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, ".git")); !os.IsNotExist(err) {
		t.Fatal("project creation initialized Git")
	}
	if _, ok := first["commitError"]; ok {
		t.Fatal("filesystem creation attempted an initial commit")
	}
	const n = 6
	results := make(chan string, n)
	var group sync.WaitGroup
	for i := 0; i < n; i++ {
		group.Add(1)
		go func() {
			defer group.Done()
			v, _, err := s.Dispatch(context.Background(), "projects.createNew", Object{"name": "duplicate"})
			if err != nil {
				t.Error(err)
				return
			}
			results <- text(obj(v)["workspaceRoot"])
		}()
	}
	group.Wait()
	close(results)
	seen := map[string]bool{}
	for path := range results {
		if seen[path] {
			t.Fatal("project folders collided")
		}
		seen[path] = true
	}
	if len(seen) != n {
		t.Fatal("project creation failed without Git")
	}
}
func TestScratchAndPromotionPreserveExistingHistoryWithoutGit(t *testing.T) {
	s := testService(t)
	mustWrite(t, filepath.Join(s.cfg.BaseDir, ".git/HEAD"), "ref: refs/heads/preserved\n")
	scratch := obj(call(t, s, "projects.ensureScratch", Object{}))
	again := obj(call(t, s, "projects.ensureScratch", Object{}))
	if scratch["projectId"] != again["projectId"] {
		t.Fatal("scratch was not idempotent")
	}
	folder := filepath.Join(s.cfg.BaseDir, "scratch", "plain-thread")
	mustWrite(t, filepath.Join(folder, "document.txt"), "data")
	mustWrite(t, filepath.Join(folder, ".git/refs/t3/checkpoints/old"), "old-checkpoint\n")
	first := seedThread(t, s, text(scratch["projectId"]), folder, "")
	second := seedThread(t, s, text(scratch["projectId"]), folder, "")
	result := obj(call(t, s, "projects.createFromThread", Object{"threadId": first}))
	for _, id := range []string{first, second} {
		row := thread(t, s, id)
		if row["projectId"] != result["projectId"] || row["worktreePath"] != nil {
			t.Fatal("promotion lost plain folder binding")
		}
	}
	data, err := os.ReadFile(filepath.Join(folder, ".git/refs/t3/checkpoints/old"))
	if err != nil || string(data) != "old-checkpoint\n" {
		t.Fatal("promotion modified Git history")
	}
	data, err = os.ReadFile(filepath.Join(s.cfg.BaseDir, ".git/HEAD"))
	if err != nil || string(data) != "ref: refs/heads/preserved\n" {
		t.Fatal("scratch modified existing repository metadata")
	}
}
func TestPromotionStillRejectsUnfinishedThreads(t *testing.T) {
	s := testService(t)
	scratch := obj(call(t, s, "projects.ensureScratch", Object{}))
	folder := filepath.Join(s.cfg.BaseDir, "scratch", "busy")
	mustWrite(t, filepath.Join(folder, "file.txt"), "data")
	id := seedThread(t, s, text(scratch["projectId"]), folder, "")
	editThread(t, s, id, func(p Object) { p["runs"] = []any{Object{"id": "active", "status": "running"}} })
	_, _, err := s.Dispatch(context.Background(), "projects.createFromThread", Object{"threadId": id})
	if wire(t, err)["_tag"] != "OrchestrationDispatchCommandError" {
		t.Fatal(err)
	}
}
func TestFolderMetadataAndStoredTaskLayoutRemainFilesystemOnly(t *testing.T) {
	s := testService(t)
	root := filepath.Join(s.cfg.BaseDir, "workspace")
	mustWrite(t, filepath.Join(root, "repo/.git/HEAD"), "kept")
	mustWrite(t, filepath.Join(root, "plain/file.txt"), "plain")
	mustWrite(t, filepath.Join(root, "folders.code-workspace"), `{"folders":[{"path":"plain","name":"Plain"}]}`)
	project := seedProject(t, s, root)
	scan := obj(call(t, s, "workspace.scanFolders", Object{"workspaceRoot": root}))
	if len(arr(scan["folders"])) != 2 || scan["isGitRepository"] != false {
		t.Fatal(scan)
	}
	list := obj(call(t, s, "workspace.listFolders", Object{"projectId": project["id"]}))
	if len(arr(list["folders"])) != 1 {
		t.Fatal(list)
	}
	layoutRoot := filepath.Join(s.cfg.BaseDir, "existing-task")
	layout := Object{"root": layoutRoot, "projectId": project["id"], "projectRoot": root, "anchor": s.cfg.BaseDir, "projectPath": filepath.Join(layoutRoot, "workspace"), "projectIsWorktree": false, "repositories": []any{}}
	if err := s.RegisterTaskFolder(context.Background(), layout); err != nil {
		t.Fatal(err)
	}
	stored := obj(call(t, s, "workspace.taskFolder", Object{"worktreePath": layout["projectPath"]}))
	if obj(stored["taskFolder"])["root"] != layoutRoot {
		t.Fatal(stored)
	}
	_, _, err := s.Dispatch(context.Background(), "workspace.addTaskFolderRepository", Object{"threadId": "fixture", "repositoryPath": filepath.Join(root, "repo")})
	if fields := wire(t, err); fields["_tag"] != "TaskFolderError" || !strings.Contains(text(fields["detail"]), "disabled") {
		t.Fatal(fields)
	}
	if _, err := os.Stat(layoutRoot); !os.IsNotExist(err) {
		t.Fatal("metadata registration created a checkout")
	}
}
func TestGitSubscriptionsAndLookupAreDisabledWithoutStartingAdapters(t *testing.T) {
	s := testService(t)
	s.cfg.LookupRepository = func(context.Context, Object) (Object, error) { t.Error("repository adapter invoked"); return nil, nil }
	s.cfg.RepositoryToken = func(context.Context, string, string) (string, error) {
		t.Error("credentials adapter invoked")
		return "", nil
	}
	for _, method := range []string{"subscribeVcsStatus", "subscribeVcsBranch"} {
		handled, err := s.Subscribe(context.Background(), method, Object{"cwd": s.cfg.BaseDir}, func(any) error { t.Error("disabled VCS emitted success"); return nil })
		if !handled || wire(t, err)["_tag"] != "GitManagerError" {
			t.Fatal(method, err)
		}
	}
	_, handled, err := s.Dispatch(context.Background(), "sourceControl.lookupRepository", Object{"provider": "github", "repository": "owner/repo", "cwd": s.cfg.BaseDir})
	if !handled || wire(t, err)["_tag"] != "SourceControlRepositoryError" {
		t.Fatal(err)
	}
}
func TestNoAppOwnedWorktreeSetupEmitsNullAndCancelIsFalse(t *testing.T) {
	s := testService(t)
	ctx, cancel := context.WithCancel(context.Background())
	count := 0
	handled, err := s.Subscribe(ctx, "subscribeWorktreeSetup", Object{"threadId": "fixture"}, func(value any) error {
		count++
		if value != nil {
			t.Error("disabled setup invented a snapshot")
		}
		cancel()
		return nil
	})
	if !handled || err != nil || count != 1 {
		t.Fatal(handled, err, count)
	}
	if value := obj(call(t, s, "worktreeSetup.cancel", Object{"threadId": "fixture"})); value["cancelled"] != false {
		t.Fatal("nonexistent setup cancellation claimed success")
	}
}
func TestLinkedThreadsKeepArchiveAndCaseSemantics(t *testing.T) {
	s := testService(t)
	project := seedProject(t, s, filepath.Join(s.cfg.BaseDir, "project"))
	ids := []string{}
	for i := 0; i < 5; i++ {
		ids = append(ids, seedThread(t, s, text(project["id"]), "", ""))
	}
	for i, id := range ids {
		editThread(t, s, id, func(p Object) {
			th := obj(p["thread"])
			th["updatedAt"] = fmt.Sprintf("2026-01-0%dT00:00:00Z", i+1)
			th["issues"] = []any{Object{"tracker": "linear", "host": "HOST.Example", "scope": "Scope", "key": "Key"}}
			th["pullRequests"] = []any{Object{"host": "GitHub.com", "repository": "Owner/Repo", "number": 3, "url": "https://github.com/owner/repo/pull/3", "source": "user"}}
			switch i {
			case 1:
				th["archivedAt"] = "2026-01-01T00:00:00Z"
				th["settledOverride"] = "settled"
			case 2:
				th["lineage"] = Object{"sideChat": true}
			case 3:
				th["deletedAt"] = "2026-01-01T00:00:00Z"
			case 4:
				obj(arr(th["issues"])[0])["key"] = "key"
				obj(arr(th["pullRequests"])[0])["source"] = "stack-dismissed"
			}
		})
	}
	for _, test := range []struct {
		method string
		p      Object
	}{{"issues.linkedThreads", Object{"tracker": "linear", "host": " host.example ", "scope": "scope", "key": "Key"}}, {"pullRequests.linkedThreads", Object{"projectId": project["id"], "host": "github.com", "repository": "owner/repo", "number": 3}}} {
		rows := arr(obj(call(t, s, test.method, test.p))["threads"])
		if len(rows) != 2 || obj(rows[0])["id"] != ids[1] || obj(rows[0])["settled"] != true {
			t.Fatal(rows)
		}
	}
}
func TestEditorLaunchPreservesExactPathsAndNeverUsesShell(t *testing.T) {
	s := testService(t)
	var launches []Launch
	s.cfg.Launch = func(_ context.Context, l Launch) error { launches = append(launches, l); return nil }
	root := filepath.Join(s.cfg.BaseDir, "folder:2026")
	if err := os.MkdirAll(root, 0755); err != nil {
		t.Fatal(err)
	}
	call(t, s, "shell.openInEditor", Object{"editor": "vscode", "cwd": root})
	call(t, s, "shell.openInEditor", Object{"editor": "vscode", "cwd": filepath.Join(root, "file.ts"), "position": Object{"line": 7, "column": 2}})
	if !reflect.DeepEqual(launches[0].Args, []string{"--new-window", root}) || !reflect.DeepEqual(launches[1].Args, []string{"--goto", filepath.Join(root, "file.ts") + ":7:2"}) {
		t.Fatal(launches)
	}
	s.cfg.LookPath = func(string) (string, error) { return "", os.ErrNotExist }
	_, _, err := s.Dispatch(context.Background(), "shell.openInEditor", Object{"editor": "vscode", "cwd": root})
	if wire(t, err)["_tag"] != "ExternalLauncherCommandNotFoundError" {
		t.Fatal(err)
	}
}
func TestUnknownMethodsFallThrough(t *testing.T) {
	s := testService(t)
	if _, handled, _ := s.Dispatch(context.Background(), "unknown", Object{}); handled {
		t.Fatal("unknown method handled")
	}
	if handled, _ := s.Subscribe(context.Background(), "unknown", Object{}, func(any) error { return nil }); handled {
		t.Fatal("unknown stream handled")
	}
}
