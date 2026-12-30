package tshell

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func waitForCondition(t *testing.T, timeout time.Duration, fn func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for: %s", msg)
}

func TestPersistentCachePersistenceEvictionAndCleanup(t *testing.T) {
	dir := t.TempDir()

	// Seed orphan/corrupt files that must be pruned on init.
	if err := os.WriteFile(filepath.Join(dir, ".tmp-stale"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "orphan.body"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "corrupt.meta.json"), []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Disk holds 12 bytes max; RAM holds 6 bytes max.
	c1 := newPersistentCache(dir, 6, 12, 10)
	c1.put(cachedAsset{key: "k1", contentType: "text/plain", body: []byte("12345"), updatedAt: 1})
	time.Sleep(2 * time.Millisecond)
	c1.put(cachedAsset{key: "k2", contentType: "text/plain", body: []byte("abcde"), updatedAt: 2})
	if _, err := os.Stat(filepath.Join(dir, ".tmp-stale")); !os.IsNotExist(err) {
		t.Fatal("expected orphan temp file removed")
	}
	if _, err := os.Stat(filepath.Join(dir, "orphan.body")); !os.IsNotExist(err) {
		t.Fatal("expected orphan body removed")
	}
	if _, err := os.Stat(filepath.Join(dir, "corrupt.meta.json")); !os.IsNotExist(err) {
		t.Fatal("expected corrupt meta removed")
	}

	// Reload from disk in a fresh cache instance.
	c2 := newPersistentCache(dir, 6, 12, 10)
	got1, ok := c2.get("k1")
	if !ok || string(got1.body) != "12345" {
		t.Fatalf("expected k1 persisted on disk, got ok=%v body=%q", ok, string(got1.body))
	}
	got2, ok := c2.get("k2")
	if !ok || string(got2.body) != "abcde" {
		t.Fatalf("expected k2 persisted on disk, got ok=%v body=%q", ok, string(got2.body))
	}

	// Touch k1 so k2 is older, then insert k3 (5 bytes) -> total 15 > 12, evicts k2.
	_, _ = c2.get("k1")
	time.Sleep(2 * time.Millisecond)
	c2.put(cachedAsset{key: "k3", contentType: "text/plain", body: []byte("vwxyz"), updatedAt: 3})
	if _, ok := c2.get("k2"); ok {
		t.Fatal("expected oldest entry k2 evicted from disk and RAM")
	}
	if got, ok := c2.get("k1"); !ok || string(got.body) != "12345" {
		t.Fatalf("expected k1 kept, got ok=%v", ok)
	}
	if got, ok := c2.get("k3"); !ok || string(got.body) != "vwxyz" {
		t.Fatalf("expected k3 kept, got ok=%v", ok)
	}

	c2.clear()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected empty cache dir after clear, found %d files", len(entries))
	}
}

