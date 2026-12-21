package workbench

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type contractFixture struct {
	Method  string `json:"method"`
	Payload Object `json:"payload"`
	Stream  bool   `json:"stream"`
	Value   any    `json:"value"`
	Error   Object `json:"error"`
}

func TestTypeScriptWorkbenchContractOracle(t *testing.T) {
	if os.Getenv("T3LITE_TS_ORACLE") != "1" {
		t.Skip("set T3LITE_TS_ORACLE=1 to run the real WsRpcGroup decoders")
	}
	s := testService(t)
	fixtures := []contractFixture{}
	record := func(method string, payload Object) (any, error) {
		value, handled, err := s.Dispatch(context.Background(), method, payload)
		if !handled {
			t.Fatalf("missing %s", method)
		}
		f := contractFixture{Method: method, Payload: payload, Value: value}
		if err != nil {
			f.Error = wire(t, err)
		}
		fixtures = append(fixtures, f)
		return value, err
	}
	success := func(method string, payload Object) any {
		v, err := record(method, payload)
		if err != nil {
			t.Fatalf("%s: %v", method, err)
		}
		return v
	}
	scratch := obj(success("projects.ensureScratch", Object{}))
	named := obj(success("projects.createNew", Object{"name": "Contract fixture"}))
	projectID, root := text(named["projectId"]), text(named["workspaceRoot"])
	folder := filepath.Join(s.cfg.BaseDir, "scratch", "promote-fixture")
	mustWrite(t, filepath.Join(folder, "data.txt"), "data")
	id := seedThread(t, s, text(scratch["projectId"]), folder, "")
	success("projects.createFromThread", Object{"threadId": id})
	success("workspace.scanFolders", Object{"workspaceRoot": s.cfg.BaseDir})
	success("workspace.listFolders", Object{"projectId": projectID})
	success("workspace.taskFolder", Object{"worktreePath": root})
	success("issues.linkedThreads", Object{"tracker": "linear", "host": "issues.example", "scope": "project", "key": "Key"})
	success("pullRequests.linkedThreads", Object{"projectId": projectID, "host": "github.com", "repository": "owner/repo", "number": 3})
	success("worktreeSetup.cancel", Object{"threadId": id})
	success("shell.openInEditor", Object{"editor": "vscode", "cwd": root})
	for _, test := range []struct {
		method string
		p      Object
	}{{"sourceControl.lookupRepository", Object{"provider": "github", "repository": "owner/repo", "cwd": root}}, {"workspace.addTaskFolderRepository", Object{"threadId": id, "repositoryPath": root}}, {"workspace.listFolders", Object{"projectId": "missing"}}, {"projects.createFromThread", Object{"threadId": "missing"}}} {
		if _, err := record(test.method, test.p); err == nil {
			t.Fatal("expected typed failure", test.method)
		}
	}
	for _, method := range []string{"subscribeVcsStatus", "subscribeVcsBranch", "subscribeWorktreeSetup"} {
		ctx, cancel := context.WithCancel(context.Background())
		payload := Object{"cwd": root}
		if method == "subscribeWorktreeSetup" {
			payload = Object{"threadId": id}
		}
		handled, err := s.Subscribe(ctx, method, payload, func(value any) error {
			fixtures = append(fixtures, contractFixture{Method: method, Payload: payload, Stream: true, Value: value})
			cancel()
			return nil
		})
		cancel()
		if !handled {
			t.Fatal("missing stream", method)
		}
		if err != nil {
			fixtures = append(fixtures, contractFixture{Method: method, Payload: payload, Stream: true, Error: wire(t, err)})
		}
	}
	for _, test := range []struct {
		method string
		p      Object
		stream bool
	}{
		{"vcs.init", Object{"cwd": root}, false}, {"vcs.refreshStatus", Object{"cwd": root}, false}, {"vcs.refreshBranch", Object{"cwd": root}, false}, {"vcs.listRefs", Object{"cwd": root}, false}, {"vcs.createRef", Object{"cwd": root, "refName": "feature"}, false}, {"vcs.switchRef", Object{"cwd": root, "refName": "feature"}, false}, {"vcs.createWorktree", Object{"cwd": root, "refName": "feature", "path": nil}, false}, {"vcs.removeWorktree", Object{"cwd": root, "path": root}, false}, {"vcs.pull", Object{"cwd": root}, false},
		{"git.runStackedAction", Object{"cwd": root, "actionId": "fixture", "action": "commit"}, true}, {"git.resolvePullRequest", Object{"cwd": root, "reference": "1"}, false}, {"git.preparePullRequestThread", Object{"cwd": root, "reference": "1", "mode": "local"}, false},
		{"review.getBranchCommits", Object{"cwd": root}, false}, {"review.getDiffPreview", Object{"cwd": root}, false}, {"review.getDiffFileContents", Object{"cwd": root, "sourceKind": "working-tree", "changeType": "change", "baseRef": nil, "headRef": nil, "oldPath": "a.txt", "newPath": "a.txt"}, false}, {"projects.listIgnoredFiles", Object{"cwd": root}, false},
	} {
		value, err := s.cfg.Workspace.Dispatch(context.Background(), test.method, test.p)
		if err == nil {
			t.Fatal("Git method returned success", test.method)
		}
		fixtures = append(fixtures, contractFixture{Method: test.method, Payload: test.p, Stream: test.stream, Value: value, Error: wire(t, err)})
	}
	output := os.Getenv("T3LITE_WORKBENCH_FIXTURES")
	if output == "" {
		output = filepath.Join(t.TempDir(), "workbench-fixtures.json")
	}
	data, err := json.Marshal(fixtures)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(output, data, 0600); err != nil {
		t.Fatal(err)
	}
	_, source, _, _ := runtime.Caller(0)
	dir := filepath.Dir(source)
	command := exec.CommandContext(context.Background(), "node", filepath.Join(dir, "testdata", "oracle.mjs"), output)
	command.Dir = filepath.Clean(filepath.Join(dir, "..", "..", "..", "clients", "web"))
	stdout, err := command.CombinedOutput()
	if err != nil {
		if len(stdout) > 4000 {
			stdout = stdout[:4000]
		}
		t.Fatalf("TS oracle: %v\n%s", err, stdout)
	}
	t.Log(strings.TrimSpace(string(stdout)))
}
