package main

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func writeBundleFiles(t *testing.T, dir string, files map[string]string) *webDirInventory {
	t.Helper()
	for rel, body := range files {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	inv, err := computeWebDirInventory(dir)
	if err != nil {
		t.Fatalf("computeWebDirInventory: %v", err)
	}
	return inv
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func TestValidateUpdateURL(t *testing.T) {
	if _, err := validateUpdateURL("https://updates.example.test/updates/macos/manifest.json", false); err != nil {
		t.Fatalf("expected valid https URL, got %v", err)
	}
	if _, err := validateUpdateURL("http://127.0.0.1:12345/updates/macos/manifest.json", true); err != nil {
		t.Fatalf("expected loopback http allowed, got %v", err)
	}
	if _, err := validateUpdateURL("http://127.0.0.1:12345/updates/macos/manifest.json", false); err == nil {
		t.Fatal("expected loopback http rejected without flag")
	}
	for _, bad := range []string{
		"",
		"http://updates.example.test/updates/macos/manifest.json",
		"https://user:pass@updates.example.test/updates/macos/manifest.json",
		"https://updates.example.test/updates/macos/manifest.json?x=1",
		"https://updates.example.test/updates/macos/manifest.json#frag",
		"https://t3.codes/updates/macos/manifest.json",
		"https://u.expo.dev/updates/macos/manifest.json",
		"ftp://updates.example.test/updates/macos/manifest.json",
	} {
		if _, err := validateUpdateURL(bad, true); err == nil {
			t.Fatalf("expected %q to fail validation", bad)
		}
	}
}

func TestComputeWebDirInventoryExclusions(t *testing.T) {
	dir := t.TempDir()
	inv := writeBundleFiles(t, dir, map[string]string{
		"index.html":                   "<!doctype html>v1",
		"assets/app.js":                "console.log(1);",
		"assets/app.js.map":            "map",
		"assets/tailcat-wasm.wasm":     "wasm",
		"rtc/tailcat.wasm":             "rtc",
		".vite/manifest.json":          "{}",
		".well-known/assetlinks.json":  "[]",
		".DS_Store":                    "ds",
		"private.key":                  "secret",
		"cert.pem":                     "cert",
	})
	if len(inv.Files) != 2 {
		t.Fatalf("expected 2 included files, got %d: %+v", len(inv.Files), inv.Files)
	}
	if inv.Files[0].Path != "assets/app.js" || inv.Files[1].Path != "index.html" {
		t.Fatalf("unexpected file list: %+v", inv.Files)
	}
	wantHash := sha256Hex(
		"assets/app.js\x00" + sha256Hex("console.log(1);") + "\x0015\n" +
			"index.html\x00" + sha256Hex("<!doctype html>v1") + "\x0017\n",
	)
	if inv.BundleHash != wantHash {
		t.Fatalf("bundleHash mismatch: got %s want %s", inv.BundleHash, wantHash)
	}
}

func TestOTAFullLifecycle(t *testing.T) {
	root := t.TempDir()
	bundledDir := filepath.Join(root, "bundled", "web")
	dataDir := filepath.Join(root, "data")

	v1Files := map[string]string{
		"index.html":        "<!doctype html><html>v1</html>",
		"assets/shared.js":  "export const shared = 'same';",
		"assets/v1-only.js": "export const v = 1;",
	}
	v1Inv := writeBundleFiles(t, bundledDir, v1Files)

	v2Files := map[string]string{
		"index.html":        "<!doctype html><html>v2-updated</html>",
		"assets/shared.js":  "export const shared = 'same';",
		"assets/v1-only.js": "export const v = 1;",
		"assets/v2-new.js":  "export const v = 2;",
	}
	v2Dir := filepath.Join(root, "v2")
	v2Inv := writeBundleFiles(t, v2Dir, v2Files)

	// Write web-meta.json alongside bundled web dir so startup uses cached metadata.
	metaBytes, err := json.Marshal(otaWebMeta{
		SchemaVersion: otaSchemaVersion,
		BundleHash:    v1Inv.BundleHash,
		IndexSHA256:   v1Inv.IndexSHA256,
		Version:       "0.1.0",
		Commit:        "1111111",
		BuiltAt:       "2026-12-22T10:00:00.000Z",
		BridgeVersion: nativeBridgeVersion,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(bundledDir), "web-meta.json"), metaBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	var srvMu sync.Mutex
	statusCode := http.StatusNoContent
	var manifest otaManifest
	assetBytes := map[string]string{}
	fetchedAssets := map[string]int{}
	gzipAssets := false

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		srvMu.Lock()
		defer srvMu.Unlock()
		if r.URL.Path == "/updates/macos/manifest.json" {
			if statusCode == http.StatusNoContent {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(manifest)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/updates/assets/") {
			hash := strings.TrimPrefix(r.URL.Path, "/updates/assets/")
			fetchedAssets[hash]++
			body, ok := assetBytes[hash]
			if !ok {
				http.NotFound(w, r)
				return
			}
			if gzipAssets && strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
				w.Header().Set("Content-Encoding", "gzip")
				gz := gzip.NewWriter(w)
				_, _ = gz.Write([]byte(body))
				_ = gz.Close()
				return
			}
			_, _ = w.Write([]byte(body))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	updateURL := srv.URL + "/updates/macos/manifest.json"
	assetBase := srv.URL + "/updates/assets"

	mgr, handler, err := newOTAManager(otaConfig{
		bundledWebDir:  bundledDir,
		dataDir:        dataDir,
		updateURL:      updateURL,
		allowLocalHTTP: true,
	})
	if err != nil {
		t.Fatalf("newOTAManager: %v", err)
	}

	readIndex := func(h http.Handler) string {
		t.Helper()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		if rec.Code != 200 {
			t.Fatalf("GET /: status %d", rec.Code)
		}
		return rec.Body.String()
	}

	if got := mgr.GetState(); !got.Enabled || got.Current == nil || got.Current.Source != "bundled" {
		t.Fatalf("unexpected initial state: %+v", got)
	}
	if body := readIndex(handler); !strings.Contains(body, "v1") {
		t.Fatalf("expected v1 bundled index, got %q", body)
	}

	// 1. 204 returns up-to-date.
	snap, err := mgr.Check(context.Background(), false, false)
	if err != nil || snap.Status != "up-to-date" {
		t.Fatalf("expected up-to-date on 204, got status=%s err=%v", snap.Status, err)
	}

	// 2. Same bundleHash returns up-to-date.
	srvMu.Lock()
	statusCode = http.StatusOK
	manifest = otaManifest{
		SchemaVersion:    otaSchemaVersion,
		ID:               "id-v1",
		BundleHash:       v1Inv.BundleHash,
		IndexSHA256:      v1Inv.IndexSHA256,
		Version:          "0.1.0",
		CreatedAt:        "2026-12-22T11:00:00.000Z",
		MinBridgeVersion: nativeBridgeVersion,
		AssetBaseURL:     assetBase,
		TotalBytes:       v1Inv.TotalBytes,
		Files:            v1Inv.Files,
	}
	srvMu.Unlock()
	snap, err = mgr.Check(context.Background(), false, false)
	if err != nil || snap.Status != "up-to-date" {
		t.Fatalf("expected up-to-date for same hash, got status=%s err=%v", snap.Status, err)
	}

	// 3. Older createdAt than bundled builtAt returns up-to-date (no downgrade).
	srvMu.Lock()
	manifest = otaManifest{
		SchemaVersion:    otaSchemaVersion,
		ID:               "id-old",
		BundleHash:       v2Inv.BundleHash,
		IndexSHA256:      v2Inv.IndexSHA256,
		Version:          "0.0.9",
		CreatedAt:        "2026-12-22T09:00:00.000Z",
		MinBridgeVersion: nativeBridgeVersion,
		AssetBaseURL:     assetBase,
		TotalBytes:       v2Inv.TotalBytes,
		Files:            v2Inv.Files,
	}
	srvMu.Unlock()
	snap, err = mgr.Check(context.Background(), false, false)
	if err != nil || snap.Status != "up-to-date" {
		t.Fatalf("expected up-to-date for older createdAt, got status=%s err=%v", snap.Status, err)
	}

	// 4. Higher minBridgeVersion returns incompatible and does not fetch assets.
	srvMu.Lock()
	manifest.ID = "id-future"
	manifest.CreatedAt = "2026-12-22T12:00:00.000Z"
	manifest.MinBridgeVersion = nativeBridgeVersion + 1
	srvMu.Unlock()
	snap, err = mgr.Check(context.Background(), true, false)
	if err != nil || snap.Status != "incompatible" {
		t.Fatalf("expected incompatible, got status=%s err=%v", snap.Status, err)
	}
	if len(fetchedAssets) != 0 {
		t.Fatalf("incompatible update must not fetch assets: %v", fetchedAssets)
	}

	// 5. Differential download with gzip: only changed/new files are fetched.
	srvMu.Lock()
	for _, body := range v2Files {
		assetBytes[sha256Hex(body)] = body
	}
	gzipAssets = true
	manifest = otaManifest{
		SchemaVersion:    otaSchemaVersion,
		ID:               "id-v2",
		BundleHash:       v2Inv.BundleHash,
		IndexSHA256:      v2Inv.IndexSHA256,
		Version:          "0.2.0",
		Commit:           "2222222",
		CreatedAt:        "2026-12-22T12:00:00.000Z",
		MinBridgeVersion: nativeBridgeVersion,
		AssetBaseURL:     assetBase,
		TotalBytes:       v2Inv.TotalBytes,
		Files:            v2Inv.Files,
	}
	srvMu.Unlock()

	var states []otaStateSnapshot
	var statesMu sync.Mutex
	mgr.setOnState(func(s otaStateSnapshot) {
		statesMu.Lock()
		states = append(states, s)
		statesMu.Unlock()
	})
	snap, err = mgr.Check(context.Background(), true, false)
	if err != nil || snap.Status != "ready" {
		t.Fatalf("expected ready after download, got status=%s err=%v", snap.Status, err)
	}
	srvMu.Lock()
	if fetchedAssets[sha256Hex(v2Files["assets/shared.js"])] != 0 || fetchedAssets[sha256Hex(v2Files["assets/v1-only.js"])] != 0 {
		t.Fatalf("unchanged assets should have been reused locally, fetched=%v", fetchedAssets)
	}
	if fetchedAssets[sha256Hex(v2Files["index.html"])] != 1 || fetchedAssets[sha256Hex(v2Files["assets/v2-new.js"])] != 1 {
		t.Fatalf("expected only changed/new assets fetched once, fetched=%v", fetchedAssets)
	}
	srvMu.Unlock()

	// Verify progress recorded reused files.
	foundReused := false
	statesMu.Lock()
	for _, s := range states {
		if s.Progress != nil && s.Progress.ReusedFiles == 2 {
			foundReused = true
			break
		}
	}
	statesMu.Unlock()
	if !foundReused {
		t.Fatalf("expected progress snapshot with ReusedFiles=2, got %+v", states)
	}

	// 6. Apply hot-swaps served index and invokes onBeforeSwap.
	swapped := false
	snap, err = mgr.Apply(func() { swapped = true })
	if err != nil || !swapped || snap.Current == nil || snap.Current.Source != "ota" || snap.Current.BundleHash != v2Inv.BundleHash {
		t.Fatalf("apply failed: swapped=%v snap=%+v err=%v", swapped, snap, err)
	}
	if body := readIndex(handler); !strings.Contains(body, "v2-updated") {
		t.Fatalf("expected v2-updated after apply, got %q", body)
	}

	// 7. Restart with same bundled dir serves active OTA.
	mgr2, handler2, err := newOTAManager(otaConfig{
		bundledWebDir:  bundledDir,
		dataDir:        dataDir,
		updateURL:      updateURL,
		allowLocalHTTP: true,
	})
	if err != nil {
		t.Fatalf("restart newOTAManager: %v", err)
	}
	if got := mgr2.GetState(); got.Current == nil || got.Current.Source != "ota" || got.Current.BundleHash != v2Inv.BundleHash {
		t.Fatalf("expected active OTA after restart, got %+v", got)
	}
	if body := readIndex(handler2); !strings.Contains(body, "v2-updated") {
		t.Fatalf("expected v2-updated on restart, got %q", body)
	}

	// 8. Reinstall with pending-only state promotes pending -> active on cold start.
	v3Files := map[string]string{
		"index.html":       "<!doctype html><html>v3-cold</html>",
		"assets/shared.js": "export const shared = 'same';",
	}
	v3Dir := filepath.Join(root, "v3")
	v3Inv := writeBundleFiles(t, v3Dir, v3Files)
	srvMu.Lock()
	for _, body := range v3Files {
		assetBytes[sha256Hex(body)] = body
	}
	manifest = otaManifest{
		SchemaVersion:    otaSchemaVersion,
		ID:               "id-v3",
		BundleHash:       v3Inv.BundleHash,
		IndexSHA256:      v3Inv.IndexSHA256,
		Version:          "0.3.0",
		CreatedAt:        "2026-12-22T13:00:00.000Z",
		MinBridgeVersion: nativeBridgeVersion,
		AssetBaseURL:     assetBase,
		TotalBytes:       v3Inv.TotalBytes,
		Files:            v3Inv.Files,
	}
	srvMu.Unlock()
	if snap, err = mgr2.Check(context.Background(), true, false); err != nil || snap.Status != "ready" {
		t.Fatalf("expected v3 ready, got %s err=%v", snap.Status, err)
	}
	mgr3, handler3, err := newOTAManager(otaConfig{
		bundledWebDir:  bundledDir,
		dataDir:        dataDir,
		updateURL:      updateURL,
		allowLocalHTTP: true,
	})
	if err != nil {
		t.Fatalf("cold-start promotion manager: %v", err)
	}
	if got := mgr3.GetState(); got.Current == nil || got.Current.BundleHash != v3Inv.BundleHash || got.Pending != nil {
		t.Fatalf("expected pending promoted to active on cold start, got %+v", got)
	}
	if body := readIndex(handler3); !strings.Contains(body, "v3-cold") {
		t.Fatalf("expected v3-cold index, got %q", body)
	}

	// 9. Corrupt asset hash fails cleanly without modifying active OTA or leaving staging debris.
	v4Files := map[string]string{"index.html": "<!doctype html><html>v4-bad</html>"}
	v4Dir := filepath.Join(root, "v4")
	v4Inv := writeBundleFiles(t, v4Dir, v4Files)
	srvMu.Lock()
	assetBytes[sha256Hex(v4Files["index.html"])] = "CORRUPT-BYTES"
	manifest = otaManifest{
		SchemaVersion:    otaSchemaVersion,
		ID:               "id-v4",
		BundleHash:       v4Inv.BundleHash,
		IndexSHA256:      v4Inv.IndexSHA256,
		Version:          "0.4.0",
		CreatedAt:        "2026-12-22T14:00:00.000Z",
		MinBridgeVersion: nativeBridgeVersion,
		AssetBaseURL:     assetBase,
		TotalBytes:       v4Inv.TotalBytes,
		Files:            v4Inv.Files,
	}
	srvMu.Unlock()
	if snap, err = mgr3.Check(context.Background(), true, false); err == nil || snap.Status != "error" {
		t.Fatalf("expected error on corrupt asset, got status=%s err=%v", snap.Status, err)
	}
	if body := readIndex(handler3); !strings.Contains(body, "v3-cold") {
		t.Fatalf("corrupt download must not alter active handler, got %q", body)
	}
	if entries, _ := os.ReadDir(filepath.Join(dataDir, "web-ota", "staging")); len(entries) != 0 {
		t.Fatalf("expected staging cleaned up, found %v", entries)
	}

	// 10. Cross-origin assetBaseUrl fails validation.
	srvMu.Lock()
	manifest.ID = "id-cross-origin"
	manifest.AssetBaseURL = "https://other.example.test/updates/assets"
	srvMu.Unlock()
	if snap, err = mgr3.Check(context.Background(), true, false); err == nil || snap.Status != "error" {
		t.Fatalf("expected cross-origin manifest rejection, got status=%s err=%v", snap.Status, err)
	}

	// 11. ResetToBundled reverts cleanly and removes releases.
	resetSwapped := false
	snap, err = mgr3.ResetToBundled(func() { resetSwapped = true })
	if err != nil || !resetSwapped || snap.Current == nil || snap.Current.Source != "bundled" {
		t.Fatalf("reset failed: swapped=%v snap=%+v err=%v", resetSwapped, snap, err)
	}
	if body := readIndex(handler3); !strings.Contains(body, "v1") {
		t.Fatalf("expected bundled v1 after reset, got %q", body)
	}
	if entries, _ := os.ReadDir(filepath.Join(dataDir, "web-ota", "releases")); len(entries) != 0 {
		t.Fatalf("expected releases pruned on reset, found %v", entries)
	}

	// 12. Reinstalling a newer bundled .app supersedes any stale OTA.
	srvMu.Lock()
	assetBytes[sha256Hex(v2Files["index.html"])] = v2Files["index.html"]
	assetBytes[sha256Hex(v2Files["assets/v2-new.js"])] = v2Files["assets/v2-new.js"]
	manifest = otaManifest{
		SchemaVersion:    otaSchemaVersion,
		ID:               "id-v2-again",
		BundleHash:       v2Inv.BundleHash,
		IndexSHA256:      v2Inv.IndexSHA256,
		Version:          "0.2.0",
		CreatedAt:        "2026-12-22T12:00:00.000Z",
		MinBridgeVersion: nativeBridgeVersion,
		AssetBaseURL:     assetBase,
		TotalBytes:       v2Inv.TotalBytes,
		Files:            v2Inv.Files,
	}
	srvMu.Unlock()
	if _, err := mgr3.Check(context.Background(), true, false); err != nil {
		t.Fatalf("stage v2 again: %v", err)
	}
	if _, err := mgr3.Apply(nil); err != nil {
		t.Fatalf("apply v2 again: %v", err)
	}

	newBundledDir := filepath.Join(root, "new-bundled", "web")
	writeBundleFiles(t, newBundledDir, map[string]string{
		"index.html": "<!doctype html><html>app-reinstalled-v9</html>",
	})
	mgr4, handler4, err := newOTAManager(otaConfig{
		bundledWebDir:  newBundledDir,
		dataDir:        dataDir,
		updateURL:      updateURL,
		allowLocalHTTP: true,
	})
	if err != nil {
		t.Fatalf("newOTAManager after reinstall: %v", err)
	}
	if got := mgr4.GetState(); got.Current == nil || got.Current.Source != "bundled" {
		t.Fatalf("expected reinstalled app to supersede stale OTA, got %+v", got)
	}
	if body := readIndex(handler4); !strings.Contains(body, "app-reinstalled-v9") {
		t.Fatalf("expected reinstalled bundled index, got %q", body)
	}
}
