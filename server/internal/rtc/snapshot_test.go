package rtc

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSnapshotChannelScope(t *testing.T) {
	service := &Service{}
	p := &peer{service: service, ctx: t.Context()}
	zero := int64(0)
	const protocol = "x-t3-orchestration-protocol"
	req := request{Method: "GET", Path: "/api/orchestration/shell?resumeFrom=42", Headers: map[string]string{protocol: "2"}, Size: &zero}
	if _, ok := p.newStream(req); ok {
		t.Fatal("accepted without snapshot capability")
	}
	service.RegisterSnapshots(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("resumeFrom") != "42" || r.Header.Get(protocol) != "2" {
			t.Fatal("missing protocol or cursor")
		}
		w.WriteHeader(204)
	}, func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("threadId") != "t-42" || r.PathValue("view") != "history" || r.URL.Query().Get("cursor") != "a+b" {
			t.Fatal("incorrect thread parameters")
		}
		w.WriteHeader(204)
	})
	for _, path := range []string{req.Path, "/api/orchestration/threads/t-42/history?cursor=a%2Bb"} {
		req.Path = path
		st, ok := p.newStream(req)
		if !ok {
			t.Fatal("valid snapshot rejected")
		}
		defer st.cancel()
		out := httptest.NewRecorder()
		service.snapshots.ServeHTTP(out, st.req)
		if out.Code != 204 {
			t.Fatal("snapshot did not reach registered handler")
		}
	}
	for _, path := range []string{"/api/orchestration/threads/../shell", "/api/orchestration/threads/t%2F42", "/api/orchestration/threads/t/delete", "/api/orchestration/%73hell", "/api/projects", "/ws", "https://example.test/api/orchestration/shell"} {
		req.Path = path
		if _, ok := p.newStream(req); ok {
			t.Fatalf("unexpected path %q", path)
		}
	}
	req.Path = "/api/orchestration/shell"
	for _, h := range []map[string]string{nil, {protocol: "1"}, {protocol: "2", "authorization": "invalid"}} {
		req.Headers = h
		if _, ok := p.newStream(req); ok {
			t.Fatal("accepted invalid headers")
		}
	}
	req.Method = "POST"
	req.Headers = map[string]string{protocol: "2"}
	if _, ok := p.newStream(req); ok {
		t.Fatal("accepted mutation")
	}

	req.Method = "GET"
	req.Path = "/api/orchestration/shell"
	req.Headers = map[string]string{protocol: "2", "accept-encoding": "gzip"}
	st, ok := p.newStream(req)
	if !ok {
		t.Fatal("rejected valid accept-encoding: gzip on snapshot")
	}
	defer st.cancel()
	if st.req.Header.Get("Accept-Encoding") != "gzip" {
		t.Fatalf("expected Accept-Encoding gzip forwarded, got %q", st.req.Header.Get("Accept-Encoding"))
	}
	for _, bad := range []map[string]string{
		{protocol: "2", "accept-encoding": "br"},
		{protocol: "2", "accept-encoding": "gzip, br"},
		{protocol: "2", "content-encoding": "gzip"},
		{"accept-encoding": "gzip"},
	} {
		req.Headers = bad
		if _, ok := p.newStream(req); ok {
			t.Fatalf("accepted invalid snapshot headers %v", bad)
		}
	}
}