func TestProxyDiskPersistenceRevalidationAndSWR(t *testing.T) {
	cacheDir := t.TempDir()
	var htmlHits atomic.Int32
	var wasmHits atomic.Int32
	var assetHits atomic.Int32
	var htmlVersion atomic.Int32
	var wasmVersion atomic.Int32
	var sawIfNoneMatch atomic.Value

	htmlVersion.Store(1)
	wasmVersion.Store(1)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			htmlHits.Add(1)
			v := htmlVersion.Load()
			etag := `"html-v1"`
			body := `<!doctype html><html><head><script src="/assets/entry.js"></script></head><body>v1</body></html>`
			if v == 2 {
				etag = `"html-v2"`
				body = `<!doctype html><html><head><script src="/assets/entry.js"></script></head><body>v2</body></html>`
			}
			if r.Header.Get("If-None-Match") == etag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("ETag", etag)
			_, _ = w.Write([]byte(body))
		case "/cookie-page":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Set-Cookie", "sid=secret; Path=/; HttpOnly")
			_, _ = w.Write([]byte("<html>private</html>"))
		case "/rtc/tailcat.wasm":
			wasmHits.Add(1)
			sawIfNoneMatch.Store(r.Header.Get("If-None-Match"))
			v := wasmVersion.Load()
			etag := `"wasm-v1"`
			body := "wasm-binary-v1"
			if v == 2 {
				etag = `"wasm-v2"`
				body = "wasm-binary-v2"
			}
			if r.Header.Get("If-None-Match") == etag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("Content-Type", "application/wasm")
			w.Header().Set("ETag", etag)
			_, _ = w.Write([]byte(body))
		case "/assets/entry.js":
			assetHits.Add(1)
			w.Header().Set("Content-Type", "application/javascript")
			_, _ = w.Write([]byte("console.log('entry');"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	p1 := startTestAppProxy(t, AppProxyOptions{
		AppID:      "cache-app",
		AppName:    "Cache App",
		EntryType:  EntryTypeURL,
		InitialURL: upstream.URL,
		CacheDir:   cacheDir,
	})

	// 1. First HTML fetch populates disk cache AND prewarms /assets/entry.js.
	resp, err := http.Get(p1.Origin() + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.Header.Get("X-TShell-Cache") != "MISS" || !strings.Contains(string(body), "v1") {
		t.Fatalf("expected MISS v1, got header=%q body=%q", resp.Header.Get("X-TShell-Cache"), string(body))
	}
	waitForCondition(t, 2*time.Second, func() bool { return assetHits.Load() == 1 }, "HTML asset prewarm")

	// 2. Fetch /rtc/tailcat.wasm -> cached on disk.
	wasmResp, err := http.Get(p1.Origin() + "/rtc/tailcat.wasm")
	if err != nil {
		t.Fatal(err)
	}
	wasmBody, _ := io.ReadAll(wasmResp.Body)
	wasmResp.Body.Close()
	if string(wasmBody) != "wasm-binary-v1" || wasmHits.Load() != 1 {
		t.Fatalf("unexpected wasm response: %q hits=%d", string(wasmBody), wasmHits.Load())
	}

	// 3. Responses with Set-Cookie are never cached.
	cResp, err := http.Get(p1.Origin() + "/cookie-page")
	if err != nil {
		t.Fatal(err)
	}
	cResp.Body.Close()
	if cResp.Header.Get("X-TShell-Cache") != "" {
		t.Fatalf("expected Set-Cookie response uncached, got %q", cResp.Header.Get("X-TShell-Cache"))
	}

	// 4. Restart proxy against the same CacheDir: immutable /assets/entry.js and / serve from disk immediately!
	p2 := startTestAppProxy(t, AppProxyOptions{
		AppID:      "cache-app",
		AppName:    "Cache App",
		EntryType:  EntryTypeURL,
		InitialURL: upstream.URL,
		CacheDir:   cacheDir,
	})
	assetResp, err := http.Get(p2.Origin() + "/assets/entry.js")
	if err != nil {
		t.Fatal(err)
	}
	assetBody, _ := io.ReadAll(assetResp.Body)
	assetResp.Body.Close()
	if assetResp.Header.Get("X-TShell-Cache") != "HIT" || string(assetBody) != "console.log('entry');" || assetHits.Load() != 1 {
		t.Fatalf("expected disk HIT for prewarmed asset, hdr=%q hits=%d", assetResp.Header.Get("X-TShell-Cache"), assetHits.Load())
	}

	// Force reload (no-cache) bypasses immutable cache too.
	forceReq, _ := http.NewRequest(http.MethodGet, p2.Origin()+"/assets/entry.js", nil)
	forceReq.Header.Set("Cache-Control", "no-cache")
	forceResp, err := http.DefaultClient.Do(forceReq)
	if err != nil {
		t.Fatal(err)
	}
	forceResp.Body.Close()
	if assetHits.Load() != 2 {
		t.Fatalf("expected no-cache to bypass immutable cache, assetHits=%d", assetHits.Load())
	}

	// 5. Make HTML and WASM entries old enough to trigger background SWR revalidation.
	backdate := func(path string, age time.Duration) {
		target := "\x00" + path + "\x00"
		ts := time.Now().Add(-age).UnixMilli()
		p2.cache.mu.Lock()
		for k, el := range p2.cache.memEntries {
			if strings.Contains(k, target) {
				e := el.Value.(cachedAsset)
				e.updatedAt = ts
				el.Value = e
			}
		}
		for k, de := range p2.cache.diskIndex {
			if strings.Contains(k, target) {
				de.meta.UpdatedAt = ts
			}
		}
		p2.cache.mu.Unlock()
	}
	backdate("/", 30*time.Second)
	backdate("/rtc/tailcat.wasm", 60*time.Second)

	// Bump HTML to v2, keep WASM at v1 (304 path).
	htmlVersion.Store(2)
	swrResp, err := http.Get(p2.Origin() + "/")
	if err != nil {
		t.Fatal(err)
	}
	swrBody, _ := io.ReadAll(swrResp.Body)
	swrResp.Body.Close()
	if swrResp.Header.Get("X-TShell-Cache") != "STALE" || !strings.Contains(string(swrBody), "v1") {
		t.Fatalf("expected instant STALE v1, hdr=%q body=%q", swrResp.Header.Get("X-TShell-Cache"), string(swrBody))
	}
	waitForCondition(t, 2*time.Second, func() bool { return htmlHits.Load() >= 2 }, "HTML background revalidation")
	// Next read serves refreshed v2.
	waitForCondition(t, 2*time.Second, func() bool {
		r, err := http.Get(p2.Origin() + "/")
		if err != nil {
			return false
		}
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		return strings.Contains(string(b), "v2")
	}, "HTML cache updated to v2")

	// WASM 304 revalidation keeps cached bytes and refreshes updatedAt.
	wasmStaleResp, err := http.Get(p2.Origin() + "/rtc/tailcat.wasm")
	if err != nil {
		t.Fatal(err)
	}
	wasmStaleBody, _ := io.ReadAll(wasmStaleResp.Body)
	wasmStaleResp.Body.Close()
	if wasmStaleResp.Header.Get("X-TShell-Cache") != "STALE" || string(wasmStaleBody) != "wasm-binary-v1" {
		t.Fatalf("expected STALE wasm v1, hdr=%q body=%q", wasmStaleResp.Header.Get("X-TShell-Cache"), string(wasmStaleBody))
	}
	waitForCondition(t, 2*time.Second, func() bool { return wasmHits.Load() == 2 }, "WASM 304 revalidation")
	if got, _ := sawIfNoneMatch.Load().(string); got != `"wasm-v1"` {
		t.Fatalf("expected If-None-Match \"wasm-v1\", got %q", got)
	}

	// Now bump WASM to v2 and verify Cmd+R (Cache-Control: max-age=0) bypasses immediately.
	wasmVersion.Store(2)
	reloadReq, _ := http.NewRequest(http.MethodGet, p2.Origin()+"/rtc/tailcat.wasm", nil)
	reloadReq.Header.Set("Cache-Control", "max-age=0")
	reloadResp, err := http.DefaultClient.Do(reloadReq)
	if err != nil {
		t.Fatal(err)
	}
	reloadBody, _ := io.ReadAll(reloadResp.Body)
	reloadResp.Body.Close()
	if string(reloadBody) != "wasm-binary-v2" {
		t.Fatalf("expected max-age=0 reload to fetch wasm-binary-v2, got %q", string(reloadBody))
	}

	// While normal reload (max-age=0) still hits immutable /assets/entry.js.
	prevAssetHits := assetHits.Load()
	immReq, _ := http.NewRequest(http.MethodGet, p2.Origin()+"/assets/entry.js", nil)
	immReq.Header.Set("Cache-Control", "max-age=0")
	immResp, err := http.DefaultClient.Do(immReq)
	if err != nil {
		t.Fatal(err)
	}
	immResp.Body.Close()
	if assetHits.Load() != prevAssetHits || immResp.Header.Get("X-TShell-Cache") != "HIT" {
		t.Fatalf("expected max-age=0 to keep immutable HIT, hits=%d->%d hdr=%q", prevAssetHits, assetHits.Load(), immResp.Header.Get("X-TShell-Cache"))
	}
}

func TestProxyPrewarmsGzipHTMLAndPreservesTailcatCacheScope(t *testing.T) {
	cacheDir := t.TempDir()
	var gzAssetHits atomic.Int32

	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	_, _ = gz.Write([]byte(`<!doctype html><html><head><link rel="modulepreload" href="/assets/chunk.js"></head></html>`))
	_ = gz.Close()
	gzHTML := buf.Bytes()

	upstream1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Content-Encoding", "gzip")
			_, _ = w.Write(gzHTML)
		case "/assets/chunk.js":
			gzAssetHits.Add(1)
			w.Header().Set("Content-Type", "application/javascript")
			_, _ = w.Write([]byte("export default 1;"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream1.Close()

	upstream2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer upstream2.Close()

	p := startTestAppProxy(t, AppProxyOptions{
		AppID:      "tc-cache",
		AppName:    "Tailcat Cache",
		EntryType:  EntryTypeTailcat,
		Tailcat:    &TailcatEntry{Address: "tcStableNode", RemotePort: 3773},
		InitialURL: upstream1.URL,
		CacheDir:   cacheDir,
	})

	req, _ := http.NewRequest(http.MethodGet, p.Origin()+"/", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	waitForCondition(t, 2*time.Second, func() bool { return gzAssetHits.Load() == 1 }, "gzip HTML prewarm")

	// Simulate Tailcat reconnect landing on a different ephemeral loopback port.
	if err := p.SetUpstream(upstream2.URL); err != nil {
		t.Fatal(err)
	}
	assetReq, _ := http.NewRequest(http.MethodGet, p.Origin()+"/assets/chunk.js", nil)
	assetReq.Header.Set("Accept-Encoding", "gzip")
	assetResp, err := http.DefaultClient.Do(assetReq)
	if err != nil {
		t.Fatal(err)
	}
	assetBody, _ := io.ReadAll(assetResp.Body)
	assetResp.Body.Close()
	if assetResp.StatusCode != http.StatusOK || assetResp.Header.Get("X-TShell-Cache") != "HIT" || string(assetBody) != "export default 1;" {
		t.Fatalf("expected Tailcat cache preserved across reconnect, status=%d hdr=%q body=%q", assetResp.StatusCode, assetResp.Header.Get("X-TShell-Cache"), string(assetBody))
	}
}
