package host

import (
	"context"
	"github.com/coder/websocket"
	"os"
	"path/filepath"
	"t3lite.local/server/internal/auth"
	"t3lite.local/server/internal/clientlogs"
	"t3lite.local/server/internal/orchestration"
	"testing"
	"time"
)

func TestClientDiagnosticsSocket(t *testing.T) {
	s, _ := shellResumeFixture(t)
	base := s.Config.BaseDir
	if err := os.WriteFile(filepath.Join(base, "userdata", "environment-id"), []byte(s.Config.EnvironmentID), 0600); err != nil {
		t.Fatal(err)
	}
	conn, ctx := shellSocket(t, s)
	send := func(id string, p Object) {
		shellWrite(t, ctx, conn, Object{"_tag": "Request", "id": id, "tag": clientlogs.Method, "payload": p, "headers": []any{}})
	}
	expect := func(want string) Object {
		t.Helper()
		frame := shellRead(t, ctx, conn)
		r := orchestration.Obj(orchestration.Obj(frame["exit"])["value"])
		if r["status"] != want {
			t.Fatalf("expected %s, got %v", want, frame)
		}
		return r
	}
	send("invalid", Object{"action": "wait", "events": []any{}})
	expect("denied")
	send("extra", Object{"action": "upload", "events": []any{}, "secret": "private"})
	expect("denied")
	payload := Object{"action": "respond", "events": []any{Object{"atMs": 0, "event": "sync", "route": "wss"}}}
	send("unsolicited", payload)
	expect("denied")
	send("interrupted", Object{"action": "wait"})
	waitGrant := func() string {
		t.Helper()
		var id string
		for until := time.Now().Add(time.Second); time.Now().Before(until); {
			l, err := clientlogs.Query(base, "list", "")
			if err != nil {
				t.Fatal(err)
			}
			if len(l.Grants) == 1 {
				id = l.Grants[0]
				break
			}
			time.Sleep(time.Millisecond)
		}
		if id == "" {
			t.Fatal("missing grant")
		}
		return id
	}
	canceled := waitGrant()
	shellWrite(t, ctx, conn, Object{"_tag": "Interrupt", "requestId": "interrupted"})
	expect("expired")
	if _, err := clientlogs.Query(base, "pull", canceled); err == nil {
		t.Fatal("interrupted grant was still live")
	}
	send("wait", Object{"action": "wait"})
	id := waitGrant()
	if !s.drain.TryLock() {
		t.Fatal("wait blocked drain")
	}
	s.drain.Unlock()
	q, err := clientlogs.Query(base, "pull", id)
	if err != nil {
		t.Fatal(err)
	}
	expect("requested")
	send("response", payload)
	if expect("stored")["code"] != q.Code {
		t.Fatal("report mismatch")
	}
	send("replay", payload)
	expect("denied")
	if _, err = clientlogs.Query(base, "show", q.Code); err != nil {
		t.Fatal(err)
	}
	sessions, err := s.Auth.List()
	if err != nil || len(sessions) != 1 {
		t.Fatalf("sessions %d %v", len(sessions), err)
	}
	if ok, err := s.Auth.Revoke(sessions[0].SessionID); err != nil || !ok {
		t.Fatal("revoke failed", err)
	}
	if _, err = clientlogs.Query(base, "show", q.Code); err == nil {
		t.Fatal("report after revocation")
	}
}

func TestClientDiagnosticsRequiresSessionAndScope(t *testing.T) {
	s, _ := shellResumeFixture(t)
	rejected := false
	c := &socket{server: s, ctx: t.Context(), reject: func(websocket.StatusCode, string) { rejected = true }}
	c.handle(t.Context(), nil, "x", clientlogs.Method, Object{"action": "wait"}, false, false)
	if !rejected {
		t.Fatal("missing session accepted")
	}
	issued, err := s.Auth.Issue(auth.IssueInput{Scopes: []string{"filesystem:read"}})
	if err != nil {
		t.Fatal(err)
	}
	sessions, err := s.Auth.List()
	if err != nil || len(sessions) != 1 || sessions[0].SessionID != issued.SessionID {
		t.Fatal("limited session unavailable")
	}
	session := &sessions[0]
	if s.Auth.CheckSession(session) != nil || s.guardPayload(session, clientlogs.Method, nil) == nil {
		t.Fatal("limited scope accepted")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c.ctx = ctx
	if err := c.receive([]byte(`{"_tag":"Request","tag":"server.clientDiagnostics","id":"test","payload":{"action":"wait","action":"upload"}}`)); err == nil {
		t.Fatal("duplicate keys")
	}
}
