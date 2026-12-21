package provider

import (
	"os"
	"testing"
	"time"
)

// Real subprocess, synthetic ACP only. The CLI owns its login; the host never
// sees a token file and must not infer authentication from cached models.
func TestAntigravityProfileRefreshLifecycle(t *testing.T) {
	m, ctrl, inst := controlFixture(t, "antigravity")
	cfg := obj(inst["config"])
	delete(cfg, "homePath")
	script := `#!/bin/sh
if [ "$1" = --version ]; then echo 1.5.30; exit; fi
[ -n "$SSH_CONNECTION" ] || exit 10
if [ "$2" = --login ]; then
 printf 'https://accounts.google.com/auth?state=fixture\n'
 IFS= read -r value || exit 11
 [ "$value" = fixture ] || exit 12
 : > "$0.active"
 exit 0
fi
IFS= read -r init || exit 13
printf '%s\n' '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentCapabilities":{"auth":{"logout":{}}}}}'
IFS= read -r rpc || exit 14
case "$rpc" in
 *session/new*) [ -f "$0.active" ] || exit 15; printf '%s\n' '{"jsonrpc":"2.0","id":2,"result":{"sessionId":"ok"}}';;
 *logout*) rm "$0.active"; printf '%s\n' '{"jsonrpc":"2.0","id":2,"result":{}}';;
 *) exit 16;;
esac
`
	if err := os.WriteFile(str(cfg["binaryPath"]), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	input := map[string]any{"instanceId": "local"}
	check := func(mgr *Manager, want string) {
		t.Helper()
		instances, err := ctrl.Instances(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		rows, err := mgr.RefreshProviders(t.Context(), instances, map[string]any{"instanceId": "local", "fresh": true})
		if err != nil || len(rows) != 1 {
			t.Fatal("refresh failed", err)
		}
		if got := obj(rows[0]["auth"])["status"]; got != want {
			t.Fatalf("auth=%v, want %s", got, want)
		}
	}
	check(m, "unauthenticated")
	changed, stop := m.SubscribeProviderStatus()
	defer stop()
	for range 2 {
		sub, _, err := m.Subscribe(t.Context(), "provider.auth.subscribe", input)
		if err != nil {
			t.Fatal(err)
		}
		start := dispatchControl(t, m, "provider.auth.start", input)
		nextControl(t, sub, "waiting")
		dispatchControl(t, m, "provider.auth.complete", map[string]any{"instanceId": "local", "flowId": start["flowId"], "callbackUrl": "fixture"})
		nextControl(t, sub, "succeeded")
		select {
		case <-changed:
		case <-time.After(4 * time.Second):
			t.Fatal("no refreshed provider status")
		}
		check(m, "authenticated")
		restarted, err := New(m.config)
		if err != nil {
			t.Fatal(err)
		}
		check(restarted, "authenticated")
		dispatchControl(t, restarted, "provider.auth.logout", input)
		check(restarted, "unauthenticated")
		check(m, "unauthenticated")
		_ = restarted.Close()
	}
}
