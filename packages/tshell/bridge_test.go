package tshell

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeShell struct {
	mu            sync.Mutex
	openedURLs    []string
	pickResult    string
	pickOK        bool
	lastPickOpts  PickFolderOptions
	dragCalls     int
	maximizeCalls int
	showCalls     int
	launcherCalls int
	fullscreen    bool
}

func (f *fakeShell) OpenExternal(url string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.openedURLs = append(f.openedURLs, url)
	return true
}

func (f *fakeShell) PickFolder(opts PickFolderOptions) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastPickOpts = opts
	return f.pickResult, f.pickOK
}

func (f *fakeShell) Download(opts DownloadOptions) (DownloadResult, error) {
	return DownloadResult{Path: "/Users/test/Downloads/" + sanitizeDownloadFilename(opts.Filename), Filename: sanitizeDownloadFilename(opts.Filename)}, nil
}

func (f *fakeShell) StartWindowDrag() { f.mu.Lock(); f.dragCalls++; f.mu.Unlock() }
func (f *fakeShell) ToggleMaximize()  { f.mu.Lock(); f.maximizeCalls++; f.mu.Unlock() }
func (f *fakeShell) IsFullscreen() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.fullscreen
}
func (f *fakeShell) ShowAndActivate() { f.mu.Lock(); f.showCalls++; f.mu.Unlock() }
func (f *fakeShell) OpenLauncher()    { f.mu.Lock(); f.launcherCalls++; f.mu.Unlock() }

type fakeDialer struct {
	mu     sync.Mutex
	next   int
	active map[string]bool
	closed []string
}

func newFakeDialer() *fakeDialer {
	return &fakeDialer{active: make(map[string]bool)}
}

func (d *fakeDialer) CreateIdentity() (string, error) {
	return "privkey:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", nil
}

func (d *fakeDialer) Open(address string, remotePort int, _ string) (string, string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.next++
	h := fmt.Sprintf("handle-%d", d.next)
	d.active[h] = true
	return h, fmt.Sprintf("http://127.0.0.1:%d", 55000+d.next), nil
}

func (d *fakeDialer) Close(handle string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.active, handle)
	d.closed = append(d.closed, handle)
	return nil
}

func (d *fakeDialer) Path(handle string) (map[string]any, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.active[handle] {
		return nil, fmt.Errorf("closed")
	}
	return map[string]any{"kind": "direct", "latencyMs": 1.2}, nil
}

func (d *fakeDialer) isActive(handle string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.active[handle]
}

