package host

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"t3lite.local/server/internal/orchestration"
	"t3lite.local/server/internal/provider"
	"t3lite.local/server/internal/turnrunner"
)

// The wrapper selects this helper instead of TestMain's immediate-ack backend.
func TestConcurrentHandoffRunner(t *testing.T) {
	if len(os.Args) < 4 || os.Args[2] != "--" || os.Args[3] != turnrunner.InternalTurnRunnerFlag {
		t.Skip("runner subprocess only")
	}
	err := turnrunner.RunTurnRunnerWithBackend(context.Background(), os.Args[4:], func(base string) (turnrunner.Backend, error) {
		return &handoffRecorder{base: base}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

type handoffRecorder struct {
	handoffFakeBackend
	base string
}

func (b *handoffRecorder) record(req provider.Request) error {
	f, err := os.OpenFile(filepath.Join(b.base, req.ThreadID+".received"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = fmt.Fprintf(f, "%d %s %s\n", os.Getpid(), req.RunID, req.Prompt)
	return err
}

func (b *handoffRecorder) wait(ctx context.Context, gate string) error {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if _, err := os.Stat(filepath.Join(b.base, gate)); !os.IsNotExist(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func (b *handoffRecorder) Run(ctx context.Context, req provider.Request, emit func(provider.Event)) error {
	if err := b.record(req); err != nil {
		return err
	}
	caps := provider.Capabilities("codex")
	orchestration.Obj(caps["turns"])["supportsActiveSteering"] = true
	emit(provider.Event{Type: "session.started", Data: Object{"nativeThreadId": "native-" + req.ThreadID, "cwd": req.Cwd, "capabilities": caps}})
	emit(provider.Event{Type: "turn.started", Data: Object{"nativeTurnId": "turn-" + req.RunID}})
	emit(provider.Event{Type: "text.delta", Data: Object{"delta": "ready:"}})
	if err := b.wait(ctx, "finish"); err != nil {
		return err
	}
	emit(provider.Event{Type: "text.delta", Data: Object{"delta": "done"}})
	emit(provider.Event{Type: "turn.completed", Data: Object{}})
	return nil
}

func (b *handoffRecorder) Steer(ctx context.Context, _ string, req provider.Request) error {
	req.OnSteerSubmitted()
	if err := b.record(req); err != nil {
		return err
	}
	if strings.HasPrefix(req.Prompt, "during-") {
		return b.wait(ctx, "ack")
	}
	return nil
}

func TestConcurrentSteerHandoff(t *testing.T) {
	ctx := context.Background()
	base, workspace := t.TempDir(), t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("T3LITE_HANDOFF_TEST_EXE", exe)
	wrapper := filepath.Join(base, "runner")
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\nexec \"$T3LITE_HANDOFF_TEST_EXE\" -test.run=^TestConcurrentHandoffRunner$ -- \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	cfg := Config{BaseDir: base, Cwd: workspace, EnvironmentID: "env-concurrent", Label: "handoff", RunnerBinary: wrapper, MCPBinary: exe}
	s, err := New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if s != nil {
			s.Close()
		}
	}()
	release := func(gate string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(base, gate), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	defer release("finish")
	defer release("ack")
	if _, err := s.Engine.MutateProject(ctx, Object{"type": "project.create", "commandId": "proj", "projectId": "proj", "workspaceRoot": workspace, "title": "Proj"}); err != nil {
		t.Fatal(err)
	}
	dispatch := func(cmd Object) {
		t.Helper()
		if _, err := s.Engine.Dispatch(ctx, cmd); err != nil {
			t.Fatalf("%s: %v", cmd["commandId"], err)
		}
	}
	runs := map[string]string{}
	send := func(id, phase string) {
		t.Helper()
		mid := phase + "-" + id
		mode := Object{"type": "queue_after_active"}
		if phase != "start" {
			mode = Object{"type": "steer_active", "targetRunId": runs[id]}
		}
		dispatch(Object{"type": "message.dispatch", "commandId": "send-" + mid, "threadId": id, "messageId": mid, "text": mid, "attachments": []any{}, "dispatchMode": mode})
	}
	for i := range 10 {
		id := fmt.Sprintf("thread-%02d", i)
		runs[id] = ""
		dispatch(Object{"type": "thread.create", "commandId": "create-" + id, "threadId": id, "projectId": "proj", "title": id, "modelSelection": Object{"instanceId": "codex", "model": "test"}})
		send(id, "start")
	}
	receipts := func(id string) string {
		data, _ := os.ReadFile(filepath.Join(base, id+".received"))
		return string(data)
	}
	await := func(phase string, ready func(string, Object) bool) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for id := range runs {
			for {
				detail, err := s.Engine.GetThread(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				p := orchestration.Obj(detail["projection"])
				if ready(id, p) {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("%s: timeout waiting for %s, received %q", id, phase, receipts(id))
				}
				time.Sleep(10 * time.Millisecond)
			}
		}
	}
	output := func(p Object) string {
		var text string
		for _, v := range orchestration.Arr(p["messages"]) {
			m := orchestration.Obj(v)
			if m["role"] == "assistant" {
				text += orchestration.Text(m["text"])
			}
		}
		return text
	}
	await("start", func(id string, p Object) bool {
		if output(p) != "ready:" {
			return false
		}
		runs[id] = orchestration.Text(orchestration.Obj(orchestration.Arr(p["runs"])[0])["id"])
		return runs[id] != ""
	})
	steer := func(phase string) {
		for id := range runs {
			send(id, phase)
		}
	}
	delivered := func(phase string) {
		t.Helper()
		await(phase, func(id string, p Object) bool {
			for _, raw := range orchestration.Arr(p["turnItems"]) {
				item := orchestration.Obj(raw)
				if item["id"] == "item:"+phase+"-"+id {
					if item["status"] == "failed" {
						t.Fatalf("%s: %s steer marked failed, received %q", id, phase, receipts(id))
					}
					return item["status"] == "completed" && item["runId"] == runs[id]
				}
			}
			return false
		})
	}
	steer("before")
	delivered("before")
	steer("during")
	await("submitted with ack held", func(id string, _ Object) bool { return strings.Contains(receipts(id), " during-"+id+"\n") })
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err = s.TryDrain(); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("cannot drain with ten submitted steers: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := s.CloseForUpgrade(); err != nil {
		t.Fatal(err)
	}
	s, err = New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	release("ack")
	delivered("during")
	steer("after")
	delivered("after")
	release("finish")
	await("completion", func(id string, p Object) bool {
		rs := orchestration.Arr(p["runs"])
		if len(rs) != 1 || orchestration.Obj(rs[0])["id"] != runs[id] {
			t.Fatalf("%s: original run replaced or duplicated", id)
		}
		if orchestration.Obj(rs[0])["status"] != "completed" {
			return false
		}
		if text := output(p); text != "ready:done" {
			t.Errorf("%s: output %q", id, text)
		}
		got := receipts(id)
		pid, _, _ := strings.Cut(got, " ")
		var want string
		for _, phase := range []string{"start", "before", "during", "after"} {
			want += fmt.Sprintf("%s %s %s-%s\n", pid, runs[id], phase, id)
		}
		if got != want {
			t.Errorf("%s: provider got %q, want %q", id, got, want)
		}
		return true
	})
}
