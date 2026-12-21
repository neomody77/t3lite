package terminal

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func terminalBusinessErrorFixtures(t *testing.T) []map[string]any {
	t.Helper()
	cwd := t.TempDir()
	m, err := New(Config{BaseDir: cwd, Shell: "/bin/sh", ShellArgs: []string{"-i"}, ResolveProviderEnvironment: func(_ context.Context, id string, input map[string]string) (map[string]string, bool, error) {
		switch id {
		case "unknown", "disabled":
			return nil, false, nil
		case "broken":
			return nil, true, errors.New("synthetic-value-never-serialize")
		case "invalid-resolved":
			return map[string]string{"INVALID-KEY": "synthetic-value-never-serialize"}, true, nil
		default:
			return input, true, nil
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	base := map[string]any{"threadId": "fixture-thread", "terminalId": "term-1", "cwd": cwd, "env": map[string]any{"HOME": cwd, "ENV": ""}}
	fixtures := []map[string]any{}
	record := func(method string, p map[string]any) {
		_, err := m.Dispatch(context.Background(), method, p)
		var typed *Error
		if !errors.As(err, &typed) {
			t.Fatalf("terminal failure is not a typed business error for %s", method)
		}
		wire := typed.Wire()
		encoded, _ := json.Marshal(wire)
		if strings.Contains(string(encoded), "synthetic-value-never-serialize") {
			t.Fatal("terminal wire error disclosed a configuration value")
		}
		fixtures = append(fixtures, wire)
	}
	for _, id := range []string{"unknown", "disabled", "broken", "invalid-resolved"} {
		p := map[string]any{}
		for k, v := range base {
			p[k] = v
		}
		p["providerInstanceId"] = id
		record("terminal.open", p)
	}
	if _, err = m.Dispatch(context.Background(), "terminal.open", base); err != nil {
		t.Fatal(err)
	}
	record("terminal.write", map[string]any{"threadId": "fixture-thread", "terminalId": "term-1", "data": ""})
	record("terminal.resize", map[string]any{"threadId": "fixture-thread", "terminalId": "term-1", "cols": 0, "rows": 0})
	record("terminal.observe", map[string]any{"threadId": "fixture-thread", "terminalId": "absent"})
	record("terminal.open", map[string]any{"threadId": "fixture-thread", "terminalId": "missing-cwd", "cwd": filepath.Join(cwd, "absent")})
	path := filepath.Join(cwd, "not-directory")
	if err = os.WriteFile(path, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	record("terminal.open", map[string]any{"threadId": "fixture-thread", "terminalId": "file-cwd", "cwd": path})
	record("terminal.open", map[string]any{"threadId": "fixture-thread", "terminalId": "bad-size", "cwd": cwd, "cols": 0})
	record("terminal.open", map[string]any{"threadId": "fixture-thread", "terminalId": "bad-env", "cwd": cwd, "env": map[string]any{"BAD-KEY": "synthetic-value-never-serialize"}})
	if err = m.Close(); err != nil {
		t.Fatal(err)
	}
	record("terminal.write", map[string]any{"threadId": "fixture-thread", "terminalId": "term-1", "data": "a"})
	return fixtures
}
func TestTerminalBusinessErrorsUseOriginalUnionTags(t *testing.T) {
	allowed := map[string]bool{"TerminalProviderInstanceNotFoundError": true, "TerminalProviderEnvironmentError": true, "TerminalWriteError": true, "TerminalResizeError": true, "TerminalSessionLookupError": true, "TerminalCwdNotFoundError": true, "TerminalCwdNotDirectoryError": true, "TerminalNotRunningError": true}
	for _, wire := range terminalBusinessErrorFixtures(t) {
		if !allowed[wire["_tag"].(string)] {
			t.Fatal("terminal returned an error tag absent from original TerminalError union")
		}
	}
}
func TestOriginalTerminalCodecAndBinaryOracle(t *testing.T) {
	if os.Getenv("T3LITE_TERMINAL_ORACLE") != "1" {
		t.Skip("enable the original TypeScript terminal compatibility oracle explicitly")
	}
	fixture := map[string]any{"errors": terminalBusinessErrorFixtures(t), "input": terminalInputCases()}
	path := os.Getenv("T3LITE_TERMINAL_FIXTURES")
	if path == "" {
		path = filepath.Join(t.TempDir(), "terminal-wire.json")
	}
	encoded, err := json.Marshal(fixture)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, encoded, 0600); err != nil {
		t.Fatal(err)
	}
	_, source, _, _ := runtime.Caller(0)
	dir := filepath.Dir(source)
	command := exec.Command("node", "--experimental-strip-types", filepath.Join(dir, "testdata", "terminal-oracle.mjs"), path)
	output, err := command.CombinedOutput()
	if err != nil {
		if len(output) > 4000 {
			output = output[:4000]
		}
		t.Fatalf("original terminal oracle failed: %v\n%s", err, output)
	}
	t.Log(strings.TrimSpace(string(output)))
}
