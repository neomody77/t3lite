package assets

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

const relayCookie = "t3_session_1234=browser"

func TestBrowserRelay(t *testing.T) {
	t.Setenv("T3LITE_RTC_ASSETS", "")
	request := httptest.NewRequest("GET", "/", nil)
	request.Header.Set("X-T3lite-Relay", "1")
	if newRelayBudget().browserRelay(request) {
		t.Fatal("experimental routing should be disabled by default")
	}
	t.Setenv("T3LITE_RTC_ASSETS", "1")
	for _, tc := range []struct {
		host, cookie, proto, marker string
		want                        bool
	}{
		{"example.test", relayCookie, "", "", true},
		{"example.test", "other=x", "", "", false},
		{"example.test", "", "", "1", true},
		{"localhost:3000", relayCookie, "", "", false},
		{"[::1]:3000", relayCookie, "", "", false},
		{"127.0.0.1:3000", relayCookie, "https", "", true},
		{"127.0.0.1:3000", "", "https", "", false},
	} {
		r := httptest.NewRequest("GET", "http://"+tc.host+"/", nil)
		r.Header.Set("Cookie", tc.cookie)
		r.Header.Set("X-Forwarded-Proto", tc.proto)
		r.Header.Set("X-T3lite-Relay", tc.marker)
		if newRelayBudget().browserRelay(r) != tc.want {
			t.Errorf("unexpected routing for %+v", tc)
		}
	}
}

func TestRelayRewrittenHost(t *testing.T) {
	t.Setenv("T3LITE_RTC_ASSETS", "1")
	for key, value := range map[string]string{"Origin": "https://example.test", "Referer": "https://example.test/path", "X-Forwarded-Host": "example.test"} {
		r := httptest.NewRequest("GET", "http://localhost:3000/", nil)
		r.Header.Set("Cookie", relayCookie)
		r.Header.Set(key, value)
		if !newRelayBudget().browserRelay(r) {
			t.Errorf("missed proxy with %s", key)
		}
	}
}

func TestTailcatRelayWithoutPionOffer(t *testing.T) {
	t.Setenv("T3LITE_RTC_ASSETS", "")
	s := new(Service)
	s.EnableBrowserRelayBudget(123456)
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("X-T3lite-Relay", "1")
	if !s.relay.browserRelay(r) || s.relay.limit.Limit() != 123456 || newRelayBudget().browserRelay(r) {
		t.Fatal("expected only this service to limit fallback transfers")
	}
}

func TestRelayConfiguration(t *testing.T) {
	t.Setenv("T3LITE_RTC_ASSETS", "1")
	t.Setenv("T3LITE_RTC_RELAY_BYTES_PER_SEC", "-1")
	t.Setenv("T3LITE_RTC_RELAY_CONCURRENCY", "invalid")
	if b := newRelayBudget(); b.limit.Limit() != 524288 || b.maxActive != 2 {
		t.Fatal("invalid settings should use defaults")
	}
	t.Setenv("T3LITE_RTC_RELAY_BYTES_PER_SEC", "0")
	if b := newRelayBudget(); b.limit != nil || b.maxActive != 2 {
		t.Fatal("zero should disable only byte throttling")
	}
}

// A real HTTP response may expose this fast path to io.Copy.
type fastResponse struct{ *httptest.ResponseRecorder }

func (fastResponse) ReadFrom(io.Reader) (int64, error) { panic("unexpected ReaderFrom bypass") }

