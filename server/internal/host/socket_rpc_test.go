package host

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"t3lite.local/server/internal/auth"
	"t3lite.local/server/internal/connview"
)

type testRPCStream struct {
	ready, closed chan struct{}
	once          sync.Once
	in, out       chan []byte
}

func (c *testRPCStream) Ready() error    { close(c.ready); return nil }
func (c *testRPCStream) CloseNow() error { c.once.Do(func() { close(c.closed) }); return nil }
func (c *testRPCStream) ReadMessage(ctx context.Context) ([]byte, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case b := <-c.in:
		return b, nil
	}
}
func (c *testRPCStream) WriteMessage(ctx context.Context, b []byte) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case c.out <- b:
		return nil
	}
}

type pathRPCStream struct{ *testRPCStream }

func (pathRPCStream) ConnectionPath() string { return "peer_relay" }

func TestTailcatRPCAdmissionAndRevocation(t *testing.T) {
	t.Setenv("T3LITE_TRANSPORT_DEBUG", "")
	base := t.TempDir()
	defer connview.Start(base, connview.Standalone)()
	connections := func() []connview.Connection {
		t.Helper()
		report, err := connview.Query(base)
		if err != nil || len(report.Processes) != 1 {
			t.Fatal(report, err)
		}
		return report.Processes[0].Connections
	}
	s, _ := archiveFixture(t)
	p, err := s.Auth.CreatePairing(auth.PairingInput{})
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]string{"credential": p.Credential})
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
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	c := &testRPCStream{ready: make(chan struct{}), closed: make(chan struct{}), in: make(chan []byte, 2), out: make(chan []byte, 2)}
	s.drain.Lock()
	s.tailcatRPC(ctx, session, c)
	s.drain.Unlock()
	for _, change := range []func(*auth.Session){
		func(v *auth.Session) { v.Method = "bearer-access-token" },
		func(v *auth.Session) { v.PeerLink = true },
		func(v *auth.Session) { v.ProofKeyThumbprint = "dpop" },
		func(v *auth.Session) { v.Subject = "guest" },
		func(v *auth.Session) { v.Scopes = []string{"orchestration:read"} },
	} {
		v := *session
		change(&v)
		s.tailcatRPC(ctx, &v, c)
	}
	select {
	case <-c.ready:
		t.Fatal("unauthorized ready")
	default:
	}
	done := make(chan struct{})
	go func() { defer close(done); s.tailcatRPC(ctx, session, pathRPCStream{c}) }()
	wait := func(ch chan struct{}) {
		t.Helper()
		select {
		case <-ch:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	wait(c.ready)
	request := []byte(`[{"_tag":"Ping","path":"direct"},{"_tag":"Request","id":1,"tag":"not.registered","payload":{}}]`)
	c.in <- request
	var written uint64
	for _, tag := range []string{"Pong", "Exit"} {
		select {
		case b := <-c.out:
			written += uint64(len(b))
			var reply Object
			if json.Unmarshal(b, &reply) != nil || reply["_tag"] != tag {
				t.Fatalf("unexpected %s", b)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	for {
		rows := connections()
		if len(rows) == 1 && rows[0].Transport == "rtc_rpc_8890" && rows[0].Path == "peer_relay" && rows[0].ReadBytes == uint64(len(request)) && rows[0].WrittenBytes == written {
			break
		}
		if ctx.Err() != nil {
			t.Fatalf("unexpected connections: %+v", rows)
		}
		time.Sleep(time.Millisecond)
	}
	if _, err = s.Auth.Revoke(session.SessionID); err != nil {
		t.Fatal(err)
	}
	wait(c.closed)
	wait(done)
	if rows := connections(); len(rows) != 0 {
		t.Fatalf("revoked: %+v", rows)
	}
}
