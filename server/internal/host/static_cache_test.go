package host

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestStaticCacheHeaders(t *testing.T) {
	webRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(webRoot, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"index.html":            "<html>ok</html>",
		"t3lite-assets-sw.js":   "// sw",
		"favicon.ico":           "ico",
		"assets/app-abc123.js":  "console.log(1)",
	}
	for rel, content := range files {
		if err := os.WriteFile(filepath.Join(webRoot, filepath.FromSlash(rel)), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	s := &Server{Config: Config{WebRoot: webRoot}}

	cases := []struct {
		path        string
		wantStatus  int
		wantControl string
	}{
		{"/", 200, "no-store"},
		{"/index.html", 200, "no-store"},
		{"/threads/123", 200, "no-store"},
		{"/t3lite-assets-sw.js", 200, "no-store"},
		{"/assets/app-abc123.js", 200, "public, max-age=31536000, immutable"},
		{"/assets/missing-chunk.js", 404, ""},
		{"/favicon.ico", 200, "public, no-cache"},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", tc.path, nil)
		s.static(rec, req)
		if rec.Code != tc.wantStatus {
			t.Fatalf("%s: got status %d, want %d", tc.path, rec.Code, tc.wantStatus)
		}
		if tc.wantControl != "" {
			if got := rec.Header().Get("Cache-Control"); got != tc.wantControl {
				t.Fatalf("%s: got Cache-Control %q, want %q", tc.path, got, tc.wantControl)
			}
		}
	}
}
