package provider

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAntigravityQuotaRefresh(t *testing.T) {
	m, ctrl, inst := controlFixture(t, "antigravity")
	cfg := obj(inst["config"])
	cfg["authMethod"] = "oauth-personal"
	helper := filepath.Join(m.config.BaseDir, "provider-managed", "usage", antigravityBinaryName())
	if err := os.MkdirAll(filepath.Dir(helper), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(str(cfg["binaryPath"]), []byte("#!/bin/sh\n[ \"$1\" = --version ] && echo 1.5.30\n"), 0700); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
[ "$1" = acp ] && [ "$2" = --gemini-dir ] && [ "$3" = "$GEMINI_HOME" ] && [ "$5" = antigravity-acp ] || exit 10
IFS= read -r init || exit 11
printf '%s\n' '{"id":1,"result":{"protocolVersion":1,"agentInfo":{"version":"1.6.1"}}}'
IFS= read -r new || exit 12
printf '%s\n' '{"id":2,"result":{"sessionId":"s"}}' '{"method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"available_commands_update","availableCommands":[{"name":"usage"}]}}}'
IFS= read -r cmd || exit 13
# Cleanup cancels the disposable session even if it never received a prompt.
case "$cmd" in *'"method":"session/cancel"'*) exit 0;; esac
printf '%s\n' "$cmd" >> "$0.calls"
printf '%s\n' '{"method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"### Quota\n- **Gemini Models**\n  - Weekly Limit Remaining: 37%\n"}}}}' '{"id":3,"result":{"stopReason":"end_turn","usage":{}}}'
`
	install := func(body string) {
		t.Helper()
		if err := os.WriteFile(helper, []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	install(script)
	ctx := WithUsageRead(t.Context())
	instances, _ := ctrl.Instances(ctx)
	wake, stop := m.SubscribeProviderStatus()
	defer stop()
	refresh := func(c context.Context, input map[string]any) map[string]any {
		t.Helper()
		rows, err := m.RefreshProviders(c, instances, input)
		if err != nil || len(rows) != 1 {
			t.Fatal(err)
		}
		return obj(rows[0]["usageLimits"])
	}
	request := map[string]any{"refreshUsageLimits": true}
	if refresh(ctx, nil) != nil || refresh(t.Context(), request) != nil {
		t.Fatal("implicit quota probe")
	}
	if _, err := os.Stat(helper + ".calls"); !os.IsNotExist(err) {
		t.Fatal("unexpected call")
	}
	if rows, err := m.RefreshProviders(ctx, instances, map[string]any{"refreshUsageLimits": true, "omitProviders": true}); err != nil || len(rows) != 0 {
		t.Fatal("mobile refresh", err)
	}
	select {
	case <-wake:
	default:
		t.Fatal("missing mobile status wake")
	}
	rows, err := m.Snapshot(ctx, instances)
	if err != nil {
		t.Fatal(err)
	}
	w, _ := obj(rows[0]["usageLimits"])["windows"].([]map[string]any)
	if len(w) != 1 || w[0]["usedPercent"] != 63 || w[0]["id"] != "gemini-weekly" {
		t.Fatalf("quota missing: %v", rows[0]["usageLimits"])
	}
	if refresh(ctx, request) == nil || refresh(t.Context(), nil) != nil {
		t.Fatal("cache scope")
	}
	select {
	case <-wake:
		t.Fatal("cache wake loop")
	default:
	}
	data, _ := os.ReadFile(helper + ".calls")
	if strings.Count(string(data), "\n") != 1 || !strings.Contains(string(data), `"text":"/usage"`) {
		t.Fatal("unexpected command")
	}
	cfg["homePath"] = filepath.Join(m.config.BaseDir, "other")
	instances, _ = ctrl.Instances(ctx)
	if refresh(ctx, nil) != nil {
		t.Fatal("profile leak")
	}
	for _, bad := range []string{strings.Replace(script, "1.6.1", "1.5.30", 1), strings.Replace(script, `"name":"usage"`, `"name":"status"`, 1), strings.Replace(script, `"sessionId":"s"`, `"sessionId":"other"`, 1)} {
		install(bad)
		m.mu.Lock()
		delete(m.quotas, "local")
		m.mu.Unlock()
		refresh(ctx, request)
		after, _ := os.ReadFile(helper + ".calls")
		if string(after) != string(data) {
			t.Fatal("sent unadvertised command")
		}
	}
}
