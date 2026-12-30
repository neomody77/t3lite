package host

import (
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHTTPJSONGzipCompression(t *testing.T) {
	s, ctx, token := boundedFixtureServer(t)
	threadID := "gzip-thread"
	seedBoundedHostThread(t, s, ctx, threadID, 15)

	// Seed a few more threads so shell JSON crosses minJSONGzipBytes cleanly.
	for i := 0; i < 6; i++ {
		id := threadID + "-" + string(rune('a'+i))
		if _, err := s.Engine.Dispatch(ctx, Object{
			"type":           "thread.create",
			"commandId":      "gzip-create-" + id,
			"threadId":       id,
			"projectId":      "host-project",
			"title":          "gzip shell title " + strings.Repeat("padding-", 12) + id,
			"modelSelection": Object{"instanceId": "codex", "model": "gpt-5.4"},
		}); err != nil {
			t.Fatal(err)
		}
	}

	assertGzip := func(path string) {
		t.Helper()
		recRaw := httptest.NewRecorder()
		reqRaw := httptest.NewRequest(http.MethodGet, path, nil)
		reqRaw.Header.Set("Authorization", "Bearer "+token)
		reqRaw.Header.Set("X-T3-Orchestration-Protocol", "2")
		s.Handler().ServeHTTP(recRaw, reqRaw)
		if recRaw.Code != http.StatusOK {
			t.Fatalf("%s raw status %d: %s", path, recRaw.Code, recRaw.Body.String())
		}
		if recRaw.Header().Get("Content-Encoding") != "" {
			t.Fatalf("%s unexpected raw content-encoding: %q", path, recRaw.Header().Get("Content-Encoding"))
		}

		recGz := httptest.NewRecorder()
		reqGz := httptest.NewRequest(http.MethodGet, path, nil)
		reqGz.Header.Set("Authorization", "Bearer "+token)
		reqGz.Header.Set("X-T3-Orchestration-Protocol", "2")
		reqGz.Header.Set("Accept-Encoding", "gzip")
		s.Handler().ServeHTTP(recGz, reqGz)
		if recGz.Code != http.StatusOK {
			t.Fatalf("%s gz status %d", path, recGz.Code)
		}
		if recGz.Header().Get("Content-Encoding") != "gzip" {
			t.Fatalf("%s expected gzip content-encoding, got %q (raw=%d)", path, recGz.Header().Get("Content-Encoding"), recRaw.Body.Len())
		}
		if !strings.Contains(recGz.Header().Get("Vary"), "Accept-Encoding") {
			t.Fatalf("%s missing Vary: Accept-Encoding", path)
		}
		if recGz.Body.Len() >= recRaw.Body.Len() {
			t.Fatalf("%s gz (%d) not smaller than raw (%d)", path, recGz.Body.Len(), recRaw.Body.Len())
		}
		gz, err := gzip.NewReader(recGz.Body)
		if err != nil {
			t.Fatalf("%s invalid gzip: %v", path, err)
		}
		defer gz.Close()
		plain, err := io.ReadAll(gz)
		if err != nil {
			t.Fatalf("%s gunzip failed: %v", path, err)
		}
		if !json.Valid(plain) {
			t.Fatalf("%s gunzipped body invalid JSON", path)
		}
		if string(plain) != recRaw.Body.String() {
			t.Fatalf("%s gunzipped body differs from raw JSON", path)
		}
	}

	assertGzip("/api/orchestration/shell")
	assertGzip("/api/orchestration/threads/" + threadID + "/bounded?compactTurnItems=1&dedupeBodies=1&compactIds=1&deferWork=1")
}
