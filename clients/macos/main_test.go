package main

import (
	"reflect"
	"testing"

	shell "github.com/t3tools/tshell"
)

func TestParseLaunchArgs(t *testing.T) {
	opts, err := parseLaunchArgs([]string{
		"-psn_0_12345",
		"--web-url", "https://example.com",
		"--port=50123",
		"--launcher-port=0",
		"--launcher",
		"--app", "notes",
		"--data-dir", "/tmp/demo",
		"t3lite://pair?host=abc",
		"t3code://open?x=1",
		"tshell://launcher",
		"https://ignored.example.com",
	})
	if err != nil {
		t.Fatalf("parseLaunchArgs: %v", err)
	}
	if opts.webURL != "https://example.com" {
		t.Fatalf("webURL=%q", opts.webURL)
	}
	if opts.port != 50123 || !opts.portSet {
		t.Fatalf("port=%d portSet=%v", opts.port, opts.portSet)
	}
	if opts.launcherPort != 0 || !opts.launcherPortSet {
		t.Fatalf("launcherPort=%d launcherPortSet=%v", opts.launcherPort, opts.launcherPortSet)
	}
	if !opts.launcher || opts.appID != "notes" || opts.dataDir != "/tmp/demo" {
		t.Fatalf("unexpected opts: %+v", opts)
	}
	wantLinks := []string{"t3lite://pair?host=abc", "t3code://open?x=1", "tshell://launcher"}
	if !reflect.DeepEqual(opts.openURLs, wantLinks) {
		t.Fatalf("openURLs=%v want %v", opts.openURLs, wantLinks)
	}
}

func TestBuiltinT3LiteManifestDefaults(t *testing.T) {
	m := buildT3LiteManifest("https://app.example.test")
	if m.ID != "t3lite" || !m.Builtin || !m.Pinned || !m.LegacyT3Bridge {
		t.Fatalf("unexpected builtin flags: %+v", m)
	}
	if m.Port != defaultT3LitePort {
		t.Fatalf("port=%d want %d", m.Port, defaultT3LitePort)
	}
	if !reflect.DeepEqual(m.Schemes, []string{"t3lite", "t3code"}) {
		t.Fatalf("schemes=%v", m.Schemes)
	}
	if len(m.Permissions) != len(shell.AllPermissions()) {
		t.Fatalf("expected all permissions, got %v", m.Permissions)
	}
}

func TestResolveStartupMode(t *testing.T) {
	if got := resolveStartupMode("launcher"); got != shell.StartupModeLauncher {
		t.Fatalf("got %q", got)
	}
	if got := resolveStartupMode(""); got != shell.StartupModeDefaultApp {
		t.Fatalf("got %q", got)
	}
	if got := resolveStartupMode("default-app"); got != shell.StartupModeDefaultApp {
		t.Fatalf("got %q", got)
	}
}

func TestResolveHostGatewayDomain(t *testing.T) {
	t.Setenv("T3LITE_MACOS_PORT", "")
	if got := resolveHostGatewayDomain(shell.StartupModeLauncher, launchOptions{}); got != shell.DefaultGatewayDomain {
		t.Fatalf("launcher default got %q want %q", got, shell.DefaultGatewayDomain)
	}
	if got := resolveHostGatewayDomain(shell.StartupModeDefaultApp, launchOptions{}); got != "" {
		t.Fatalf("default-app got %q want empty", got)
	}
	if got := resolveHostGatewayDomain(shell.StartupModeLauncher, launchOptions{portSet: true}); got != "" {
		t.Fatalf("portSet got %q want empty", got)
	}
	if got := resolveHostGatewayDomain(shell.StartupModeLauncher, launchOptions{launcherPortSet: true}); got != "" {
		t.Fatalf("launcherPortSet got %q want empty", got)
	}
	t.Setenv("T3LITE_MACOS_PORT", "49999")
	if got := resolveHostGatewayDomain(shell.StartupModeLauncher, launchOptions{}); got != "" {
		t.Fatalf("env port got %q want empty", got)
	}
}
