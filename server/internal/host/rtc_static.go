package host

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
)

// Cache validators by representation, never by request URL. An atomic release swap
// can preserve mtimes or change them without changing the multi-megabyte WASM.
type rtcTagCache struct {
	mu      sync.Mutex
	entries map[string]rtcTag
}

type rtcTag struct {
	info os.FileInfo
	etag string
}

func (c *rtcTagCache) tag(name string, f *os.File, info os.FileInfo) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if prev, ok := c.entries[name]; ok && os.SameFile(prev.info, info) && prev.info.Size() == info.Size() && prev.info.ModTime().Equal(info.ModTime()) {
		return prev.etag, nil
	}
	h := sha256.New()
	if _, err := io.CopyN(h, io.NewSectionReader(f, 0, info.Size()), info.Size()); err != nil {
		return "", err
	}
	if c.entries == nil {
		c.entries = make(map[string]rtcTag)
	}
	tag := `"` + hex.EncodeToString(h.Sum(nil)) + `"`
	c.entries[name] = rtcTag{info, tag}
	return tag, nil
}

// Keep static delivery on the buffered HTTP path. On restricted macOS sockets
// the sendfile fast path can fail after net/http has sent its 512-byte prefix.
// Hide io.ReaderFrom, retaining ServeContent's conditional and Range handling.
type staticWriter struct{ http.ResponseWriter }

// Keep the relatively large WASM payload off the HTML path. Missing runtime
// assets must return 404 rather than the single-page application's index.html.
func (s *Server) rtcStatic(w http.ResponseWriter, r *http.Request) {
	var contentType string
	switch r.URL.Path {
	case "/rtc/tailcat.wasm":
		contentType = "application/wasm"
	case "/rtc/wasm_exec.js":
		contentType = "text/javascript; charset=utf-8"
	case "/rtc/LICENSES.txt":
		contentType = "text/plain; charset=utf-8"
	default:
		http.NotFound(w, r)
		return
	}
	root, err := os.OpenRoot(s.Config.WebRoot)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer root.Close()
	name := strings.TrimPrefix(r.URL.Path, "/")
	w.Header().Add("Vary", "Accept-Encoding")
	var f *os.File
	if acceptsGzip(r.Header.Get("Accept-Encoding")) {
		if f, err = root.Open(name + ".gz"); err == nil {
			w.Header().Set("Content-Encoding", "gzip")
		}
	}
	if f == nil {
		f, err = root.Open(name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil || !stat.Mode().IsRegular() {
		w.Header().Del("Content-Encoding")
		http.NotFound(w, r)
		return
	}
	tag, err := s.rtcTags.tag(name+":"+w.Header().Get("Content-Encoding"), f, stat)
	if err != nil {
		w.Header().Del("Content-Encoding")
		http.Error(w, "RTC resource unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("ETag", tag)
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "public, no-cache")
	w.Header().Set("Content-Length", strconv.FormatInt(stat.Size(), 10))
	http.ServeContent(staticWriter{w}, r, name, stat.ModTime(), f)
}

func acceptsGzip(header string) bool {
	for _, entry := range strings.Split(header, ",") {
		name, param, found := strings.Cut(strings.TrimSpace(entry), ";")
		if !strings.EqualFold(strings.TrimSpace(name), "gzip") {
			continue
		}
		if !found {
			return true
		}
		key, value, _ := strings.Cut(strings.TrimSpace(param), "=")
		q, err := strconv.ParseFloat(value, 64)
		return strings.EqualFold(key, "q") && err == nil && q > 0 && q <= 1
	}
	return false
}
