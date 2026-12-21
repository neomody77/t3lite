package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSecretStorePermissionsAndPersistence(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	store, err := openSecretStore(dir)
	if err != nil {
		t.Fatalf("openSecretStore: %v", err)
	}
	if _, ok := store.Get("missing"); ok {
		t.Fatal("expected missing key to return false")
	}
	if err := store.Set("k1", "v1"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	info, err := os.Stat(filepath.Join(dir, "tailcat-store.json"))
	if err != nil {
		t.Fatalf("Stat store: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("expected 0600 permissions, got %o", perm)
	}
	dirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("Stat dir: %v", err)
	}
	if perm := dirInfo.Mode().Perm(); perm != 0o700 {
		t.Fatalf("expected 0700 dir permissions, got %o", perm)
	}

	reloaded, err := openSecretStore(dir)
	if err != nil {
		t.Fatalf("reload openSecretStore: %v", err)
	}
	got, ok := reloaded.Get("k1")
	if !ok || got != "v1" {
		t.Fatalf("expected v1, got %q (ok=%v)", got, ok)
	}
	if err := reloaded.Delete("k1"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, ok := reloaded.Get("k1"); ok {
		t.Fatal("expected k1 deleted")
	}
}

func TestStaticHandler(t *testing.T) {
	dir := t.TempDir()
	assetsDir := filepath.Join(dir, "assets")
	if err := os.MkdirAll(assetsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<!doctype html><html>ok</html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(assetsDir, "app.js"), []byte("console.log(1);"), 0o644); err != nil {
		t.Fatal(err)
	}
	handler, err := makeStaticHandler(dir)
	if err != nil {
		t.Fatalf("makeStaticHandler: %v", err)
	}

	check := func(target string, wantCode int, wantCache, wantBody string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, target, nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != wantCode {
			t.Fatalf("%s: got status %d want %d", target, rec.Code, wantCode)
		}
		if wantCache != "" && rec.Header().Get("Cache-Control") != wantCache {
			t.Fatalf("%s: got Cache-Control %q want %q", target, rec.Header().Get("Cache-Control"), wantCache)
		}
		if wantBody != "" && !strings.Contains(rec.Body.String(), wantBody) {
			t.Fatalf("%s: body %q missing %q", target, rec.Body.String(), wantBody)
		}
	}

	check("/", 200, "no-store", "ok")
	check("/assets/app.js", 200, "public, max-age=31536000, immutable", "console.log")
	check("/settings/connections", 200, "no-store", "ok")
	check("/assets/missing.js", 404, "", "")
	check("/../secret.txt", 404, "", "")
	check("/assets/../../etc/passwd", 404, "", "")
}

func TestRPCDispatch(t *testing.T) {
	store, err := openSecretStore(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	rpc := newRPCServer(store, &out)

	if _, err := rpc.dispatch("secrets.set", json.RawMessage(`{"key":"a","value":"b"}`)); err != nil {
		t.Fatalf("secrets.set: %v", err)
	}
	got, err := rpc.dispatch("secrets.get", json.RawMessage(`{"key":"a"}`))
	if err != nil || got != "b" {
		t.Fatalf("secrets.get: got=%v err=%v", got, err)
	}
	if _, err := rpc.dispatch("secrets.delete", json.RawMessage(`{"key":"a"}`)); err != nil {
		t.Fatalf("secrets.delete: %v", err)
	}
	got, err = rpc.dispatch("secrets.get", json.RawMessage(`{"key":"a"}`))
	if err != nil || got != nil {
		t.Fatalf("secrets.get after delete: got=%v err=%v", got, err)
	}

	id, err := rpc.dispatch("tailcat.createIdentity", nil)
	if err != nil {
		t.Fatalf("tailcat.createIdentity: %v", err)
	}
	idStr, ok := id.(string)
	if !ok || !strings.HasPrefix(idStr, "privkey:") {
		t.Fatalf("unexpected identity format")
	}

	open, err := rpc.dispatch("tailcat.isHandleOpen", json.RawMessage(`{"handle":"0123456789abcdef0123456789abcdef"}`))
	if err != nil || open != false {
		t.Fatalf("expected closed handle, got=%v err=%v", open, err)
	}

	if _, err := rpc.dispatch("no.such.method", nil); err == nil {
		t.Fatal("expected error for unknown method")
	}
}
