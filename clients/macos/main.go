package main

import (
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	shell "github.com/t3tools/tshell"
)

const (
	defaultT3LiteWebURL = "https://app.example.test"
	defaultT3LitePort   = 49371
)

type launchOptions struct {
	webURL          string
	port            int
	portSet         bool
	launcherPort    int
	launcherPortSet bool
	dataDir         string
	launcher        bool
	appID           string
	openURLs        []string
}

func isLaunchDeepLink(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	return scheme == shell.ShellURLScheme || strings.HasPrefix(scheme, "t3lite") || strings.HasPrefix(scheme, "t3code")
}

func parseLaunchArgs(args []string) (launchOptions, error) {
	var opts launchOptions
	filtered := make([]string, 0, len(args))
	for _, arg := range args {
		// LaunchServices may pass -psn_0_xxxxx on macOS cold launch.
		if strings.HasPrefix(arg, "-psn_") {
			continue
		}
		filtered = append(filtered, arg)
	}

	fs := flag.NewFlagSet("T3Lite", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&opts.webURL, "web-url", "", "remote T3Lite Web UI URL")
	port := fs.Int("port", defaultT3LitePort, "loopback proxy port for T3Lite (0 for ephemeral)")
	launcherPort := fs.Int("launcher-port", shell.DefaultLauncherPort, "loopback port for Mini-App Launcher (0 for ephemeral)")
	fs.StringVar(&opts.dataDir, "data-dir", "", "private application support directory")
	fs.BoolVar(&opts.launcher, "launcher", false, "open the Mini-App Launcher window on startup")
	fs.StringVar(&opts.appID, "app", "", "mini-app ID to open on startup")

	if err := fs.Parse(filtered); err != nil {
		return launchOptions{}, err
	}
	opts.port = *port
	opts.launcherPort = *launcherPort
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "port":
			opts.portSet = true
		case "launcher-port":
			opts.launcherPortSet = true
		}
	})
	for _, arg := range fs.Args() {
		if isLaunchDeepLink(arg) {
			opts.openURLs = append(opts.openURLs, strings.TrimSpace(arg))
		}
	}
	return opts, nil
}

func resolveDefaultWebURL(plistURL string) string {
	if normalized, err := shell.NormalizeWebURL(plistURL); err == nil {
		return normalized
	}
	return defaultT3LiteWebURL
}

func resolvePortOverride(opts launchOptions) (int, bool) {
	if opts.portSet {
		return opts.port, true
	}
	if env := strings.TrimSpace(os.Getenv("T3LITE_MACOS_PORT")); env != "" {
		if parsed, err := strconv.Atoi(env); err == nil && parsed >= 0 && parsed <= 65535 {
			return parsed, true
		}
	}
	return 0, false
}

func resolveURLOverride(opts launchOptions) string {
	if normalized, err := shell.NormalizeWebURL(opts.webURL); err == nil {
		return normalized
	}
	if normalized, err := shell.NormalizeWebURL(os.Getenv("T3LITE_MACOS_WEB_URL")); err == nil {
		return normalized
	}
	return ""
}

func buildT3LiteManifest(defaultURL string) shell.AppManifest {
	return shell.AppManifest{
		ID:             "t3lite",
		Name:           "T3Lite",
		Description:    "Minimal GUI for coding agents over HTTP(S) or Tailcat",
		Icon:           "T3",
		Accent:         "#0f766e",
		EntryType:      shell.EntryTypeURL,
		URL:            defaultURL,
		DefaultURL:     defaultURL,
		Port:           defaultT3LitePort,
		Schemes:        []string{"t3lite", "t3code"},
		Permissions:    shell.AllPermissions(),
		LegacyT3Bridge: true,
		Builtin:        true,
		Pinned:         true,
		Width:          1280,
		Height:         860,
	}
}

func resolveStartupMode(plistMode string) string {
	if strings.EqualFold(strings.TrimSpace(plistMode), shell.StartupModeLauncher) {
		return shell.StartupModeLauncher
	}
	return shell.StartupModeDefaultApp
}

func resolveHostGatewayDomain(startupMode string, opts launchOptions) string {
	if startupMode != shell.StartupModeLauncher {
		return ""
	}
	if opts.portSet || opts.launcherPortSet || strings.TrimSpace(os.Getenv("T3LITE_MACOS_PORT")) != "" {
		return ""
	}
	return shell.DefaultGatewayDomain
}

func main() {
	opts, err := parseLaunchArgs(os.Args[1:])
	if err != nil {
		fmt.Fprintf(os.Stderr, "parse flags: %v\n", err)
		os.Exit(1)
	}

	home, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintf(os.Stderr, "resolve home dir: %v\n", err)
		os.Exit(1)
	}

	displayName := strings.TrimSpace(shell.BundleInfoString("CFBundleDisplayName"))
	if displayName == "" {
		displayName = "T3Lite"
	}
	startupMode := resolveStartupMode(shell.BundleInfoString("TShellStartupMode"))
	defaultWebURL := resolveDefaultWebURL(shell.BundleInfoString("T3LiteWebURL"))

	dataDir := strings.TrimSpace(opts.dataDir)
	if dataDir == "" {
		dataDir = shell.DefaultDataDir(home, displayName)
	}

	cfg := shell.RuntimeConfig{
		Name:                  displayName,
		Description:           displayName + " Desktop Runtime",
		DataDir:               dataDir,
		StartupMode:           startupMode,
		DefaultAppID:          "t3lite",
		LauncherPort:          opts.launcherPort,
		LauncherPortSet:       opts.launcherPortSet,
		HostGatewayDomain:     resolveHostGatewayDomain(startupMode, opts),
		AppPortOverrides:      map[string]int{},
		AppURLOverrides:       map[string]string{},
		BuiltinApps:           []shell.AppManifest{buildT3LiteManifest(defaultWebURL)},
		LegacyWebConfigPath:   filepath.Join(dataDir, "web-config.json"),
		LegacySecretStorePath: filepath.Join(dataDir, "tailcat-store.json"),
		InitialOpenURLs:       opts.openURLs,
		InitialOpenLauncher:   opts.launcher,
		InitialAppID:          strings.TrimSpace(opts.appID),
	}
	if port, ok := resolvePortOverride(opts); ok {
		cfg.AppPortOverrides["t3lite"] = port
	}
	if urlOverride := resolveURLOverride(opts); urlOverride != "" {
		cfg.AppURLOverrides["t3lite"] = urlOverride
	}

	rt, err := shell.NewRuntime(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "init runtime: %v\n", err)
		os.Exit(1)
	}
	if err := rt.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "app error: %v\n", err)
		os.Exit(1)
	}
}
