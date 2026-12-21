package host

import (
	"bytes"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

type prefixOnlyWriter struct{ *httptest.ResponseRecorder }

func (w prefixOnlyWriter) ReadFrom(r io.Reader) (int64, error) {
	n, _ := io.CopyN(w.ResponseRecorder, r, 512)
	return n, os.ErrPermission
}

func TestStaticWithoutSocketFastPath(t *testing.T) {
	root := t.TempDir()
	s := &Server{Config: Config{WebRoot: root}}
	if err := os.Mkdir(filepath.Join(root, "rtc"), 0700); err != nil {
		t.Fatal(err)
	}
	data := bytes.Repeat([]byte("test"), 4096)
	for _, name := range []string{"index.html", "rtc/tailcat.wasm"} {
		if err := os.WriteFile(filepath.Join(root, name), data, 0600); err != nil {
			t.Fatal(err)
		}
		serve := s.static
		if name != "index.html" {
			serve = s.rtcStatic
		}
		for _, partial := range []bool{false, true} {
			req := httptest.NewRequest("GET", "/"+name, nil)
			want, code := data, 200
			if partial {
				req.Header.Set("Range", "bytes=5-6000")
				want, code = data[5:6001], 206
			}
			w := prefixOnlyWriter{httptest.NewRecorder()}
			serve(w, req)
			if w.Code != code || !bytes.Equal(w.Body.Bytes(), want) {
				t.Fatalf("%s status=%d bytes=%d", name, w.Code, w.Body.Len())
			}
		}
	}
}

func TestRTCStaticAcrossReleases(t *testing.T) {
	root := t.TempDir()
	s := &Server{Config: Config{WebRoot: root}}
	if err := os.Mkdir(filepath.Join(root, "rtc"), 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "rtc", "tailcat.wasm")
	install := func(data string) {
		t.Helper()
		if err := os.WriteFile(file+".next", []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if old, err := os.Stat(file); err == nil {
			if err := os.Chtimes(file+".next", old.ModTime(), old.ModTime()); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Rename(file+".next", file); err != nil {
			t.Fatal(err)
		}
	}
	get := func(tag, encoding string, code int) string {
		t.Helper()
		r := httptest.NewRequest("GET", "/rtc/tailcat.wasm", nil)
		if tag != "" {
			r.Header.Set("If-None-Match", tag)
		}
		r.Header.Set("Accept-Encoding", encoding)
		w := httptest.NewRecorder()
		s.rtcStatic(w, r)
		if w.Code != code || (code == 304 && w.Body.Len() != 0) || w.Header().Get("ETag") == "" {
			t.Fatalf("unexpected cache response: %d (%d bytes)", w.Code, w.Body.Len())
		}
		return w.Header().Get("ETag")
	}
	install("v1")
	first := get("", "", 200)
	install("v1")
	get(first, "", 304)
	install("v2")
	second := get(first, "", 200)
	if err := os.WriteFile(file+".gz", []byte("gzip"), 0600); err != nil {
		t.Fatal(err)
	}
	compressed := get(second, "gzip", 200)
	get(compressed, "gzip", 304)
	get(second, "", 304)
}

func TestRTCStatic(t *testing.T) {
	root := t.TempDir()
	s := &Server{Config: Config{WebRoot: root}}
	if err := os.Mkdir(filepath.Join(root, "rtc"), 0700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{"index.html": "html", "rtc/tailcat.wasm": "plain", "rtc/tailcat.wasm.gz": "compressed"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct{ accept, encoding, body string }{{"br, gzip", "gzip", "compressed"}, {"gzip;q=0", "", "plain"}, {"", "", "plain"}} {
		r := httptest.NewRequest("GET", "/rtc/tailcat.wasm", nil)
		r.Header.Set("Accept-Encoding", tc.accept)
		w := httptest.NewRecorder()
		s.rtcStatic(w, r)
		if w.Code != 200 || w.Header().Get("Content-Type") != "application/wasm" || w.Header().Get("Content-Encoding") != tc.encoding || w.Body.String() != tc.body {
			t.Fatalf("%s: %d %v", tc.accept, w.Code, w.Header())
		}
		r.Header.Set("If-Modified-Since", w.Header().Get("Last-Modified"))
		w = httptest.NewRecorder()
		s.rtcStatic(w, r)
		if w.Code != 304 || w.Body.Len() != 0 {
			t.Fatalf("expected cached response, got %d", w.Code)
		}
	}
	for _, path := range []string{"/rtc/wasm_exec.js", "/rtc/../index.html", "/rtc/tailcat.wasm.gz"} {
		w := httptest.NewRecorder()
		s.rtcStatic(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 404 {
			t.Errorf("unexpected fallback for %s", path)
		}
	}
}
