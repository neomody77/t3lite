package provider

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAntigravityManagedLogout(t *testing.T) {
	for _, tc := range []struct {
		name      string
		wantRPCs  int
		wantError bool
	}{
		{"oauth", 2, false}, {"unsupported", 1, true}, {"boolean", 1, true},
		{"rejected", 2, true}, {"timeout", 1, true}, {"saveFailure", 2, true},
		{"external", 0, true}, {"linkedData", 0, true}, {"ambient", 0, true},
		{"apiKey", 0, false}, {"legacy", 0, false}, {"current", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, control, instance := controlFixture(t, "antigravity")
			config := obj(instance["config"])
			home := filepath.Join(m.managedRoot(), "accounts", "local", "antigravity")
			if tc.name == "external" {
				home = t.TempDir()
			}
			if err := os.MkdirAll(home, 0700); err != nil {
				t.Fatal(err)
			}
			config["homePath"] = home
			config["authMethod"] = "oauth-personal"
			config["launchArgs"] = []string{"--gemini-dir", "unowned"}
			binary := str(config["binaryPath"])
			capabilities := `{"auth":{"logout":{}}}`
			reply := `"result":{}`
			switch tc.name {
			case "unsupported":
				capabilities = `{}`
			case "boolean":
				capabilities = `{"auth":{"logout":true}}`
			case "rejected":
				reply = `"error":{"code":-32000,"message":"fixture-secret"}`
			case "timeout":
				capabilities = "timeout"
			case "saveFailure":
				control.UpdateInstance = func(context.Context, string, map[string]any) error { return errors.New("fixture-secret") }
			case "ambient":
				delete(config, "homePath")
			case "apiKey":
				config["authMethod"] = "gemini-api-key"
				instance["environment"] = map[string]any{"GEMINI_API_KEY": "fixture-key"}
			case "linkedData":
				if err := os.Symlink(t.TempDir(), filepath.Join(home, antigravityAppDataDirName)); err != nil {
					t.Fatal(err)
				}
			}
			token := antigravityTokenPath(home)
			if tc.name == "current" {
				token = antigravityCLITokenPath(home)
			}
			local := tc.name == "legacy" || tc.name == "current" || tc.name == "external" || tc.name == "linkedData"
			if local {
				if err := os.MkdirAll(filepath.Dir(token), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(token, []byte("fixture"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			script := `#!/bin/sh
: > "$0.called"
[ "$*" = "acp --gemini-dir $GEMINI_HOME --app-data-dir antigravity-acp" ] || exit 11
printf '%s' "$GEMINI_HOME" > "$0.home"
IFS= read -r init || exit 12
printf '%s\n' "$init" > "$0.requests"
[ '` + capabilities + `' != timeout ] || exec /bin/sleep 60
printf '%s\n' '{"jsonrpc":"2.0","id":1,"result":{"agentCapabilities":` + capabilities + `}}'
IFS= read -r request || exit 13
printf '%s\n' "$request" >> "$0.requests"
printf '%s\n' '{"jsonrpc":"2.0","id":2,` + reply + `}'
`
			if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			ctx := t.Context()
			if tc.name == "timeout" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 500*time.Millisecond)
				defer cancel()
			}
			m.catalog = map[string]cachedSnapshot{"local": {}}
			_, _, err := m.Dispatch(ctx, "provider.auth.logout", map[string]any{"instanceId": "local"})
			if (err != nil) != tc.wantError || (err != nil && strings.Contains(err.Error(), "fixture-secret")) {
				t.Fatalf("logout error = %v", err)
			}
			if !tc.wantError {
				if _, ok := m.catalog["local"]; ok {
					t.Fatal("stale catalog")
				}
				if obj(instance["config"])["authMethod"] != nil || obj(instance["environment"])["GEMINI_API_KEY"] != nil {
					t.Fatal("settings retained")
				}
			} else if obj(instance["config"])["authMethod"] == nil {
				t.Fatal("settings cleared on failure")
			}
			if local {
				_, err := os.Stat(token)
				if (tc.wantError && err != nil) || (!tc.wantError && !os.IsNotExist(err)) {
					t.Fatalf("token stat = %v", err)
				}
			}
			if tc.wantRPCs == 0 {
				if _, err := os.Stat(binary + ".called"); !os.IsNotExist(err) {
					t.Fatal("unexpected CLI invocation")
				}
				return
			}
			if got, err := os.ReadFile(binary + ".home"); err != nil || string(got) != home {
				t.Fatalf("home = %q (%v)", got, err)
			}
			data, err := os.ReadFile(binary + ".requests")
			lines := strings.Split(strings.TrimSpace(string(data)), "\n")
			if err != nil || len(lines) != tc.wantRPCs {
				t.Fatalf("requests = %q (%v)", data, err)
			}
			for i, line := range lines {
				var msg map[string]any
				if json.Unmarshal([]byte(line), &msg) != nil || msg["method"] != []string{"initialize", "logout"}[i] {
					t.Fatalf("unexpected RPC %s", line)
				}
				if i == 1 && (obj(msg["params"]) == nil || len(obj(msg["params"])) != 0) {
					t.Fatalf("expected logout {} in %s", line)
				}
			}
		})
	}
}
