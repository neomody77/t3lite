package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestIdleCompactionLegacyModesPersistAndReadBack(t *testing.T) {
	cases := []struct {
		name    string
		current Object
		patch   Object
		mode    string
	}{
		{"default", Object{}, Object{}, "onReturn"},
		{"legacy enabled", Object{}, Object{"compactIdleThreads": true}, "beforeCacheExpires"},
		{"legacy disabled", Object{"idleCompaction": "beforeCacheExpires"}, Object{"compactIdleThreads": false}, "onReturn"},
		{"preserve never", Object{"idleCompaction": "off"}, Object{"compactIdleThreads": false}, "off"},
		{"legacy string", Object{}, Object{"compactIdleThreads": "off"}, "off"},
		{"explicit wins", Object{}, Object{"idleCompaction": "onReturn", "compactIdleThreads": true}, "onReturn"},
		{"unrelated patch preserves", Object{"compactIdleThreads": true}, Object{"theme": "dark"}, "beforeCacheExpires"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			s, err := New(dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(tc.current) > 0 {
				if _, err = s.Update(tc.current, nil); err != nil {
					t.Fatal(err)
				}
			}
			updated, err := s.Update(tc.patch, nil)
			if err != nil {
				t.Fatal(err)
			}
			reopened, err := New(dir)
			if err != nil {
				t.Fatal(err)
			}
			for _, value := range []Object{updated, s.Get(), s.Public(), reopened.Get()} {
				if value["idleCompaction"] != tc.mode || value["compactIdleThreads"] != (tc.mode == "beforeCacheExpires") {
					t.Fatalf("expected %s and matching legacy boolean: %v", tc.mode, value)
				}
			}
		})
	}
}

func TestFreshSettingsExposeNormalizedIdleMode(t *testing.T) {
	s, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if settings := s.Get(); settings["idleCompaction"] != "onReturn" || settings["compactIdleThreads"] != false {
		t.Fatalf("fresh settings lack normalized mode: %v", settings)
	}
}

func TestRemovedProviderSettings(t *testing.T) {
	dir := t.TempDir()
	s, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte(`{"providerInstances":{"google_work":{"driver":"antigravity","enabled":true,"config":{"customModels":["gemini-3-pro"]}}},"defaultModelSelection":{"instanceId":"google_work","model":"gemini-3-pro"}}`)
	if err = os.WriteFile(filepath.Join(dir, "userdata", "settings.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	s, err = New(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, operation := range []string{"create", "upsert"} {
		if _, err = s.Update(Object{}, Object{"operation": operation, "instanceId": "new_google", "instance": Object{"driver": "antigravity", "enabled": true}}); err != nil {
			t.Fatalf("expected native antigravity %s to succeed, got %v", operation, err)
		}
	}
	for _, patch := range []Object{
		{"providerInstances": Object{"new_google": Object{"driver": "antigravity", "enabled": false}}},
		{"providerInstances": Object{"google_work": Object{"enabled": true}}},
		{"defaultModelSelection": Object{"instanceId": "google_work", "model": "gemini-3-pro"}},
		{"favorites": []any{Object{"provider": "antigravity", "model": "gemini-3-pro"}}},
	} {
		if _, err = s.Update(patch, nil); err != nil {
			t.Fatalf("expected native antigravity patch %#v to succeed, got %v", patch, err)
		}
	}
	if _, err = s.Update(Object{"theme": "dark"}, nil); err != nil {
		t.Fatal(err)
	}
	if object(s.Get()["defaultModelSelection"])["instanceId"] != "google_work" {
		t.Fatal("stored selection replaced")
	}
	if _, err = s.Update(Object{}, Object{"operation": "remove", "instanceId": "google_work"}); err != nil {
		t.Fatal(err)
	}

	rawStale := []byte(`{"favorites":[{"provider":"claudeAgent","model":"agy-cli/gemini-4-neon"},{"provider":"antigravity","model":"antigravity/claude-legacy"},{"provider":"claudeAgent","model":"codex/gpt-6.1-sol"}],"providerInstances":{"claudeAgent":{"driver":"claudeAgent","enabled":true,"config":{"customModels":["agy-cli/gemini-4-neon",{"slug":"codex/gpt-6.1-sol","name":"GPT-6.1-Sol"}]}}}}`)
	if err = os.WriteFile(filepath.Join(dir, "userdata", "settings.json"), rawStale, 0600); err != nil {
		t.Fatal(err)
	}
	s, err = New(dir)
	if err != nil {
		t.Fatal(err)
	}
	pub := s.Public()
	favs, _ := pub["favorites"].([]any)
	if len(favs) != 1 || object(favs[0])["model"] != "codex/gpt-6.1-sol" {
		t.Fatalf("expected agy-cli favorite stripped from Public(), got %#v", favs)
	}
	customs, _ := object(object(object(pub["providerInstances"])["claudeAgent"])["config"])["customModels"].([]any)
	if len(customs) != 1 || object(customs[0])["slug"] != "codex/gpt-6.1-sol" {
		t.Fatalf("expected agy-cli customModel stripped from Public(), got %#v", customs)
	}
	for _, reject := range []struct {
		patch    Object
		mutation Object
	}{
		{Object{}, Object{"operation": "upsert", "instanceId": "claudeAgent", "instance": Object{"driver": "claudeAgent", "config": Object{"customModels": []any{"agy-cli/gemini-4-neon"}}}}},
		{Object{}, Object{"operation": "upsert", "instanceId": "google_work", "instance": Object{"driver": "antigravity", "config": Object{"customModels": []any{"agy-cli/gemini-4-neon"}}}}},
		{Object{"providerInstances": Object{"claudeAgent": Object{"config": Object{"customModels": []any{Object{"slug": "agy-cli/claude-opus-5-5"}}}}}}, nil},
		{Object{"providerInstances": Object{"google_work": Object{"config": Object{"models": []any{"antigravity/claude-opus"}}}}}, nil},
		{Object{"favorites": []any{Object{"provider": "claudeAgent", "model": "agy-cli/gemini-4-neon"}}}, nil},
		{Object{"setModelFavorites": []any{Object{"provider": "claudeAgent", "model": "agy-cli/gemini-4-neon", "favorite": true}}}, nil},
		{Object{"defaultModelSelection": Object{"instanceId": "google_work", "model": "agy-cli/gemini-4-neon"}}, nil},
	} {
		if _, err = s.Update(reject.patch, reject.mutation); err == nil {
			t.Fatalf("expected Update to reject agy-cli entry: %#v / %#v", reject.patch, reject.mutation)
		}
	}
	if _, err = s.Update(Object{"setModelFavorites": []any{Object{"provider": "claudeAgent", "model": "agy-cli/gemini-4-neon", "favorite": false}}}, nil); err != nil {
		t.Fatalf("expected removing stale agy-cli favorite to succeed, got %v", err)
	}
}
