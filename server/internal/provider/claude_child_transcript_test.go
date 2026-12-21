package provider

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

const fixtureChildSession = "4b03a4f8-0011-4de2-a80a-0123456789ab"
const fixtureChildCwd = "/work/some.project"
const fixtureChildUse = `{"type":"tool_use","id":"call1","name":"Read","input":{"file_path":"example.go"}}`

func childFixtureRow(kind, blocks string) string {
	return fmt.Sprintf(`{"sessionId":%q,"agentId":"agent1","cwd":%q,"isSidechain":true,"timestamp":%q,"type":%q,"message":{"role":%q,"content":[%s]}}`+"\n", fixtureChildSession, fixtureChildCwd, time.Now().UTC().Format(time.RFC3339Nano), kind, kind, blocks)
}

func childFixturePath(t *testing.T) (string, string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "projects", "-work-some-project", fixtureChildSession, "subagents")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return root, filepath.Join(dir, "agent-agent1.jsonl")
}

func appendChildFixture(t *testing.T, path, text string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(text); err != nil {
		t.Fatal(err)
	}
}

func TestClaudeChildTranscriptIncremental(t *testing.T) {
	_, path := childFixturePath(t)
	var cursor claudeChildCursor
	start := time.Now().Add(-time.Second)
	read := func(want int, alive bool) {
		t.Helper()
		blocks, ok := cursor.read(path, fixtureChildCwd, fixtureChildSession, "agent1", start)
		if ok != alive || len(blocks) != want {
			t.Fatalf("got %d blocks alive=%v, want %d alive=%v", len(blocks), ok, want, alive)
		}
	}
	read(0, true)
	row := childFixtureRow("assistant", fixtureChildUse+`,{"type":"text","text":"ignore"},{"type":"thinking"},{"type":"tool_use","name":"Unknown","id":"x"}`)
	appendChildFixture(t, path, strings.TrimSuffix(row, "\n"))
	read(0, true)
	read(0, true)
	appendChildFixture(t, path, "\n"+childFixtureRow("user", `{"type":"tool_result","tool_use_id":"call1","content":"ok"}`))
	read(2, true)
	read(0, true)
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	appendChildFixture(t, path, row+row)
	read(0, false)
}

func TestClaudeChildTranscriptRejectsUnsafeFiles(t *testing.T) {
	for _, kind := range []string{"symlink", "ancestor", "fifo", "hardlink", "directory", "oversize", "partial", "truncated"} {
		t.Run(kind, func(t *testing.T) {
			root, path := childFixturePath(t)
			start := time.Now().Add(-time.Second)
			var cursor claudeChildCursor
			read := func() bool {
				_, ok := cursor.read(path, fixtureChildCwd, fixtureChildSession, "agent1", start)
				return ok
			}
			other := filepath.Join(root, "other")
			appendChildFixture(t, other, childFixtureRow("assistant", fixtureChildUse))
			var err error
			switch kind {
			case "symlink":
				err = os.Symlink(other, path)
			case "ancestor":
				dir := filepath.Dir(path)
				if err = os.Rename(dir, dir+"2"); err != nil {
					t.Fatal(err)
				}
				err = os.Symlink(dir+"2", dir)
			case "fifo":
				err = unix.Mkfifo(path, 0600)
			case "hardlink":
				err = os.Link(other, path)
			case "directory":
				err = os.Mkdir(path, 0700)
			case "oversize":
				appendChildFixture(t, path, "x")
				err = os.Truncate(path, (4<<20)+1)
			case "partial":
				appendChildFixture(t, path, strings.Repeat("x", (128<<10)+1))
				if !read() || !read() {
					t.Fatal("unexpected early stop")
				}
			case "truncated":
				appendChildFixture(t, path, "half")
				if !read() {
					t.Fatal("unexpected early stop")
				}
				err = os.Truncate(path, 0)
			}
			if err != nil {
				t.Fatal(err)
			}
			if read() {
				t.Fatal("unsafe transcript accepted")
			}
		})
	}
}