func TestMultiAppSecretTailcatAndPermissionIsolation(t *testing.T) {
	dataDir := t.TempDir()
	storeA, err := OpenAppSecretStore(dataDir, "app-a", "")
	if err != nil {
		t.Fatal(err)
	}
	storeB, err := OpenAppSecretStore(dataDir, "app-b", "")
	if err != nil {
		t.Fatal(err)
	}
	dialer := newFakeDialer()
	shellA := &fakeShell{pickResult: "/Users/a", pickOK: true}
	shellB := &fakeShell{pickResult: "/Users/b", pickOK: true}
	bridgeA := NewAppBridge(AppBridgeOptions{
		AppID:       "app-a",
		Permissions: AllPermissions(),
		Store:       storeA,
		Shell:       shellA,
		Dialer:      dialer,
	})
	bridgeB := NewAppBridge(AppBridgeOptions{
		AppID:       "app-b",
		Permissions: []Permission{PermTailcat, PermSecrets},
		Store:       storeB,
		Shell:       shellB,
		Dialer:      dialer,
	})
	bridgeRestricted := NewAppBridge(AppBridgeOptions{
		AppID:       "app-r",
		Permissions: []Permission{PermShellOpenExternal},
		Store:       storeB,
		Shell:       shellB,
		Dialer:      dialer,
	})

	// Secrets are strictly isolated between apps.
	if _, err := bridgeA.dispatch("secrets.set", json.RawMessage(`{"key":"token","value":"secret-A"}`)); err != nil {
		t.Fatalf("app-a secrets.set: %v", err)
	}
	if _, err := bridgeB.dispatch("secrets.set", json.RawMessage(`{"key":"token","value":"secret-B"}`)); err != nil {
		t.Fatalf("app-b secrets.set: %v", err)
	}
	gotA, _ := bridgeA.dispatch("secrets.get", json.RawMessage(`{"key":"token"}`))
	gotB, _ := bridgeB.dispatch("secrets.get", json.RawMessage(`{"key":"token"}`))
	if gotA != "secret-A" || gotB != "secret-B" {
		t.Fatalf("secret leak: A=%v B=%v", gotA, gotB)
	}

	// Tailcat handle ownership isolation.
	resA, err := bridgeA.dispatch("tailcat.open", json.RawMessage(`{"address":"tcA","remotePort":3773,"identity":"privkey:a"}`))
	if err != nil {
		t.Fatalf("app-a open: %v", err)
	}
	handleA := resA.(map[string]string)["handle"]
	resB, err := bridgeB.dispatch("tailcat.open", json.RawMessage(`{"address":"tcB","remotePort":8080,"identity":"privkey:b"}`))
	if err != nil {
		t.Fatalf("app-b open: %v", err)
	}
	handleB := resB.(map[string]string)["handle"]

	// App B cannot inspect, query path, or close App A's handle.
	openCheck, err := bridgeB.dispatch("tailcat.isHandleOpen", json.RawMessage(`{"handle":"`+handleA+`"}`))
	if err != nil || openCheck != false {
		t.Fatalf("app-b saw app-a handle open: got=%v err=%v", openCheck, err)
	}
	if _, err := bridgeB.dispatch("tailcat.path", json.RawMessage(`{"handle":"`+handleA+`"}`)); err == nil || !strings.Contains(err.Error(), "not owned") {
		t.Fatalf("expected ownership error on path, got %v", err)
	}
	if _, err := bridgeB.dispatch("tailcat.close", json.RawMessage(`{"handle":"`+handleA+`"}`)); err == nil || !strings.Contains(err.Error(), "not owned") {
		t.Fatalf("expected ownership error on close, got %v", err)
	}
	if !dialer.isActive(handleA) {
		t.Fatal("app-b must not be able to close app-a handle")
	}

	// App A CloseAllHandles closes ONLY handleA, leaving handleB alive.
	bridgeA.CloseAllHandles()
	if dialer.isActive(handleA) {
		t.Fatal("expected handleA closed")
	}
	if !dialer.isActive(handleB) {
		t.Fatal("expected handleB still active after app-a CloseAllHandles")
	}
	if bridgeA.HandleCount() != 0 || bridgeB.HandleCount() != 1 {
		t.Fatalf("unexpected handle counts: A=%d B=%d", bridgeA.HandleCount(), bridgeB.HandleCount())
	}

	// Permission allowlist enforcement.
	for _, tc := range []struct {
		action string
		params string
		want   string
	}{
		{"tailcat.createIdentity", `{}`, "permission denied: tailcat"},
		{"tailcat.open", `{"address":"tc","remotePort":80,"identity":"x"}`, "permission denied: tailcat"},
		{"secrets.get", `{"key":"token"}`, "permission denied: secrets"},
		{"secrets.set", `{"key":"token","value":"x"}`, "permission denied: secrets"},
		{"secrets.delete", `{"key":"token"}`, "permission denied: secrets"},
		{"shell.pickFolder", `{}`, "permission denied: shell.pickFolder"},
	} {
		if _, err := bridgeRestricted.dispatch(tc.action, json.RawMessage(tc.params)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: got err=%v want %q", tc.action, err, tc.want)
		}
	}
	if res, err := bridgeRestricted.dispatch("shell.openLauncher", nil); err != nil || res != true {
		t.Fatalf("openLauncher should always succeed: res=%v err=%v", res, err)
	}
	bridgeRestricted.HandleRawMessage(`{"action":"shell.startWindowDrag"}`)
	if shellB.dragCalls != 0 {
		t.Fatal("expected startWindowDrag ignored without shell.window permission")
	}

	// Restricted app without shell.openUrl ignores deep links.
	bridgeRestricted.EmitOpenURL("custom://hello")
	if shellB.showCalls != 0 {
		t.Fatal("expected deep link ignored without shell.openUrl permission")
	}
}

