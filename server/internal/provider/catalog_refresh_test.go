package provider

import (
	"context"
	"os"
	"reflect"
	"testing"
)

func TestAntigravityDoesNotAdvertiseNativeHistory(t *testing.T) {
	m, err := New(Config{BaseDir: t.TempDir(), Control: &ControlConfig{
		NativeProject: func(context.Context, string) (NativeProject, error) { return NativeProject{}, nil },
		ImportNative:  func(context.Context, NativeProject, NativeHistory) (bool, error) { return true, nil },
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	rows, err := m.snapshot(t.Context(), map[string]any{"custom": map[string]any{"driver": "antigravity", "enabled": true}}, snapshotScope{workspaceOnly: true})
	if err != nil || len(rows) != 1 {
		t.Fatalf("snapshot: %d rows, %v", len(rows), err)
	}
	caps := obj(rows[0]["nativeSessions"])
	if caps["canList"] != false || caps["canLoad"] != false || caps["canResume"] != false {
		t.Fatalf("native history capabilities: %v", caps)
	}
}

func TestScopedRefreshAntigravityModels(t *testing.T) {
	m, a, captureA := acpFixture(t, "probe-models")
	_, b, captureB := acpFixture(t, "probe-models")
	instances := map[string]any{"a": a.Instance, "b": b.Instance}
	cache := func(id string) string {
		t.Helper()
		profile := antigravityProfileDir(m.config.BaseDir, id, "")
		if err := ensureAntigravityProfile(profile); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(antigravityTokenPath(profile), []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
		return antigravityModelsCachePath(profile)
	}
	cacheA, cacheB := cache("a"), cache("b")
	refresh := func(p map[string]any) []map[string]any {
		t.Helper()
		v, err := m.RefreshProviders(context.Background(), instances, p)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	initial := refresh(map[string]any{"instanceId": "a", "fresh": true})
	if len(initial) != 2 || len(readCapture(t, captureA)) != 1 {
		t.Fatal("passive refresh must only check version")
	}
	for _, path := range []string{captureB, cacheA, cacheB} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("unexpected probe or cache: %s (%v)", path, err)
		}
	}
	before := refresh(nil)
	if len(readCapture(t, captureA)) != 2 || len(readCapture(t, captureB)) != 1 {
		t.Fatal("unscoped background refresh must be passive")
	}
	after := refresh(map[string]any{"instanceId": "a", "refreshModels": true})
	if _, err := os.Stat(cacheA); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(cacheB); !os.IsNotExist(err) {
		t.Fatal("unrelated instance model cache was written")
	}
	if len(readCapture(t, captureA)) <= 3 || len(readCapture(t, captureB)) != 1 || !reflect.DeepEqual(before[1], after[1]) {
		t.Fatal("model discovery must only probe requested instance and retain other snapshot")
	}
	b.Instance["enabled"] = false
	changed := refresh(map[string]any{"instanceId": "a"})
	if changed[1]["status"] != "disabled" || obj(changed[1]["auth"])["status"] != "unknown" || len(readCapture(t, captureB)) != 1 {
		t.Fatal("changed instance must not reuse stale authentication or trigger a probe")
	}
}
