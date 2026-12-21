package host

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"t3lite.local/server/internal/config"
	"t3lite.local/server/internal/provider"
)

func TestScopedProviderRefreshRPC(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	instances := Object{}
	for _, id := range []string{"codex", "claudeAgent"} {
		binary := filepath.Join(dir, id)
		if err := os.WriteFile(binary, []byte(`#!/bin/sh
printf '%s\n' "$*" >> "$0.calls"
case "$1" in
  --version) printf '1.2.3\n' ;;
  login) printf 'logged in\n' ;;
  auth) printf '{"loggedIn":true}\n' ;;
esac
`), 0700); err != nil {
			t.Fatal(err)
		}
		instances[id] = Object{"driver": id, "enabled": true, "config": Object{"binaryPath": binary}}
	}
	settings, err := config.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = settings.Update(Object{"providerInstances": instances}, nil); err != nil {
		t.Fatal(err)
	}
	m, err := provider.New(provider.Config{BaseDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	s := &Server{Settings: settings, Providers: m}
	calls := func(id string) int {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, id+".calls"))
		if err != nil {
			t.Fatal(err)
		}
		return strings.Count(string(data), "\n")
	}
	refresh := func(p Object) []Object {
		t.Helper()
		v, err := s.unary(context.Background(), "server.refreshProviders", p)
		if err != nil {
			t.Fatal(err)
		}
		return v.(Object)["providers"].([]Object)
	}
	before, err := m.Snapshot(context.Background(), s.providerInstances())
	if err != nil {
		t.Fatal(err)
	}
	if calls("codex") != 2 || calls("claudeAgent") != 2 {
		t.Fatal("expected two passive checks per enabled fixture")
	}
	after := refresh(Object{"instanceId": "codex", "refreshModels": true})
	if calls("codex") != 4 || calls("claudeAgent") != 2 {
		t.Fatalf("scoped refresh calls: codex=%d claudeAgent=%d", calls("codex"), calls("claudeAgent"))
	}
	if len(after) != len(before) {
		t.Fatalf("scoped refresh changed provider count: before=%d after=%d", len(before), len(after))
	}
	foundCodex := false
	for i := range before {
		if after[i]["instanceId"] != before[i]["instanceId"] {
			t.Fatalf("scoped refresh changed ordering at index %d: %v vs %v", i, before[i]["instanceId"], after[i]["instanceId"])
		}
		if after[i]["instanceId"] == "codex" {
			foundCodex = true
			continue
		}
		if !reflect.DeepEqual(before[i], after[i]) {
			t.Fatalf("scoped refresh mutated non-target snapshot %v", after[i]["instanceId"])
		}
	}
	if !foundCodex {
		t.Fatal("scoped refresh missing codex snapshot")
	}
	if got := refresh(Object{"instanceId": "missing", "refreshModels": true}); !reflect.DeepEqual(got, after) {
		t.Fatal("unknown instance changed snapshots")
	}
	if got := refresh(Object{"modelCatalogOnly": true, "refreshModels": true}); len(got) != 0 {
		t.Fatal("catalog-only refresh returned providers")
	}
	for _, id := range []any{"", nil, 12} {
		if _, err := s.unary(context.Background(), "server.refreshProviders", Object{"instanceId": id}); err == nil {
			t.Fatalf("accepted malformed id %v", id)
		}
	}
	if calls("codex") != 4 || calls("claudeAgent") != 2 {
		t.Fatal("non-target request ran a probe")
	}
	if got := refresh(Object{"instanceId": "codex", "omitProviders": true}); len(got) != 0 || calls("codex") != 6 {
		t.Fatal("omitProviders must still refresh")
	}
	got := refresh(Object{"instanceId": "codex", "cwd": dir, "workspaceSnapshotsOnDemand": true, "omitProviders": true})
	if len(got) != 1 || got[0]["instanceId"] != "codex" || calls("codex") != 6 || calls("claudeAgent") != 2 {
		t.Fatal("workspace reply was not scoped")
	}
	if models, _ := json.Marshal(got[0]["models"]); string(models) != "[]" {
		t.Fatalf("workspace reply included models: %s", models)
	}
}
