package provider

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

// Simulate a CLI that reports success even if its host has already stopped it.
type lateLogin struct {
	*mockControlProcess
	writeErr error
}

func (p *lateLogin) Close() error { p.finish(nil); return nil }
func (p *lateLogin) Write(b []byte) error {
	if p.writeErr != nil {
		return p.writeErr
	}
	return p.mockControlProcess.Write(b)
}

func TestAntigravityOAuthVerification(t *testing.T) {
	for _, outcome := range []string{"timeout", "cancel", "write failure"} {
		t.Run(outcome, func(t *testing.T) {
			m, control, instance := controlFixture(t, "antigravity")
			p := &lateLogin{mockControlProcess: &mockControlProcess{done: make(chan struct{})}}
			var output func([]byte)
			control.Launch = func(_ context.Context, _ ControlCommand, emit func([]byte)) (ControlProcess, error) {
				output = emit
				emit([]byte("https://accounts.google.com/auth?state=fixture\n"))
				return p, nil
			}
			input := map[string]any{"instanceId": "local"}
			sub, _, err := m.Subscribe(t.Context(), "provider.auth.subscribe", input)
			if err != nil {
				t.Fatal(err)
			}
			started := dispatchControl(t, m, "provider.auth.start", input)
			nextControl(t, sub, "waiting")
			output([]byte(strings.Repeat(".", 17000)))
			input["flowId"] = started["flowId"]
			input["interactionId"] = started["flowId"]
			input["callbackUrl"] = "https://example.invalid/?code=fixture"
			input["response"] = map[string]any{"type": "credentials", "values": map[string]any{"code": "fixture"}}
			method := "provider.auth.respond"
			if outcome == "cancel" {
				method = "provider.auth.complete"
			}
			if outcome == "write failure" {
				p.writeErr = errors.New("private input error")
			}
			_, _, err = m.Dispatch(t.Context(), method, input)
			if (err != nil) != (p.writeErr != nil) {
				t.Fatalf("submission error %v", err)
			}
			state := nextControl(t, sub, "verifying")
			if state["interaction"] != nil || state["authorizationUrl"] != nil {
				t.Fatal("verification retained login data")
			}
			s := m.controls()
			s.mu.Lock()
			flow := s.auth["local"]
			s.mu.Unlock()
			output([]byte("fixture https://accounts.google.com/new\n"))
			if p.writeErr == nil {
				select {
				case <-sub:
					t.Fatal("CLI output republished the interaction")
				default:
				}
				for _, op := range []string{"provider.auth.respond", "provider.auth.complete"} {
					if _, _, err = m.Dispatch(t.Context(), op, input); err == nil {
						t.Fatal("accepted duplicate submission")
					}
				}
				if string(p.input) != "fixture\n" {
					t.Fatal("expected a single line")
				}
			}
			phase := "failed"
			switch outcome {
			case "cancel":
				phase = "cancelled"
				dispatchControl(t, m, "provider.auth.cancel", input)
			case "timeout":
				flow.verifyTimer.Reset(time.Millisecond)
			}
			terminal := nextControl(t, sub, phase)
			if phase == "failed" && !strings.Contains(str(terminal["message"]), "Start sign-in again") {
				t.Fatal("missing retry instruction")
			}
			select {
			case <-flow.oauthDone:
			case <-time.After(2 * time.Second):
				t.Fatal("login process still active")
			}
			output([]byte("late output"))
			if obj(instance["config"])["authMethod"] != nil {
				t.Fatal("late success persisted")
			}
			select {
			case <-sub:
				t.Fatal("late success published")
			default:
			}
		})
	}
}

func TestAntigravityOAuthRefresh(t *testing.T) {
	for _, action := range []string{"logout", "relogin"} {
		t.Run(action, func(t *testing.T) {
			m, _, instance := controlFixture(t, "antigravity")
			config := obj(instance["config"])
			delete(config, "homePath")
			binary := str(config["binaryPath"])
			script := `#!/bin/sh
if [ "$2" = --login ]; then
 printf 'https://accounts.google.com/auth?state=fixture\n'
 IFS= read -r code || exit 11
 [ "$code" = fixture ] || exit 12
 if IFS= read -r unexpected; then exit 13; fi
 printf 'echoed input %s\n' "$code" >&2
 exit 0
fi
if [ -f "$0.probing" ]; then
 IFS= read -r request || exit 14
 printf '%s\n' '{"jsonrpc":"2.0","id":1,"result":{"agentCapabilities":{"auth":{"logout":{}}}}}'
 IFS= read -r request || exit 15
 printf '%s\n' '{"jsonrpc":"2.0","id":2,"result":{}}'
 exit 0
fi
: > "$0.probing"
exec /bin/sleep 60
`
			if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			input := map[string]any{"instanceId": "local"}
			sub, _, err := m.Subscribe(t.Context(), "provider.auth.subscribe", input)
			if err != nil {
				t.Fatal(err)
			}
			started := dispatchControl(t, m, "provider.auth.start", input)
			nextControl(t, sub, "waiting")
			dispatchControl(t, m, "provider.auth.complete", map[string]any{"instanceId": "local", "flowId": started["flowId"], "callbackUrl": "fixture"})
			nextControl(t, sub, "succeeded")
			s := m.controls()
			s.mu.Lock()
			flow := s.auth["local"]
			s.mu.Unlock()
			deadline := time.Now().Add(2 * time.Second)
			for {
				if _, err := os.Stat(binary + ".probing"); err == nil {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("model probe never ran")
				}
				time.Sleep(5 * time.Millisecond)
			}
			select {
			case <-flow.oauthDone:
				t.Fatal("expected active model probe")
			default:
			}
			if action == "logout" {
				dispatchControl(t, m, "provider.auth.logout", input)
			} else {
				next := dispatchControl(t, m, "provider.auth.start", input)
				dispatchControl(t, m, "provider.auth.cancel", map[string]any{"instanceId": "local", "flowId": next["flowId"]})
			}
			select {
			case <-flow.oauthDone:
			default:
				t.Fatal("model probe crossed account change")
			}
		})
	}
}