func TestClaudeChildTranscriptRejectsInherited(t *testing.T) {
	row := childFixtureRow("assistant", fixtureChildUse)
	for _, replace := range [][2]string{{fixtureChildSession, "other"}, {"agent1", "another"}, {fixtureChildCwd, "/work/some-project"}, {"true", "false"}, {"timestamp", "stale"}} {
		_, path := childFixturePath(t)
		appendChildFixture(t, path, strings.Replace(row, replace[0], replace[1], 1)+row)
		var cursor claudeChildCursor
		if blocks, ok := cursor.read(path, fixtureChildCwd, fixtureChildSession, "agent1", time.Now().Add(-time.Minute)); ok || len(blocks) != 0 {
			t.Fatalf("accepted mismatch %s", replace[0])
		}
	}
	_, path := childFixturePath(t)
	start := time.Now()
	appendChildFixture(t, path, row+childFixtureRow("assistant", fixtureChildUse))
	var cursor claudeChildCursor
	if _, ok := cursor.read(path, fixtureChildCwd, fixtureChildSession, "agent1", start); ok {
		t.Fatal("accepted old transcript")
	}
}

func TestClaudeChildTranscriptLive(t *testing.T) {
	root, path := childFixturePath(t)
	tr := newClaudeChildTranscripts(t.Context(), []string{"CLAUDE_CONFIG_DIR=" + root}, fixtureChildCwd, "")
	defer tr.cancel()
	tr.init(fixtureChildSession)
	a := newClaudeAgents(func(string, map[string]any) {})
	tool := map[string]any{"type": "tool_use", "name": "Agent", "id": "launch", "input": map[string]any{"prompt": "test"}}
	a.tool(tool, false)
	tr.launch(tool)
	msg := map[string]any{"subtype": "task_started", "task_type": "local_agent", "session_id": fixtureChildSession, "task_id": "agent1", "tool_use_id": "launch", "run_id": "r1"}
	a.task(msg)
	tr.task(a, fixtureChildSession, msg)
	appendChildFixture(t, path, childFixtureRow("assistant", fixtureChildUse)+childFixtureRow("user", `{"type":"tool_result","tool_use_id":"unknown"},{"type":"tool_result","tool_use_id":"call1","content":"ok"}`))
	msg["subtype"] = "task_progress"
	msg["usage"] = map[string]any{"tool_uses": float64(0)}
	tr.task(a, fixtureChildSession, msg)
	if tr.seen["agent1"] != "launch" {
		t.Fatal("reader triggered without missing activity")
	}
	msg["usage"] = map[string]any{"tool_uses": float64(1)}
	a.task(msg)
	tr.task(a, fixtureChildSession, msg)
	select {
	case b := <-tr.batches:
		b.apply(a, fixtureChildSession)
		b.apply(a, fixtureChildSession)
		c := a.tasks["agent1"]
		if len(c.calls) != 1 || !c.calls["call1"].done || c.calls["call1"].label != "Read" || c.done {
			t.Fatal("child calls not correlated")
		}
		b.frames = []map[string]any{{"type": "tool_use", "id": "late", "name": "Bash"}}
		c.taskRun = "r2"
		b.apply(a, fixtureChildSession)
		if len(c.calls) != 1 {
			t.Fatal("late batch routed to resumed child")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("missing live transcript batch")
	}
}

func TestClaudeChildTranscriptLaunchGate(t *testing.T) {
	root, _ := childFixturePath(t)
	tr := newClaudeChildTranscripts(context.Background(), []string{"HOME=" + root}, fixtureChildCwd, fixtureChildSession)
	defer tr.cancel()
	tr.init(fixtureChildSession)
	tr.launch(map[string]any{"id": "resume", "input": map[string]any{"resume": "agent1"}})
	if len(tr.launches) != 0 {
		t.Fatal("accepted resumed child")
	}
	for _, id := range []string{"../escape", ".", "x/y", "", strings.Repeat("x", 129)} {
		if claudeChildID.MatchString(id) {
			t.Fatal("unsafe child ID")
		}
	}
	tr.init("ab03a4f8-0011-4de2-a80a-0123456789ab")
	if tr.ctx.Err() == nil {
		t.Fatal("session changed without retiring readers")
	}
}
