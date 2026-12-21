package host

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"t3lite.local/server/internal/orchestration"
	"t3lite.local/server/internal/store"
)

func TestMessageAtWorkerDrainBoundary(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	open := func() *Server {
		s, err := New(ctx, Config{BaseDir: base, Cwd: base, EnvironmentID: "delivery-fixture", BaseURL: "http://fixture.invalid"})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := open()
	defer func() { s.Close() }()
	if _, err := s.Engine.MutateProject(ctx, Object{"type": "project.create", "commandId": "project", "projectId": "project", "workspaceRoot": base, "title": "Project"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Engine.Dispatch(ctx, Object{"type": "thread.create", "commandId": "create", "threadId": "thread", "projectId": "project", "title": "Thread", "modelSelection": Object{"instanceId": "fixture", "model": "fixture"}}); err != nil {
		t.Fatal(err)
	}
	const method = "orchestration.dispatchCommand"
	cmd := Object{"type": "message.dispatch", "commandId": "send", "threadId": "thread", "messageId": "message", "text": "hold", "attachments": []any{}, "dispatchMode": Object{"type": "defer_start"}}
	// Hold the same admission gate as TryDrain without racing the startup outbox scan.
	s.drain.Lock()
	if _, err := s.unary(ctx, method, cmd); !errors.Is(err, errDraining) {
		t.Fatalf("expected drain refusal, got %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = open()
	for attempt := 0; attempt < 2; attempt++ {
		detail, err := s.Engine.GetThread(ctx, "thread")
		if err != nil || len(orchestration.Arr(orchestration.Obj(detail["projection"])["messages"])) != attempt {
			t.Fatalf("unexpected message count before attempt %d, err=%v", attempt, err)
		}
		if _, err := s.unary(ctx, method, cmd); err != nil {
			t.Fatal(err)
		}
		// defer_start persists an explicit hold. The worker may briefly own
		// the store lock while checking the new effect.
		deadline := time.Now().Add(2 * time.Second)
		for {
			resume, err := s.TryDrain()
			if err == nil {
				resume()
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("held queue blocked graceful replacement: %v", err)
			}
			time.Sleep(time.Millisecond)
		}
		if attempt == 0 {
			// Discard the reply and reopen the same storage in a fresh host.
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			s = open()
		}
	}
	detail, err := s.Engine.GetThread(ctx, "thread")
	if err != nil {
		t.Fatal(err)
	}
	p := orchestration.Obj(detail["projection"])
	if len(orchestration.Arr(p["messages"])) != 1 || len(orchestration.Arr(p["runs"])) != 1 {
		t.Fatal("duplicate send after worker restart")
	}
	run := orchestration.Obj(orchestration.Arr(p["runs"])[0])
	if run["status"] != "queued" || run["queueHeld"] != true {
		t.Fatal("worker restart released deferred message")
	}
}

func TestLaunchLostReplyAcrossWorkerReopen(t *testing.T) {
	for _, existing := range []bool{false, true} {
		t.Run(map[bool]string{false: "create", true: "reuse"}[existing], func(t *testing.T) {
			base := t.TempDir()
			ctx := context.Background()
			open := func() *Server {
				db, err := store.Open(base)
				if err != nil {
					t.Fatal(err)
				}
				return &Server{Store: db, Engine: orchestration.New(db)}
			}
			s := open()
			defer func() { s.Store.Close() }()
			if _, err := s.Engine.MutateProject(ctx, Object{"type": "project.create", "commandId": "project", "projectId": "project", "workspaceRoot": t.TempDir(), "title": "Project"}); err != nil {
				t.Fatal(err)
			}
			selection := Object{"instanceId": "codex", "model": "fixture"}
			if existing {
				if _, err := s.Engine.Dispatch(ctx, Object{"type": "thread.create", "commandId": "empty", "threadId": "thread", "projectId": "project", "title": "Empty", "modelSelection": selection}); err != nil {
					t.Fatal(err)
				}
			}
			input := func(text string) Object {
				return Object{"commandId": "launch", "threadId": "thread", "reuseExistingThread": true, "projectId": "project", "title": "Retry", "workspaceStrategy": Object{"type": "root"}, "modelSelection": selection, "runtimeMode": "full-access", "interactionMode": "default", "initialMessage": Object{"text": text, "attachments": []any{}}}
			}
			if existing {
				if _, err := s.Engine.MutateProject(ctx, Object{"type": "project.create", "commandId": "other-project", "projectId": "other", "workspaceRoot": t.TempDir(), "title": "Other"}); err != nil {
					t.Fatal(err)
				}
				misrouted := input("wrong project")
				misrouted["projectId"] = "other"
				if _, err := s.launchThread(ctx, misrouted); err == nil {
					t.Fatal("launch reused a thread from another project")
				}
			}
			cancelled, cancel := context.WithCancel(ctx)
			cancel()
			if _, err := s.launchThread(cancelled, input("unsent")); err == nil {
				t.Fatal("cancelled launch accepted")
			}
			first, err := s.launchThread(ctx, input("keep me"))
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Store.Close(); err != nil {
				t.Fatal(err)
			}
			s = open()
			if _, err := s.launchThread(ctx, input("different")); !errors.Is(err, store.ErrReceiptConflict) {
				t.Errorf("different payload must conflict: %v", err)
			}
			second, err := s.launchThread(ctx, input("keep me"))
			if err != nil {
				t.Fatalf("lost acknowledgement retry: %v", err)
			}
			if orchestration.Obj(first)["resumed"] != false || orchestration.Obj(second)["resumed"] != true {
				t.Fatal("only a replayed launch should be marked resumed")
			}
			before, after := orchestration.Obj(first)["sequence"], orchestration.Obj(second)["sequence"]
			if before == nil || fmt.Sprint(before) != fmt.Sprint(after) {
				t.Fatalf("launch receipt sequence changed: %v -> %v", before, after)
			}
			p := orchestration.Obj(orchestration.Obj(second)["projection"])
			messages := orchestration.Arr(p["messages"])
			effects, err := s.Store.Effects(ctx)
			if err != nil || len(effects) != 1 || len(messages) != 1 || len(orchestration.Arr(p["runs"])) != 1 || orchestration.Obj(messages[0])["text"] != "keep me" {
				t.Fatalf("expected one durable send: messages=%v effects=%v err=%v", messages, effects, err)
			}
			other := input("second launch")
			other["commandId"] = "other"
			if _, err := s.launchThread(ctx, other); err == nil {
				t.Fatal("unrelated launch appended to a non-empty thread")
			}
		})
	}
}
