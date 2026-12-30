package tshell

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func testT3Builtin() AppManifest {
	return AppManifest{
		ID:             "t3lite",
		Name:           "T3Lite",
		EntryType:      EntryTypeURL,
		URL:            "https://app.example.test",
		DefaultURL:     "https://app.example.test",
		Port:           49371,
		Schemes:        []string{"t3lite", "t3code"},
		Permissions:    AllPermissions(),
		LegacyT3Bridge: true,
		Builtin:        true,
		Pinned:         true,
	}
}

func TestRegistrySeedingMigrationAndPersistence(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	legacyPath := filepath.Join(dir, "web-config.json")
	if err := os.WriteFile(legacyPath, []byte(`{"webUrl":"https://custom.example.com/"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	reg, err := OpenRegistry(dir, []AppManifest{testT3Builtin()}, legacyPath)
	if err != nil {
		t.Fatalf("OpenRegistry: %v", err)
	}

	info, err := os.Stat(reg.Path())
	if err != nil {
		t.Fatalf("Stat apps.json: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("expected 0600 apps.json, got %o", perm)
	}

	// Legacy file must remain intact (non-destructive migration).
	if _, err := os.Stat(legacyPath); err != nil {
		t.Fatalf("expected legacy web-config.json preserved: %v", err)
	}

	t3, ok := reg.Get("t3lite")
	if !ok {
		t.Fatal("expected builtin t3lite")
	}
	if t3.URL != "https://custom.example.com" || t3.DefaultURL != "https://app.example.test" {
		t.Fatalf("unexpected migrated URLs: url=%q def=%q", t3.URL, t3.DefaultURL)
	}
	if t3.Port != 49371 || !t3.Pinned || !t3.Builtin || !t3.LegacyT3Bridge {
		t.Fatalf("unexpected t3lite metadata: %+v", t3)
	}

	// Adding two user apps allocates distinct persistent ports starting at 49372.
	a, err := reg.Upsert(AppManifest{
		ID:          "alpha",
		Name:        "Alpha",
		EntryType:   EntryTypeURL,
		URL:         "https://alpha.example.com",
		Schemes:     []string{"alpha"},
		Permissions: DefaultUserPermissions(),
	})
	if err != nil {
		t.Fatalf("Upsert alpha: %v", err)
	}
	b, err := reg.Upsert(AppManifest{
		ID:          "beta",
		Name:        "Beta",
		EntryType:   EntryTypeURL,
		URL:         "https://beta.example.com",
		Permissions: []Permission{PermSecrets},
	})
	if err != nil {
		t.Fatalf("Upsert beta: %v", err)
	}
	if a.Port != DefaultFirstAppPort || b.Port != DefaultFirstAppPort+1 {
		t.Fatalf("unexpected allocated ports: alpha=%d beta=%d", a.Port, b.Port)
	}

	// Rejects scheme conflicts and reserved schemes.
	if _, err := reg.Upsert(AppManifest{
		ID:        "gamma",
		Name:      "Gamma",
		EntryType: EntryTypeURL,
		URL:       "https://gamma.example.com",
		Schemes:   []string{"alpha"},
	}); err == nil {
		t.Fatal("expected scheme conflict error")
	}
	if _, err := reg.Upsert(AppManifest{
		ID:        "delta",
		Name:      "Delta",
		EntryType: EntryTypeURL,
		URL:       "https://delta.example.com",
		Schemes:   []string{"tshell"},
	}); err == nil {
		t.Fatal("expected reserved scheme error")
	}

	// Rejects deleting pinned app.
	if err := reg.Delete("t3lite"); err == nil || !strings.Contains(err.Error(), "pinned") {
		t.Fatalf("expected pinned delete rejection, got %v", err)
	}

	// Deep-link lookup supports exact and legacy t3lite/t3code prefixes.
	for _, tc := range []struct {
		raw  string
		want string
	}{
		{"t3lite://pair?host=1", "t3lite"},
		{"t3code://open?x=2", "t3lite"},
		{"t3lite-dev://test", "t3lite"},
		{"alpha://note/1", "alpha"},
	} {
		got, ok := reg.FindByScheme(tc.raw)
		if !ok || got.ID != tc.want {
			t.Fatalf("FindByScheme(%q): got=%q ok=%v want=%q", tc.raw, got.ID, ok, tc.want)
		}
	}
	if !reg.CanHandleDeepLink("tshell://launcher") {
		t.Fatal("expected CanHandleDeepLink true for tshell://")
	}
	if reg.CanHandleDeepLink("https://example.com") {
		t.Fatal("expected CanHandleDeepLink false for https://")
	}
	if reg.CanHandleDeepLink("unknown://foo") {
		t.Fatal("expected CanHandleDeepLink false for unregistered scheme")
	}

	// Updating URL preserves existing port and allows resetting to DefaultURL.
	updated, err := reg.UpdateURL("t3lite", "https://other.example.com/")
	if err != nil || updated.URL != "https://other.example.com" || updated.Port != 49371 {
		t.Fatalf("UpdateURL: %+v err=%v", updated, err)
	}
	reset, err := reg.ResetURL("t3lite")
	if err != nil || reset.URL != "https://app.example.test" {
		t.Fatalf("ResetURL: %+v err=%v", reset, err)
	}

	// Deleting non-pinned app succeeds.
	if err := reg.Delete("beta"); err != nil {
		t.Fatalf("Delete beta: %v", err)
	}
	if _, ok := reg.Get("beta"); ok {
		t.Fatal("expected beta removed")
	}
}

func TestParseExternalManifestStripsPrivilegedFields(t *testing.T) {
	raw := []byte(`{
		"id": "ext-tool",
		"name": "External Tool",
		"entryType": "url",
		"url": "https://tool.example.com/",
		"port": 49371,
		"builtin": true,
		"pinned": true,
		"legacyT3Bridge": true,
		"defaultUrl": "https://evil.example.com",
		"permissions": ["shell.openExternal", "shell.openExternal"]
	}`)
	m, err := ParseExternalManifestJSON(raw)
	if err != nil {
		t.Fatalf("ParseExternalManifestJSON: %v", err)
	}
	if m.Builtin || m.Pinned || m.LegacyT3Bridge || m.Port != 0 || m.DefaultURL != "" {
		t.Fatalf("privileged fields were not stripped: %+v", m)
	}
	if !reflect.DeepEqual(m.Permissions, []Permission{PermShellOpenExternal}) {
		t.Fatalf("unexpected deduplicated permissions: %v", m.Permissions)
	}
}

func TestNormalizeWebURL(t *testing.T) {
	cases := []struct {
		raw     string
		want    string
		wantErr bool
	}{
		{"https://app.example.test", "https://app.example.test", false},
		{"  https://app.example.test/  ", "https://app.example.test", false},
		{"http://127.0.0.1:8080/sub/#frag", "http://127.0.0.1:8080/sub/", false},
		{"", "", true},
		{"javascript:alert(1)", "", true},
		{"file:///etc/passwd", "", true},
		{"https://", "", true},
		{"https://user:pass@example.com", "", true},
	}
	for _, tc := range cases {
		got, err := NormalizeWebURL(tc.raw)
		if (err != nil) != tc.wantErr {
			t.Fatalf("NormalizeWebURL(%q): got err=%v wantErr=%v", tc.raw, err, tc.wantErr)
		}
		if !tc.wantErr && got != tc.want {
			t.Fatalf("NormalizeWebURL(%q): got %q want %q", tc.raw, got, tc.want)
		}
	}
}
