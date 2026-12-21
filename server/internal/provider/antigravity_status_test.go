package provider

import (
	"os"
	"testing"
)

func TestAntigravityStatusWithoutTokenFile(t *testing.T) {
	m, req, capture := acpFixture(t, "keyring-only")
	id := req.ProviderInstanceID
	obj(req.Instance["config"])["authMethod"] = "oauth-personal"
	instances := map[string]any{id: req.Instance}
	env := req.Instance["environment"].([]any)
	req.Instance["environment"] = append(env, map[string]any{"name": "GEMINI_API_KEY", "value": "unrelated"})
	check := func(manager *Manager, active bool, want string) {
		t.Helper()
		var rows []map[string]any
		var err error
		if active {
			rows, err = manager.RefreshProviders(t.Context(), instances, map[string]any{"instanceId": id, "refreshModels": true})
		} else {
			rows, err = manager.Snapshot(t.Context(), instances)
		}
		if err != nil || len(rows) != 1 || obj(rows[0]["auth"])["status"] != want {
			t.Fatalf("wanted %s; got %v (%v)", want, rows[0]["auth"], err)
		}
	}
	check(m, false, "unknown")
	check(m, true, "authenticated")
	restarted, err := New(Config{BaseDir: m.config.BaseDir})
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	check(restarted, false, "authenticated")
	cfg, err := m.resolve(id, req.Instance)
	if err != nil {
		t.Fatal(err)
	}
	profile := antigravityProfileDir(m.config.BaseDir, id, cfg.home)
	if antigravityHasStoredToken(profile) || antigravityLastStatus(profile, "different", cfg) != "unknown" {
		t.Fatal("unexpected token or cross-instance evidence")
	}
	obj(env[0])["value"] = "status-transient"
	check(restarted, true, "authenticated")
	obj(env[0])["value"] = "login-required"
	check(restarted, true, "unauthenticated")
	check(m, false, "unauthenticated")
	if err := removeAntigravityAuth(m.config.BaseDir, id, cfg); err != nil {
		t.Fatal(err)
	}
	check(m, false, "unknown")
	calls := 0
	for _, frame := range readCapture(t, capture) {
		switch str(frame["method"]) {
		case "session/new":
			calls++
		case "", "initialize", "session/cancel":
		default:
			t.Fatalf("unexpected active operation: %v", frame["method"])
		}
	}
	if calls != 3 {
		t.Fatalf("passive reads launched a session or active probe missing: %d", calls)
	}
}

func TestAntigravityCLITokenAndMethodIsolation(t *testing.T) {
	base := t.TempDir()
	id := "google"
	profile := antigravityProfileDir(base, id, "")
	if err := ensureAntigravityProfile(profile); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(antigravityCLITokenPath(profile), []byte("opaque"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := instanceConfig{raw: map[string]any{"authMethod": "oauth-personal"}}
	if antigravityPassiveAuth(base, id, cfg)["status"] != "authenticated" {
		t.Fatal("missing modern local login")
	}
	cfg.raw["authMethod"] = "gemini-api-key"
	if antigravityPassiveAuth(base, id, cfg)["status"] != "unauthenticated" {
		t.Fatal("OAuth file authenticated missing API key")
	}
	if err := removeAntigravityAuth(base, id, cfg); err != nil || antigravityHasStoredToken(profile) {
		t.Fatal("modern file left after logout")
	}
}
