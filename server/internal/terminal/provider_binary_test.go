package terminal

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"t3lite.local/server/internal/provider"
)

func TestProviderConfiguredTerminalRunsOnlyOrdinaryShell(t *testing.T) {
	for _, driver := range []string{"codex", "claudeAgent"} {
		t.Run(driver, func(t *testing.T) {
			cwd := t.TempDir()
			home := filepath.Join(cwd, "configured-home")
			binary := filepath.Join(cwd, "bin", "provider-cli")
			marker := filepath.Join(cwd, "provider-must-not-run")
			if err := os.MkdirAll(filepath.Dir(binary), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(binary, []byte("#!/bin/sh\n: > \"$PROVIDER_PROCESS_MARKER\"\nexit 99\n"), 0700); err != nil {
				t.Fatal(err)
			}
			pm, err := provider.New(provider.Config{BaseDir: cwd})
			if err != nil {
				t.Fatal(err)
			}
			defer pm.Close()
			homeVariable := "CODEX_HOME"
			if driver == "claudeAgent" {
				homeVariable = "CLAUDE_CONFIG_DIR"
			}
			instance := map[string]any{"driver": driver, "enabled": true, "config": map[string]any{"binaryPath": binary, "homePath": home}, "environment": []any{map[string]any{"name": "PROVIDER_VALUE", "value": "synthetic-configured"}, map[string]any{"name": homeVariable, "value": "synthetic-env-home"}, map[string]any{"name": "PROVIDER_PROCESS_MARKER", "value": marker}}}
			script := "if [ \"$PROVIDER_VALUE\" = synthetic-configured ] && [ \"$" + homeVariable + "\" = \"$EXPECTED_HOME\" ] && [ \"$HOME\" = \"$EXPECTED_HOME_BASE\" ]; then case \"$PATH\" in \"$EXPECTED_BIN\":*) printf 'PROVIDER_ENV_OK\\n';; *) exit 11;; esac; else exit 12; fi"
			m, err := New(Config{BaseDir: cwd, Shell: "/bin/sh", ShellArgs: []string{"-c", script}, ResolveProviderEnvironment: func(ctx context.Context, id string, input map[string]string) (map[string]string, bool, error) {
				return pm.TerminalEnvironment(ctx, id, instance, input)
			}})
			if err != nil {
				t.Fatal(err)
			}
			defer m.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			p := map[string]any{"threadId": "synthetic-thread", "terminalId": "term-1", "cwd": cwd, "providerInstanceId": "synthetic-instance", "env": map[string]any{"HOME": cwd, "ENV": "", "EXPECTED_HOME_BASE": cwd, "EXPECTED_HOME": home, "EXPECTED_BIN": filepath.Dir(binary), "PROVIDER_VALUE": "request-value", homeVariable: "request-home"}}
			events, err := m.Subscribe(ctx, "terminal.attach", p)
			if err != nil {
				t.Fatal("configured provider terminal was rejected")
			}
			var output strings.Builder
			eventUntil(t, ctx, events, func(event map[string]any) bool {
				if event["type"] == "output" {
					output.WriteString(event["data"].(string))
				}
				if event["type"] == "exited" {
					if event["exitCode"] != 0 {
						t.Error("ordinary shell did not receive configured environment")
					}
					return true
				}
				return false
			})
			if !strings.Contains(output.String(), "PROVIDER_ENV_OK") {
				t.Fatal("provider environment did not reach ordinary PTY")
			}
			if _, err = os.Stat(marker); !os.IsNotExist(err) {
				t.Fatal("environment lookup started provider inference CLI")
			}
			if _, err = os.Stat(home); !os.IsNotExist(err) {
				t.Fatal("terminal lookup accessed or created provider native home")
			}
		})
	}
}

func TestProviderLookupValidatesExistingSessionOutsideManagerLock(t *testing.T) {
	cwd := t.TempDir()
	var m *Manager
	calls := 0
	var err error
	m, err = New(Config{BaseDir: cwd, Shell: "/bin/sh", ShellArgs: []string{"-i"}, ResolveProviderEnvironment: func(ctx context.Context, id string, input map[string]string) (map[string]string, bool, error) {
		calls++
		if _, err := m.Dispatch(ctx, "subscribeTerminalMetadata", nil); err != nil {
			return nil, true, err
		}
		return input, id == "configured", nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	p := map[string]any{"threadId": "fixture-thread", "terminalId": "term-1", "cwd": cwd, "providerInstanceId": "configured", "env": map[string]any{"HOME": cwd, "ENV": ""}}
	if _, err = m.Dispatch(context.Background(), "terminal.open", p); err != nil {
		t.Fatal(err)
	}
	p["providerInstanceId"] = "unknown"
	_, err = m.Dispatch(context.Background(), "terminal.open", p)
	var typed *Error
	if !errors.As(err, &typed) || typed.Tag != "TerminalProviderInstanceNotFoundError" || calls != 2 {
		t.Fatal("existing terminal silently ignored unavailable provider selection")
	}
}

type inputOracleCase struct {
	Data   string `json:"data"`
	Binary bool   `json:"binary"`
	Hex    string `json:"hex"`
}

func terminalInputCases() []inputOracleCase {
	out := []inputOracleCase{}
	for _, data := range []string{"中", "😀", "中😀Āÿ", "𝄞", "ASCII"} {
		for _, binary := range []bool{false, true} {
			out = append(out, inputOracleCase{Data: data, Binary: binary, Hex: hex.EncodeToString(ptyInput(data, binary))})
		}
	}
	return out
}
func TestBinaryInputUsesUTF16LowBytesAndOrdinaryUTF8(t *testing.T) {
	for _, test := range []struct {
		data   string
		binary bool
		hex    string
	}{{"中", true, "2d"}, {"😀", true, "3d00"}, {"中😀Āÿ", true, "2d3d0000ff"}, {"中😀", false, "e4b8adf09f9880"}} {
		if got := hex.EncodeToString(ptyInput(test.data, test.binary)); got != test.hex {
			t.Fatal("PTY byte conversion differs from Node UTF-16/latin1 semantics")
		}
	}
}
func TestRealPTYReceivesBinaryUnicodeAndPlainUTF8Bytes(t *testing.T) {
	for _, test := range []struct {
		name, data string
		binary     bool
	}{{"chinese-low-byte", "中", true}, {"emoji-surrogate-bytes", "😀", true}, {"mixed-low-bytes", "中😀Āÿ", true}, {"ordinary-utf8", "中😀", false}} {
		t.Run(test.name, func(t *testing.T) {
			cwd := t.TempDir()
			want := hex.EncodeToString(ptyInput(test.data, test.binary))
			script := fmt.Sprintf("stty raw -echo; printf '__INPUT_READY__\\n__BYTES_BEGIN__'; dd bs=1 count=%d 2>/dev/null | od -An -tx1; printf '__BYTES_END__\\n'", len(ptyInput(test.data, test.binary)))
			m, err := New(Config{BaseDir: cwd, Shell: "/bin/sh", ShellArgs: []string{"-c", script}})
			if err != nil {
				t.Fatal(err)
			}
			defer m.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			p := map[string]any{"threadId": "binary-fixture", "terminalId": "term-1", "cwd": cwd, "env": map[string]any{"HOME": cwd, "ENV": ""}}
			events, err := m.Subscribe(ctx, "terminal.attach", p)
			if err != nil {
				t.Fatal(err)
			}
			var output strings.Builder
			consume := func(event map[string]any) bool {
				if event["type"] == "output" {
					output.WriteString(event["data"].(string))
				}
				return strings.Contains(output.String(), "__INPUT_READY__")
			}
			eventUntil(t, ctx, events, consume)
			p["data"], p["binary"] = test.data, test.binary
			if _, err = m.Dispatch(ctx, "terminal.write", p); err != nil {
				t.Fatal("schema-accepted Unicode input was rejected")
			}
			eventUntil(t, ctx, events, func(event map[string]any) bool {
				if event["type"] == "output" {
					output.WriteString(event["data"].(string))
				}
				return strings.Contains(output.String(), "__BYTES_END__")
			})
			_, body, ok := strings.Cut(output.String(), "__BYTES_BEGIN__")
			if !ok {
				t.Fatal("byte capture did not start")
			}
			body, _, ok = strings.Cut(body, "__BYTES_END__")
			if !ok || strings.Join(strings.Fields(body), "") != want {
				t.Fatal("actual PTY input bytes differ from selected encoding")
			}
		})
	}
}