func TestRelaySharedRateAndRange(t *testing.T) {
	t.Setenv("T3LITE_RTC_ASSETS", "1")
	t.Setenv("T3LITE_RTC_RELAY_BYTES_PER_SEC", "10")
	s, mux, _ := fixture(t)
	u, err := s.CreateUploadURL(Object{"type": "file", "name": "notes.txt", "mimeType": "text/plain", "sizeBytes": 5})
	if err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		w := request(mux, "POST", text(u["relativeUrl"]), "hello", "X-T3lite-Relay", "1")
		if w.Code != 204 {
			t.Fatalf("upload: %d %s", w.Code, w.Body)
		}
		link, err := s.CreateURL(t.Context(), Object{"_tag": "attachment", "attachmentId": u["attachmentId"], "fileName": "notes.txt"})
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("GET", "http://example.test"+text(link["relativeUrl"]), nil)
		r.Header.Set("Cookie", relayCookie)
		r.Header.Set("Range", "bytes=1-3")
		w = httptest.NewRecorder()
		mux.ServeHTTP(fastResponse{w}, r)
		if w.Code != 206 || w.Body.String() != "ell" || w.Header().Get("Content-Range") != "bytes 1-3/5" {
			t.Fatalf("range: %d %s", w.Code, w.Body)
		}
		// Eight bytes at 10 B/s with one initial token across both directions.
		if elapsed := time.Since(start); elapsed != 700*time.Millisecond {
			t.Fatalf("elapsed %v", elapsed)
		}
		if a, j, u, d := s.RelayStats(); a != 0 || j != 0 || u != 5 || d != 3 {
			t.Fatalf("stats %d %d %d %d", a, j, u, d)
		}
	})
}

func TestRelayOverloadAndCancellation(t *testing.T) {
	t.Setenv("T3LITE_RTC_ASSETS", "1")
	t.Setenv("T3LITE_RTC_RELAY_BYTES_PER_SEC", "1")
	t.Setenv("T3LITE_RTC_RELAY_CONCURRENCY", "1")
	s, mux, root := fixture(t)
	if err := os.WriteFile(filepath.Join(root, "page.html"), []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	link, err := s.CreateURL(t.Context(), Object{"_tag": "workspace-file", "threadId": "thread-test", "path": "page.html"})
	if err != nil {
		t.Fatal(err)
	}
	path := text(link["relativeUrl"])
	u, err := s.CreateUploadURL(Object{"type": "file", "name": "notes.txt", "mimeType": "text/plain", "sizeBytes": 5})
	if err != nil {
		t.Fatal(err)
	}
	url := text(u["relativeUrl"])
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		r := httptest.NewRequestWithContext(ctx, "POST", "http://example.test"+url, strings.NewReader("hello"))
		r.Header.Set("Cookie", relayCookie)
		go mux.ServeHTTP(httptest.NewRecorder(), r)
		synctest.Wait()
		if w := request(mux, "GET", path, "", "Cookie", relayCookie); w.Code != 429 || w.Header().Get("Retry-After") == "" {
			t.Fatalf("overload: %d", w.Code)
		}
		if w := request(mux, "POST", url, "short!", "Cookie", relayCookie); w.Code != 400 {
			t.Fatalf("invalid size: %d", w.Code)
		}
		if w := request(mux, "GET", path+"bad", "", "Cookie", relayCookie); w.Code != 404 {
			t.Fatalf("bad signature: %d", w.Code)
		}
		if w := request(mux, "GET", path, ""); w.Code != 200 {
			t.Fatalf("non-browser: %d", w.Code)
		}
		direct := httptest.NewRequest(http.MethodGet, "http://example.test"+path, nil)
		direct.Header.Set("X-T3lite-Relay", "1")
		w := httptest.NewRecorder()
		s.ServeDirect(w, direct, func(string) error { return nil })
		if w.Code != 200 || w.Body.String() != "hello" {
			t.Fatalf("direct: %d", w.Code)
		}
		cancel()
		synctest.Wait()
		if a, j, _, d := s.RelayStats(); a != 0 || j != 1 || d != 0 {
			t.Fatalf("after cancellation: active=%d rejected=%d downloaded=%d", a, j, d)
		}
		if entries, err := os.ReadDir(s.dir); err != nil || len(entries) != 0 {
			t.Fatalf("cancelled upload left files: %v %v", entries, err)
		}
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		download := httptest.NewRequestWithContext(ctx, "GET", "http://example.test"+path, nil)
		download.Header.Set("Cookie", relayCookie)
		out := httptest.NewRecorder()
		go mux.ServeHTTP(out, download)
		synctest.Wait()
		if a, _, _, _ := s.RelayStats(); a != 1 {
			t.Fatal("expected a throttled download")
		}
		stop()
		synctest.Wait()
		if a, _, _, d := s.RelayStats(); a != 0 || d >= 5 || d != int64(out.Body.Len()) {
			t.Fatalf("cancelled download active=%d bytes=%d", a, d)
		}

	})
}
