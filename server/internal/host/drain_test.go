package host

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"t3lite.local/server/internal/auth"
)

func TestDrainRefusesPendingProviderSetup(t *testing.T) {
	s, ctx := archiveFixture(t)
	flow, err := s.unary(ctx, "provider.auth.start", Object{"instanceId": "codex", "methodId": "api-key"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.TryDrain(); err == nil {
		t.Fatal("drained with provider sign-in pending")
	}
	if _, err := s.unary(ctx, "provider.auth.cancel", Object{"instanceId": "codex", "flowId": flow.(Object)["flowId"]}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TryDrain(); err != nil {
		t.Fatal(err)
	}
}

func TestDrainRefusesHTTPMutationAndAllowsIdleConnections(t *testing.T) {
	s, ctx := archiveFixture(t)
	issued, err := s.Auth.Issue(auth.IssueInput{})
	if err != nil {
		t.Fatal(err)
	}
	const method = "server.updateSettings"
	s.Config.RPCScopes = map[string]string{method: "settings:write"}
	c := socket{server: s, session: &auth.Session{SessionID: issued.SessionID, Method: issued.Method, Subject: issued.Subject, Scopes: issued.Scopes}}
	deliver := func() {
		c.handle(ctx, nil, nil, method, Object{"patch": Object{"idleCompaction": "off"}}, false, true)
	}
	mutation := s.drainHTTP(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		if _, err := s.TryDrain(); err == nil {
			t.Fatal("drained during a POST")
		}
	}))
	mutation.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/", nil))

	var resume func()
	stream := s.drainHTTP(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		resume, err = s.TryDrain()
		if err != nil {
			t.Fatal(err)
		}
	}))
	stream.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/ws", nil))
	if _, err := s.TryDrain(); err == nil {
		t.Fatal("second drain took ownership")
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest("POST", "/api/projects/mutate", nil))
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Location") != "" {
		t.Fatalf("expected 503 without redirect: %v", w.Result())
	}
	deliver()
	if s.Settings.Get()["idleCompaction"] == "off" {
		t.Fatal("existing socket mutated settings during drain")
	}
	if _, err := s.unary(ctx, "orchestration.launchThread", Object{}); !errors.Is(err, errDraining) {
		t.Fatalf("launch bypassed drain: %v", err)
	}
	resume()
	deliver()
	if s.Settings.Get()["idleCompaction"] != "off" {
		t.Fatal("existing socket did not resume")
	}
	if _, err := s.TryDrain(); err != nil {
		t.Fatal(err)
	}
	resume()
	if _, err := s.unary(ctx, method, Object{}); !errors.Is(err, errDraining) {
		t.Fatal("stale resume released the next drain")
	}
	// Close must not need a resume on successful handoff.
}
