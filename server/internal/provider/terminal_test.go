package provider

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestTerminalEnvironmentResolvesSyntheticConfigurationWithoutProviderProcess(t *testing.T) {
	base := t.TempDir()
	m, err := New(Config{BaseDir: base})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	marker := filepath.Join(base, "must-not-start")
	binary := filepath.Join(base, "bin", "fixture-cli")
	if err = os.MkdirAll(filepath.Dir(binary), 0755); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(binary, []byte("#!/bin/sh\n: > \"$PROVIDER_PROCESS_MARKER\"\nexit 99\n"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, driver := range []string{"codex", "claudeAgent"} {
		t.Run(driver, func(t *testing.T) {
			home := filepath.Join(base, driver+"-home")
			homeVariable := "CODEX_HOME"
			if driver == "claudeAgent" {
				homeVariable = "CLAUDE_CONFIG_DIR"
			}
			instance := map[string]any{"driver": driver, "enabled": true, "config": map[string]any{"binaryPath": binary, "homePath": home}, "environment": []any{map[string]any{"name": "PROVIDER_VALUE", "value": "synthetic-value"}, map[string]any{"name": homeVariable, "value": "other-home"}, map[string]any{"name": "PROVIDER_PROCESS_MARKER", "value": marker}, map[string]any{"name": "UNRESOLVED_REFERENCE", "value": "", "secret": map[string]any{"type": "synthetic"}}}}
			input := map[string]string{"HOME": base, "PATH": "/fixture/input/bin", "PROVIDER_VALUE": "request-value", homeVariable: "request-home"}
			inputBefore := map[string]string{}
			for k, v := range input {
				inputBefore[k] = v
			}
			encodedBefore, _ := json.Marshal(instance)
			environment, available, err := m.TerminalEnvironment(context.Background(), "synthetic-"+driver, instance, input)
			if err != nil || !available {
				t.Fatal("synthetic terminal environment was not resolved")
			}
			if environment["PROVIDER_VALUE"] != "synthetic-value" || environment[homeVariable] != home || environment["HOME"] != base || environment["PATH"] != filepath.Dir(binary)+string(os.PathListSeparator)+input["PATH"] {
				t.Fatal("provider environment precedence/home/CLI path mismatch")
			}
			if _, present := environment["UNRESOLVED_REFERENCE"]; present {
				t.Fatal("unresolved reference was injected")
			}
			encodedAfter, _ := json.Marshal(instance)
			if string(encodedBefore) != string(encodedAfter) || !reflect.DeepEqual(input, inputBefore) {
				t.Fatal("read-only terminal resolution mutated caller configuration")
			}
			if _, err = os.Stat(home); !os.IsNotExist(err) {
				t.Fatal("terminal resolution created or readied a provider home")
			}
		})
	}
	if _, err = os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("terminal environment resolution started the provider CLI")
	}
}
func TestTerminalEnvironmentUnavailableAndConfigurationFailure(t *testing.T) {
	m, err := New(Config{BaseDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	for _, instance := range []map[string]any{nil, {}, {"driver": "codex", "enabled": false}, {"driver": "codex", "config": map[string]any{"enabled": false}}} {
		env, available, err := m.TerminalEnvironment(context.Background(), "synthetic", instance, nil)
		if err != nil || available || env != nil {
			t.Fatal("unavailable instance was not accurately reported")
		}
	}
	_, available, err := m.TerminalEnvironment(context.Background(), "synthetic", map[string]any{"driver": "codex", "environment": map[string]any{"INVALID": "synthetic\x00private-value"}}, nil)
	if !available || err == nil || strings.Contains(err.Error(), "private-value") {
		t.Fatal("configuration failure did not remain bounded and value-free")
	}
}
