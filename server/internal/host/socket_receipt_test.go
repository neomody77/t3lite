package host

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"t3lite.local/server/internal/auth"
	"t3lite.local/server/internal/compat"
	"t3lite.local/server/internal/orchestration"
)

func TestSocketReceiptPriority(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stream := &testRPCStream{out: make(chan []byte)}
		c := &socket{ctx: t.Context(), conn: stream}
		// The unbuffered transport holds the first write in flight.
		for i, frame := range []string{"active", "sync1", "sync2", "ack1", "ack2"} {
			go func() {
				if err := c.writeFrame(frame, i >= 3); err != nil {
					t.Error(err)
				}
			}()
			synctest.Wait()
		}
		for _, want := range []string{`"active"`, `"ack1"`, `"ack2"`, `"sync1"`, `"sync2"`} {
			if got := string(<-stream.out); got != want {
				t.Fatalf("got %s, want %s", got, want)
			}
		}
		synctest.Wait()
	})
}

func TestSocketReceiptBeforeProviderCompletion(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	base := t.TempDir()
	s, err := New(ctx, Config{BaseDir: base, Cwd: base, EnvironmentID: "receipt-test", BaseURL: "http://fixture.invalid", RPCScopes: compat.RPCScopes(), DisableDetachedRunners: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	started, release, done := make(chan struct{}, 2), make(chan struct{}), make(chan struct{}, 2)
	defer close(release)
	s.Engine.Runner = func(ctx context.Context, _ orchestration.RunRequest, _ func(orchestration.RunEvent) error) error {
		started <- struct{}{}
		defer func() { done <- struct{}{} }()
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if _, err = s.Engine.MutateProject(ctx, Object{"type": "project.create", "commandId": "proj", "projectId": "proj", "workspaceRoot": base, "title": "Project"}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Engine.Dispatch(ctx, Object{"type": "thread.create", "commandId": "create", "threadId": "thr", "projectId": "proj", "title": "Thread", "modelSelection": Object{"instanceId": "codex", "model": "test"}}); err != nil {
		t.Fatal(err)
	}
	pair, err := s.Auth.CreatePairing(auth.PairingInput{})
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(Object{"credential": pair.Credential})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	s.Auth.Register(mux)
	r := httptest.NewRequest("POST", "http://localhost/api/auth/browser-session", bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
	r.AddCookie(w.Result().Cookies()[0])
	session, err := s.Auth.Authenticate(r)
	if err != nil {
		t.Fatal(err)
	}
	stream := &testRPCStream{out: make(chan []byte, 2)}
	c := &socket{ctx: ctx, server: s, session: session, conn: stream, requests: make(map[string]*requestState)}
	defer c.wg.Wait()
	cmd := Object{"type": "message.dispatch", "createdBy": "user", "creationSource": "web", "commandId": "send", "threadId": "thr", "messageId": "msg", "text": "hold", "attachments": []any{}, "dispatchMode": Object{"type": "queue_after_active"}}
	var sequence float64
	for id := 1; id <= 2; id++ {
		raw, err := json.Marshal(Object{"_tag": "Request", "id": id, "tag": "orchestration.dispatchCommand", "payload": cmd})
		if err != nil {
			t.Fatal(err)
		}
		if err = c.receive(raw); err != nil {
			t.Fatal(err)
		}
		select {
		case b := <-stream.out:
			var frame Object
			if err = json.Unmarshal(b, &frame); err != nil {
				t.Fatal(err)
			}
			exit := orchestration.Obj(frame["exit"])
			seq, _ := orchestration.Obj(exit["value"])["sequence"].(float64)
			if frame["_tag"] != "Exit" || frame["requestId"] != float64(id) || exit["_tag"] != "Success" || seq <= 0 || id == 2 && seq != sequence {
				t.Fatalf("unexpected receipt %s", b)
			}
			sequence = seq
		case <-ctx.Done():
			t.Fatal("no receipt while provider blocked")
		}
		detail, err := s.Engine.GetThread(ctx, "thr")
		if err != nil {
			t.Fatal(err)
		}
		if snapshot, ok := detail["snapshotSequence"].(int64); !ok || float64(snapshot) < sequence {
			t.Fatalf("stored sequence %v behind receipt %v", detail["snapshotSequence"], sequence)
		}
		projection := orchestration.Obj(detail["projection"])
		if runs := orchestration.Arr(projection["runs"]); len(runs) != 1 {
			t.Fatalf("got %d persisted runs, want one", len(runs))
		}
		messages := orchestration.Arr(projection["messages"])
		if len(messages) != 1 || orchestration.Obj(messages[0])["id"] != "msg" || orchestration.Obj(messages[0])["text"] != "hold" {
			t.Fatalf("persisted messages: %v", messages)
		}
	}
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("provider did not start")
	}
	select {
	case <-done:
		t.Fatal("provider completed before release")
	default:
	}
}