func TestBootstrapScriptAliasesAndContract(t *testing.T) {
	generic := BuildBootstrapScript(BootstrapOptions{
		AppID:          "notes",
		AppName:        "Notes",
		Permissions:    DefaultUserPermissions(),
		LegacyT3Bridge: false,
	})
	for _, needle := range []string{
		"wails:runtime:ready",
		"window.__tshell =",
		"window.__tshellInternal =",
		"hasPermission:",
		"openLauncher:",
		"contextmenu",
		"hasUserSelection",
		"event.clientY > 42",
	} {
		if !strings.Contains(generic, needle) {
			t.Fatalf("generic bootstrap missing %q", needle)
		}
	}
	if strings.Contains(generic, "__t3NativeMac") {
		t.Fatal("generic mini-app must NOT receive __t3NativeMac alias")
	}

	t3 := BuildBootstrapScript(BootstrapOptions{
		AppID:          "t3lite",
		AppName:        "T3Lite",
		Permissions:    AllPermissions(),
		LegacyT3Bridge: true,
	})
	if !strings.Contains(t3, "window.__t3NativeMac = sdk;") || !strings.Contains(t3, "window.__t3NativeMacInternal = internal;") {
		t.Fatal("legacy T3Lite bootstrap must expose __t3NativeMac alias")
	}

	launcher := BuildLauncherBootstrapScript()
	if strings.Contains(launcher, "__tshell =") || strings.Contains(launcher, "tailcat.open") {
		t.Fatal("launcher bootstrap must not expose privileged SDK")
	}
}

func TestBridgeDeepLinkBufferingAndShellValidation(t *testing.T) {
	store, err := OpenSecretStore(filepath.Join(t.TempDir(), "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	shell := &fakeShell{fullscreen: true}
	var scripts []string
	bridge := NewAppBridge(AppBridgeOptions{
		AppID:       "t3lite",
		Permissions: AllPermissions(),
		Store:       store,
		Shell:       shell,
		Dialer:      newFakeDialer(),
		EmitJS: func(s string) {
			scripts = append(scripts, s)
		},
	})

	if res, err := bridge.dispatch("shell.openExternal", json.RawMessage(`{"url":"file:///etc/passwd"}`)); err != nil || res != false {
		t.Fatalf("expected file:// rejected, res=%v err=%v", res, err)
	}
	if res, err := bridge.dispatch("shell.openExternal", json.RawMessage(`{"url":"https://example.com"}`)); err != nil || res != true {
		t.Fatalf("expected https:// allowed, res=%v err=%v", res, err)
	}

	bridge.EmitOpenURL("t3lite://pair?host=1")
	if len(scripts) != 0 {
		t.Fatalf("expected buffered before OnPageReady, got %v", scripts)
	}
	bridge.OnPageReady()
	if len(scripts) != 2 || !strings.Contains(scripts[0], "emitFullscreen(true)") || !strings.Contains(scripts[1], "emitOpenUrl(\"t3lite://pair?host=1\")") {
		t.Fatalf("unexpected flushed scripts: %v", scripts)
	}
	scripts = nil
	bridge.OnNavigationStarted()
	bridge.EmitOpenURL("t3lite://after-nav")
	if len(scripts) != 0 {
		t.Fatalf("expected buffering after nav reset, got %v", scripts)
	}
}

type blockingShell struct {
	fakeShell
	entered chan struct{}
	release chan struct{}
}

func (b *blockingShell) PickFolder(_ PickFolderOptions) (string, bool) {
	close(b.entered)
	<-b.release
	return "/Users/test/async", true
}

func TestHandleRawMessageAsyncDoesNotBlockConcurrentRequests(t *testing.T) {
	store, err := OpenSecretStore(filepath.Join(t.TempDir(), "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set("k", "v"); err != nil {
		t.Fatal(err)
	}
	shell := &blockingShell{
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
	resolved := make(chan string, 4)
	bridge := NewAppBridge(AppBridgeOptions{
		AppID:       "t3lite",
		Permissions: AllPermissions(),
		Store:       store,
		Shell:       shell,
		Dialer:      newFakeDialer(),
		EmitJS: func(s string) {
			resolved <- s
		},
	})

	bridge.HandleRawMessageAsync(`{"id":1,"action":"shell.pickFolder","params":{}}`)
	select {
	case <-shell.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for slow shell.pickFolder")
	}

	bridge.HandleRawMessageAsync(`{"id":2,"action":"secrets.get","params":{"key":"k"}}`)
	select {
	case msg := <-resolved:
		if !strings.Contains(msg, `resolve(2, "v")`) {
			t.Fatalf("expected fast request id=2 first, got %q", msg)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("fast request blocked behind slow shell.pickFolder")
	}

	close(shell.release)
	select {
	case msg := <-resolved:
		if !strings.Contains(msg, `resolve(1, "/Users/test/async")`) {
			t.Fatalf("expected slow request id=1 to resolve, got %q", msg)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for slow request id=1")
	}
}
