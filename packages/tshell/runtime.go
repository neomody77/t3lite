package tshell

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/t3tools/t3-tailcat/mobile"
	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
)

const (
	StartupModeLauncher   = "launcher"
	StartupModeDefaultApp = "default-app"
	entryIdentityKey      = "__tshell_tailcat_identity"
)

type RuntimeConfig struct {
	Name                  string
	Description           string
	DataDir               string
	StartupMode           string
	DefaultAppID          string
	LauncherPort          int
	LauncherPortSet       bool
	HostGatewayDomain     string
	AppPortOverrides      map[string]int
	AppURLOverrides       map[string]string
	BuiltinApps           []AppManifest
	LegacyWebConfigPath   string
	LegacySecretStorePath string
	InitialOpenURLs       []string
	InitialOpenLauncher   bool
	InitialAppID          string
}

type windowShell struct {
	rt  *Runtime
	app *application.App
	win *application.WebviewWindow
}

func (s *windowShell) OpenExternal(rawURL string) bool {
	if !isAllowedExternalURL(rawURL) {
		return false
	}
	return openExternalURLNative(rawURL)
}

func (s *windowShell) PickFolder(opts PickFolderOptions) (string, bool) {
	if s.app == nil {
		return "", false
	}
	dialog := s.app.Dialog.OpenFile().
		CanChooseDirectories(true).
		CanChooseFiles(false).
		CanCreateDirectories(true)
	if title := strings.TrimSpace(opts.Title); title != "" {
		dialog.SetTitle(title)
	}
	if defaultPath := strings.TrimSpace(opts.DefaultPath); defaultPath != "" {
		dialog.SetDirectory(defaultPath)
	}
	if s.win != nil {
		dialog.AttachToWindow(s.win)
	}
	selected, err := dialog.PromptForSingleSelection()
	if err != nil || selected == "" {
		return "", false
	}
	return selected, true
}

func (s *windowShell) StartWindowDrag() {
	if s.win == nil {
		return
	}
	application.InvokeAsync(func() {
		startWindowDragNative(s.win.NativeWindow())
	})
}

func (s *windowShell) ToggleMaximize() {
	if s.win == nil {
		return
	}
	application.InvokeAsync(func() {
		s.win.Zoom()
	})
}

func (s *windowShell) IsFullscreen() bool {
	if s.win == nil {
		return false
	}
	return s.win.IsFullscreen()
}

func (s *windowShell) ShowAndActivate() {
	if s.win == nil {
		return
	}
	application.InvokeAsync(func() {
		s.win.Show()
		s.win.Focus()
		layoutTrafficLights(s.win.NativeWindow())
		activateAppNative()
	})
}

func (s *windowShell) OpenLauncher() {
	if s.rt != nil {
		go s.rt.OpenLauncher()
	}
}

func (s *windowShell) Download(opts DownloadOptions) (DownloadResult, error) {
	if s.rt == nil || s.rt.downloads == nil {
		return DownloadResult{}, fmt.Errorf("download manager unavailable")
	}
	return s.rt.downloads.StartDownload(context.Background(), opts)
}

type appInstance struct {
	appID    string
	manifest AppManifest
	store    *SecretStore
	proxy    *AppProxy
	bridge   *AppBridge
	win      *application.WebviewWindow
	winID    uint

	entryTunnelMu     sync.Mutex
	entryTunnelHandle string

	closed atomic.Bool
}

func (inst *appInstance) tunnelCount() int {
	count := 0
	if inst.bridge != nil {
		count += inst.bridge.HandleCount()
	}
	inst.entryTunnelMu.Lock()
	if inst.entryTunnelHandle != "" {
		count++
	}
	inst.entryTunnelMu.Unlock()
	return count
}

type Runtime struct {
	cfg      RuntimeConfig
	registry  *Registry
	gateway   *HostGateway
	launcher  *LauncherServer
	downloads *DownloadManager
	app       *application.App

	mu               sync.RWMutex
	rootMenu         *application.Menu
	appsMenu         *application.Menu
	launcherWin      *application.WebviewWindow
	launcherWinID    uint
	launcherCreating bool
	lastFocusedWin   *application.WebviewWindow
	instances        map[string]*appInstance
	launching        map[string]chan struct{}
	windowIndex      map[uint]*appInstance
	started          bool
	pendingDeepLinks []string
	pendingImportURL string
	pendingLink      *pendingDeepLink
}

type pendingDeepLink struct {
	view   LauncherPendingLinkView
	rawURL string
}

func NewRuntime(cfg RuntimeConfig) (*Runtime, error) {
	if strings.TrimSpace(cfg.Name) == "" {
		cfg.Name = "TShell"
	}
	if strings.TrimSpace(cfg.Description) == "" {
		cfg.Description = "TShell Multi-App Desktop Runtime"
	}
	if strings.TrimSpace(cfg.DataDir) == "" {
		return nil, fmt.Errorf("data dir is required")
	}
	if cfg.StartupMode == "" {
		cfg.StartupMode = StartupModeLauncher
	}
	launcherPort := DefaultLauncherPort
	if cfg.LauncherPortSet {
		launcherPort = cfg.LauncherPort
	} else if cfg.LauncherPort > 0 {
		launcherPort = cfg.LauncherPort
	}
	registryPort := launcherPort
	if registryPort <= 0 {
		registryPort = DefaultLauncherPort
	}

	reg, err := OpenRegistryWithLauncherPort(cfg.DataDir, cfg.BuiltinApps, cfg.LegacyWebConfigPath, registryPort)
	if err != nil {
		return nil, err
	}

	rt := &Runtime{
		cfg:         cfg,
		registry:    reg,
		instances:   make(map[string]*appInstance),
		launching:   make(map[string]chan struct{}),
		windowIndex: make(map[uint]*appInstance),
	}

	gatewayDomain := strings.Trim(strings.ToLower(strings.TrimSpace(cfg.HostGatewayDomain)), ".")
	rt.launcher = NewLauncherServer(reg, LauncherHooks{
		ShellName:            cfg.Name,
		GatewayDomain:        gatewayDomain,
		GetStates:            rt.launcherStates,
		GetPendingLink:       rt.getPendingLinkView,
		OnAppSaved:           rt.onAppSaved,
		OnDeleteApp:          rt.deleteApp,
		OnLaunchApp:          rt.LaunchApp,
		OnCloseApp:           rt.CloseApp,
		OnResetApp:           rt.ResetAppURL,
		OnClearApp:           rt.ClearAppCache,
		OnChoosePendingLink:  rt.ChoosePendingLink,
		OnDismissPendingLink: rt.DismissPendingLink,
	})
	if gatewayDomain != "" {
		gw := NewHostGateway(gatewayDomain)
		if err := gw.Start(0); err != nil {
			return nil, fmt.Errorf("start host gateway: %w", err)
		}
		rt.gateway = gw
		rt.launcher.AttachOrigin(gw.OriginFor("launcher"))
		gw.Register(gw.HostFor("launcher"), rt.launcher)
	} else {
		if err := rt.launcher.Start(launcherPort); err != nil {
			return nil, fmt.Errorf("start launcher server: %w", err)
		}
	}
	downloadsDir := filepath.Join(cfg.DataDir, "Downloads")
	if home, herr := os.UserHomeDir(); herr == nil && strings.TrimSpace(home) != "" {
		downloadsDir = filepath.Join(home, "Downloads")
	}
	rt.downloads = NewDownloadManager(downloadsDir, rt.gateway, notifyDownloadFinishedNative)

	rt.app = application.New(application.Options{
		Name:        cfg.Name,
		Description: cfg.Description,
		Assets: application.AssetOptions{
			Handler:        http.NotFoundHandler(),
			DisableLogging: true,
		},
		Mac: application.MacOptions{
			ActivationPolicy: application.ActivationPolicyRegular,
			ApplicationShouldTerminateAfterLastWindowClosed: false,
		},
		RawMessageHandler: rt.handleRawMessage,
		OnShutdown:        rt.shutdown,
	})

	rootMenu, appsMenu := rt.buildMenu()
	rt.rootMenu = rootMenu
	rt.appsMenu = appsMenu
	rt.app.Menu.Set(rootMenu)

	setNativeOpenURLHooks(reg.CanHandleDeepLink, rt.HandleOpenURL)
	rt.app.Event.OnApplicationEvent(events.Common.ApplicationLaunchedWithUrl, func(e *application.ApplicationEvent) {
		rt.HandleOpenURL(e.Context().URL())
	})
	rt.app.Event.OnApplicationEvent(events.Mac.ApplicationShouldHandleReopen, func(_ *application.ApplicationEvent) {
		rt.handleReopen()
	})
	rt.app.Event.OnApplicationEvent(events.Common.ApplicationStarted, func(_ *application.ApplicationEvent) {
		rt.onAppStarted()
	})

	return rt, nil
}

func (r *Runtime) Registry() *Registry {
	return r.registry
}

func (r *Runtime) LauncherURL() string {
	return r.launcher.URL()
}

func (r *Runtime) Run() error {
	return r.app.Run()
}

func (r *Runtime) onAppStarted() {
	if r.gateway != nil {
		gwPort := r.gateway.Port()
		gwDomain := r.gateway.Domain()
		application.InvokeSync(func() {
			configureWebViewHostProxy("127.0.0.1", gwPort, gwDomain)
		})
	}

	r.mu.Lock()
	r.started = true
	queued := append([]string(nil), r.cfg.InitialOpenURLs...)
	queued = append(queued, r.pendingDeepLinks...)
	r.pendingDeepLinks = nil
	r.mu.Unlock()

	openLauncher := r.cfg.InitialOpenLauncher || (r.cfg.StartupMode == StartupModeLauncher && r.cfg.InitialAppID == "")
	initialAppID := strings.TrimSpace(r.cfg.InitialAppID)
	if initialAppID == "" && !openLauncher && r.cfg.StartupMode == StartupModeDefaultApp {
		initialAppID = strings.TrimSpace(r.cfg.DefaultAppID)
	}

	if openLauncher {
		go r.OpenLauncher()
	} else if initialAppID != "" {
		go func() {
			if err := r.LaunchApp(initialAppID); err != nil {
				r.OpenLauncher()
			}
		}()
	} else {
		go r.OpenLauncher()
	}

	for _, raw := range queued {
		go r.HandleOpenURL(raw)
	}
}

func (r *Runtime) handleReopen() {
	r.mu.RLock()
	var focusWin *application.WebviewWindow
	if r.lastFocusedWin != nil {
		focusWin = r.lastFocusedWin
	} else {
		for _, inst := range r.instances {
			if inst.win != nil && !inst.closed.Load() {
				focusWin = inst.win
				break
			}
		}
	}
	launcherVisible := r.launcherWin != nil && r.launcherWin.IsVisible()
	r.mu.RUnlock()

	if focusWin != nil {
		application.InvokeAsync(func() {
			focusWin.Show()
			focusWin.Focus()
			layoutTrafficLights(focusWin.NativeWindow())
			activateAppNative()
		})
		return
	}
	if launcherVisible {
		go r.OpenLauncher()
		return
	}
	if r.cfg.StartupMode == StartupModeDefaultApp && r.cfg.DefaultAppID != "" {
		go func() {
			if err := r.LaunchApp(r.cfg.DefaultAppID); err != nil {
				r.OpenLauncher()
			}
		}()
		return
	}
	go r.OpenLauncher()
}

func (r *Runtime) handleRawMessage(win application.Window, message string, originInfo *application.OriginInfo) {
	if win == nil || originInfo == nil || !originInfo.IsMainFrame {
		return
	}
	winID := win.ID()

	r.mu.RLock()
	isLauncher := r.launcherWin != nil && winID == r.launcherWinID
	launcherWin := r.launcherWin
	inst := r.windowIndex[winID]
	r.mu.RUnlock()

	if isLauncher {
		if !isAllowedOrigin(originInfo.Origin, r.launcher.Origin()) {
			return
		}
		if strings.HasPrefix(message, "wails:") {
			return
		}
		var msg bridgeMessage
		if err := json.Unmarshal([]byte(message), &msg); err != nil {
			return
		}
		switch msg.Action {
		case "shell.startWindowDrag":
			application.InvokeAsync(func() {
				startWindowDragNative(launcherWin.NativeWindow())
			})
		case "shell.toggleMaximize":
			application.InvokeAsync(func() {
				launcherWin.Zoom()
			})
		}
		return
	}

	if inst == nil || inst.closed.Load() {
		return
	}
	if !isAllowedOrigin(originInfo.Origin, inst.proxy.Origin()) {
		return
	}
	inst.bridge.HandleRawMessageAsync(message)
}

func (r *Runtime) OpenLauncher() {
	r.mu.Lock()
	existing := r.launcherWin
	if existing == nil && r.launcherCreating {
		r.mu.Unlock()
		return
	}
	if existing == nil {
		r.launcherCreating = true
	}
	r.mu.Unlock()

	if existing != nil {
		application.InvokeAsync(func() {
			existing.Show()
			existing.Focus()
			layoutTrafficLights(existing.NativeWindow())
			activateAppNative()
		})
		r.notifyLauncherRefresh()
		return
	}

	win := r.app.Window.NewWithOptions(application.WebviewWindowOptions{
		Name:      "launcher",
		Title:     r.cfg.Name,
		Width:     920,
		Height:    640,
		MinWidth:  680,
		MinHeight: 480,
		URL:       "about:blank",
		Hidden:    true,
		Mac: application.MacWindow{
			TitleBar: application.MacTitleBarHidden,
		},
	})
	winID := win.ID()

	win.RegisterHook(events.Common.WindowClosing, func(e *application.WindowEvent) {
		e.Cancel()
		win.Hide()
	})
	win.OnWindowEvent(events.Common.WindowFocus, func(_ *application.WindowEvent) {
		r.mu.Lock()
		r.lastFocusedWin = win
		r.mu.Unlock()
	})
	win.OnWindowEvent(events.Mac.WebViewDidFinishNavigation, func(_ *application.WindowEvent) {
		r.mu.Lock()
		pendingURL := r.pendingImportURL
		r.pendingImportURL = ""
		r.mu.Unlock()
		if pendingURL != "" {
			win.ExecJS(fmt.Sprintf("window.__tshellLauncherPrefillImport?.(%s);", jsonLiteral(pendingURL)))
		}
		r.notifyLauncherRefresh()
	})

	r.mu.Lock()
	r.launcherWin = win
	r.launcherWinID = winID
	r.launcherCreating = false
	r.lastFocusedWin = win
	r.mu.Unlock()

	bootstrapJS := BuildLauncherBootstrapScript()
	application.InvokeSync(func() {
		configureNativeWindow(win.NativeWindow(), bootstrapJS, r.launcher.Origin(), "TShell:launcher", true)
	})
	win.SetURL(r.launcher.URL())
	win.Show()
	win.Focus()
	activateAppNative()
}

func (r *Runtime) LaunchApp(rawAppID string) error {
	_, err := r.launchOrFocusApp(rawAppID, "")
	return err
}

func (r *Runtime) launchOrFocusApp(rawAppID, navigateRel string) (*appInstance, error) {
	appID := strings.ToLower(strings.TrimSpace(rawAppID))
	manifest, ok := r.registry.Get(appID)
	if !ok {
		return nil, fmt.Errorf("app not found: %q", appID)
	}

	for {
		r.mu.Lock()
		if existing, exists := r.instances[appID]; exists && !existing.closed.Load() {
			r.mu.Unlock()
			application.InvokeAsync(func() {
				if navigateRel != "" {
					existing.win.SetURL(existing.proxy.Origin() + navigateRel)
				}
				existing.win.Show()
				existing.win.Focus()
				layoutTrafficLights(existing.win.NativeWindow())
				activateAppNative()
			})
			return existing, nil
		}
		if waitCh, busy := r.launching[appID]; busy {
			r.mu.Unlock()
			<-waitCh
			continue
		}
		waitCh := make(chan struct{})
		r.launching[appID] = waitCh
		r.mu.Unlock()

		defer func() {
			r.mu.Lock()
			delete(r.launching, appID)
			close(waitCh)
			r.mu.Unlock()
		}()
		break
	}

	manifest, ok = r.registry.Get(appID)
	if !ok {
		return nil, fmt.Errorf("app not found: %q", appID)
	}

	legacySecrets := ""
	if appID == r.cfg.DefaultAppID {
		legacySecrets = r.cfg.LegacySecretStorePath
	}
	store, err := OpenAppSecretStore(r.cfg.DataDir, appID, legacySecrets)
	if err != nil {
		return nil, err
	}

	effectivePort := manifest.Port
	if override, hasOverride := r.cfg.AppPortOverrides[appID]; hasOverride {
		effectivePort = override
	}
	initialURL := manifest.URL
	if overrideURL := strings.TrimSpace(r.cfg.AppURLOverrides[appID]); overrideURL != "" && manifest.EntryType == EntryTypeURL {
		if norm, nerr := NormalizeWebURL(overrideURL); nerr == nil {
			initialURL = norm
		}
	}

	connecting := manifest.EntryType == EntryTypeTailcat
	statusMsg := ""
	if connecting {
		statusMsg = "Opening encrypted Tailcat tunnel…"
	}

	inst := &appInstance{
		appID:    appID,
		manifest: manifest,
		store:    store,
	}

	proxy, err := NewAppProxy(AppProxyOptions{
		AppID:       appID,
		AppName:     manifest.Name,
		EntryType:   manifest.EntryType,
		InitialURL:  initialURL,
		DefaultURL:  manifest.DefaultURL,
		Tailcat:     manifest.Tailcat,
		CacheDir:    filepath.Join(r.cfg.DataDir, "apps", appID, "cache"),
		HasCustom:   manifest.DefaultURL != "" && initialURL != manifest.DefaultURL,
		Connecting:  connecting,
		StatusMsg:   statusMsg,
		LauncherURL: r.launcher.URL(),
		Callbacks: AppProxyCallbacks{
			OnSaveURL: func(rawURL string) (AppManifest, error) {
				saved, err := r.registry.UpdateURL(appID, rawURL)
				if err != nil {
					return AppManifest{}, err
				}
				r.mu.Lock()
				inst.manifest = saved
				r.mu.Unlock()
				go r.notifyLauncherRefresh()
				return saved, nil
			},
			OnResetURL: func() (AppManifest, error) {
				saved, err := r.registry.ResetURL(appID)
				if err != nil {
					return AppManifest{}, err
				}
				r.mu.Lock()
				inst.manifest = saved
				r.mu.Unlock()
				go r.notifyLauncherRefresh()
				return saved, nil
			},
			OnReconnect: func() error {
				go r.reconnectTailcatEntry(inst)
				return nil
			},
			OnOpenLauncher: func() {
				r.OpenLauncher()
			},
		},
	})
	if err != nil {
		return nil, err
	}
	if r.gateway != nil {
		proxy.AttachOrigin(r.gateway.OriginFor(appID))
		r.gateway.Register(r.gateway.HostFor(appID), proxy)
	} else {
		if err := proxy.Start(effectivePort); err != nil {
			proxy.Close()
			return nil, err
		}
	}
	inst.proxy = proxy

	shell := &windowShell{rt: r, app: r.app}
	bridge := NewAppBridge(AppBridgeOptions{
		AppID:       appID,
		Permissions: manifest.Permissions,
		Store:       store,
		Shell:       shell,
		OnHandlesChanged: func() {
			r.notifyLauncherRefresh()
		},
	})
	inst.bridge = bridge

	width := manifest.Width
	height := manifest.Height
	if width <= 0 {
		width = DefaultWindowWidth
	}
	if height <= 0 {
		height = DefaultWindowHeight
	}

	win := r.app.Window.NewWithOptions(application.WebviewWindowOptions{
		Name:      "app:" + appID,
		Title:     manifest.Name,
		Width:     width,
		Height:    height,
		MinWidth:  760,
		MinHeight: 520,
		URL:       "about:blank",
		Hidden:    true,
		Mac: application.MacWindow{
			TitleBar: application.MacTitleBarHidden,
		},
	})
	inst.win = win
	inst.winID = win.ID()
	shell.win = win

	bridge.SetEmitJS(func(script string) {
		if !inst.closed.Load() {
			win.ExecJS(script)
		}
	})

	win.OnWindowEvent(events.Common.WindowClosing, func(_ *application.WindowEvent) {
		go r.cleanupInstance(inst)
	})
	win.OnWindowEvent(events.Common.WindowFocus, func(_ *application.WindowEvent) {
		r.mu.Lock()
		r.lastFocusedWin = win
		r.mu.Unlock()
	})
	win.OnWindowEvent(events.Mac.WebViewDidStartProvisionalNavigation, func(_ *application.WindowEvent) {
		bridge.OnNavigationStarted()
	})
	win.OnWindowEvent(events.Common.WindowRuntimeReady, func(_ *application.WindowEvent) {
		bridge.OnPageReady()
	})
	win.OnWindowEvent(events.Mac.WebViewDidFinishNavigation, func(_ *application.WindowEvent) {
		bridge.OnPageReady()
	})
	win.OnWindowEvent(events.Mac.WindowDidEnterFullScreen, func(_ *application.WindowEvent) {
		bridge.EmitFullscreen(true)
	})
	win.OnWindowEvent(events.Mac.WindowDidExitFullScreen, func(_ *application.WindowEvent) {
		bridge.EmitFullscreen(false)
	})

	r.mu.Lock()
	r.instances[appID] = inst
	r.windowIndex[inst.winID] = inst
	r.lastFocusedWin = win
	r.mu.Unlock()

	bootstrapJS := BuildBootstrapScript(BootstrapOptions{
		AppID:          manifest.ID,
		AppName:        manifest.Name,
		Permissions:    manifest.Permissions,
		LegacyT3Bridge: manifest.LegacyT3Bridge,
		DragBarHeight:  42,
	})
	application.InvokeSync(func() {
		configureNativeWindow(win.NativeWindow(), bootstrapJS, proxy.Origin(), "TShell:app:"+appID, false)
	})
	startURL := proxy.URL()
	if navigateRel != "" {
		startURL = proxy.Origin() + navigateRel
	}
	win.SetURL(startURL)
	win.Show()
	win.Focus()
	activateAppNative()
	r.notifyLauncherRefresh()

	if manifest.EntryType == EntryTypeTailcat {
		go r.connectTailcatEntry(inst)
	}
	return inst, nil
}

func (r *Runtime) reconnectTailcatEntry(inst *appInstance) {
	if inst.closed.Load() {
		return
	}
	inst.entryTunnelMu.Lock()
	oldHandle := inst.entryTunnelHandle
	inst.entryTunnelHandle = ""
	inst.entryTunnelMu.Unlock()
	if oldHandle != "" {
		_ = mobile.Close(oldHandle)
	}
	inst.proxy.SetConnecting(true, "Reconnecting Tailcat tunnel…")
	r.notifyLauncherRefresh()
	r.connectTailcatEntry(inst)
}

func (r *Runtime) connectTailcatEntry(inst *appInstance) {
	r.mu.RLock()
	tc := inst.manifest.Tailcat
	r.mu.RUnlock()
	if tc == nil || inst.closed.Load() {
		return
	}

	identity, ok := inst.store.Get(entryIdentityKey)
	if !ok || strings.TrimSpace(identity) == "" {
		created, err := mobile.CreateIdentity()
		if err != nil {
			inst.proxy.SetLastError("Failed to create Tailcat identity: " + err.Error())
			inst.proxy.SetConnecting(false, "")
			r.notifyLauncherRefresh()
			return
		}
		if err := inst.store.Set(entryIdentityKey, created); err != nil {
			inst.proxy.SetLastError("Failed to persist Tailcat identity: " + err.Error())
			inst.proxy.SetConnecting(false, "")
			r.notifyLauncherRefresh()
			return
		}
		identity = created
	}

	encoded, err := mobile.Open(tc.Address, tc.RemotePort, identity)
	if err != nil {
		if !inst.closed.Load() {
			inst.proxy.SetLastError("Tailcat tunnel failed: " + err.Error())
			inst.proxy.SetConnecting(false, "")
			r.notifyLauncherRefresh()
		}
		return
	}
	handle, httpBaseURL, err := parseMobileOpenResult(encoded)
	if err != nil {
		if !inst.closed.Load() {
			inst.proxy.SetLastError(err.Error())
			inst.proxy.SetConnecting(false, "")
			r.notifyLauncherRefresh()
		}
		return
	}

	if inst.closed.Load() {
		_ = mobile.Close(handle)
		return
	}

	inst.entryTunnelMu.Lock()
	if inst.closed.Load() {
		inst.entryTunnelMu.Unlock()
		_ = mobile.Close(handle)
		return
	}
	oldHandle := inst.entryTunnelHandle
	inst.entryTunnelHandle = handle
	inst.entryTunnelMu.Unlock()
	if oldHandle != "" {
		_ = mobile.Close(oldHandle)
	}

	if err := inst.proxy.SetUpstream(httpBaseURL); err != nil {
		inst.proxy.SetLastError(err.Error())
		inst.proxy.SetConnecting(false, "")
		r.notifyLauncherRefresh()
		return
	}

	targetURL := inst.proxy.URL()
	if tc.Path != "" {
		targetURL = strings.TrimRight(inst.proxy.Origin(), "/") + tc.Path
	}
	if !inst.closed.Load() {
		inst.win.SetURL(targetURL)
	}
	r.notifyLauncherRefresh()
}

func (r *Runtime) CloseApp(rawAppID string) error {
	appID := strings.ToLower(strings.TrimSpace(rawAppID))
	r.mu.RLock()
	inst := r.instances[appID]
	r.mu.RUnlock()
	if inst == nil || inst.closed.Load() {
		return nil
	}
	inst.win.Close()
	go r.cleanupInstance(inst)
	return nil
}

func (r *Runtime) cleanupInstance(inst *appInstance) {
	if !inst.closed.CompareAndSwap(false, true) {
		return
	}
	r.mu.Lock()
	if r.instances[inst.appID] == inst {
		delete(r.instances, inst.appID)
	}
	delete(r.windowIndex, inst.winID)
	if r.lastFocusedWin == inst.win {
		r.lastFocusedWin = nil
	}
	r.mu.Unlock()

	inst.entryTunnelMu.Lock()
	handle := inst.entryTunnelHandle
	inst.entryTunnelHandle = ""
	inst.entryTunnelMu.Unlock()
	if handle != "" {
		_ = mobile.Close(handle)
	}
	if inst.bridge != nil {
		inst.bridge.CloseAllHandles()
	}
	if inst.proxy != nil {
		if r.gateway != nil {
			r.gateway.Unregister(r.gateway.HostFor(inst.appID))
		}
		inst.proxy.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = inst.proxy.Shutdown(ctx)
		cancel()
	}
	r.notifyLauncherRefresh()
}

func (r *Runtime) ResetAppURL(appID string) (AppManifest, error) {
	saved, err := r.registry.ResetURL(appID)
	if err != nil {
		return AppManifest{}, err
	}
	r.mu.RLock()
	inst := r.instances[saved.ID]
	r.mu.RUnlock()
	if inst != nil && !inst.closed.Load() {
		inst.proxy.UpdateManifest(saved)
		if saved.EntryType == EntryTypeURL {
			_ = inst.proxy.SetUpstream(saved.URL)
			inst.win.SetURL(inst.proxy.URL())
		}
	}
	r.notifyLauncherRefresh()
	return saved, nil
}

func (r *Runtime) ClearAppCache(appID string) error {
	target := strings.ToLower(strings.TrimSpace(appID))
	r.mu.RLock()
	inst := r.instances[target]
	r.mu.RUnlock()
	if inst != nil && !inst.closed.Load() {
		inst.proxy.ClearCache()
	}
	return RemoveCacheDir(filepath.Join(r.cfg.DataDir, "apps", target, "cache"))
}

func (r *Runtime) deleteApp(appID string) error {
	target := strings.ToLower(strings.TrimSpace(appID))
	if err := r.registry.Delete(target); err != nil {
		return err
	}
	_ = r.CloseApp(target)
	_ = RemoveCacheDir(filepath.Join(r.cfg.DataDir, "apps", target, "cache"))
	go r.rebuildAppsMenu()
	r.notifyLauncherRefresh()
	return nil
}

func (r *Runtime) onAppSaved(m AppManifest) {
	r.mu.RLock()
	inst := r.instances[m.ID]
	r.mu.RUnlock()
	if inst != nil && !inst.closed.Load() {
		prev := inst.manifest
		r.mu.Lock()
		inst.manifest = m
		r.mu.Unlock()
		inst.bridge.SetPermissions(m.Permissions)
		inst.proxy.UpdateManifest(m)
		if m.EntryType == EntryTypeURL && (prev.EntryType != EntryTypeURL || prev.URL != m.URL) {
			_ = inst.proxy.SetUpstream(m.URL)
		} else if m.EntryType == EntryTypeTailcat && (prev.EntryType != EntryTypeTailcat || prev.Tailcat == nil || m.Tailcat == nil || *prev.Tailcat != *m.Tailcat) {
			go r.reconnectTailcatEntry(inst)
		}
	}
	go r.rebuildAppsMenu()
	r.notifyLauncherRefresh()
}

func (r *Runtime) openActiveAppSettings() {
	win := r.activeWebviewWindow()
	if win == nil {
		r.OpenLauncher()
		return
	}
	r.mu.RLock()
	inst := r.windowIndex[win.ID()]
	r.mu.RUnlock()
	if inst == nil || inst.closed.Load() {
		r.OpenLauncher()
		return
	}
	win.SetURL(inst.proxy.Origin() + "/__shell/settings")
	win.Show()
	win.Focus()
	activateAppNative()
}

func (r *Runtime) HandleOpenURL(rawURL string) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return
	}
	r.mu.Lock()
	if !r.started {
		r.pendingDeepLinks = append(r.pendingDeepLinks, trimmed)
		r.mu.Unlock()
		return
	}
	r.mu.Unlock()

	res, ok := r.registry.ResolveDeepLink(trimmed)
	if !ok {
		return
	}
	switch res.Kind {
	case DeepLinkLauncher:
		r.OpenLauncher()
	case DeepLinkInstall:
		r.mu.Lock()
		win := r.launcherWin
		if res.ManifestURL != "" {
			r.pendingImportURL = res.ManifestURL
		}
		r.mu.Unlock()
		r.OpenLauncher()
		if win != nil && res.ManifestURL != "" {
			r.mu.Lock()
			r.pendingImportURL = ""
			r.mu.Unlock()
			win.ExecJS(fmt.Sprintf("window.__tshellLauncherPrefillImport?.(%s);", jsonLiteral(res.ManifestURL)))
		}
	case DeepLinkApp:
		_ = r.dispatchResolvedAppLink(res)
	case DeepLinkAmbiguous, DeepLinkNotFound:
		r.setPendingLink(res)
		r.OpenLauncher()
		r.notifyLauncherRefresh()
	}
}

func (r *Runtime) dispatchResolvedAppLink(res DeepLinkResolution) error {
	inst, err := r.launchOrFocusApp(res.TargetApp.ID, res.NavigateRel)
	if err != nil {
		return err
	}
	if inst != nil && !inst.closed.Load() && res.EmitURL != "" {
		inst.bridge.EmitOpenURL(res.EmitURL)
	}
	return nil
}

func candidateTargetSummary(m AppManifest) string {
	if m.EntryType == EntryTypeTailcat && m.Tailcat != nil {
		return fmt.Sprintf("Tailcat · :%d", m.Tailcat.RemotePort)
	}
	return m.URL
}

func (r *Runtime) setPendingLink(res DeepLinkResolution) {
	candidates := make([]LauncherLinkCandidate, 0, len(res.Candidates))
	for _, c := range res.Candidates {
		candidates = append(candidates, LauncherLinkCandidate{
			ID:     c.ID,
			Name:   c.Name,
			Icon:   c.Icon,
			Accent: c.Accent,
			Target: candidateTargetSummary(c),
		})
	}
	pending := &pendingDeepLink{
		view: LauncherPendingLinkView{
			ID:         fmt.Sprintf("pl-%d", time.Now().UnixNano()),
			Kind:       res.Kind,
			Action:     res.Action,
			Error:      res.Error,
			Candidates: candidates,
		},
		rawURL: res.RawURL,
	}
	r.mu.Lock()
	r.pendingLink = pending
	r.mu.Unlock()
}

func (r *Runtime) getPendingLinkView() *LauncherPendingLinkView {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.pendingLink == nil {
		return nil
	}
	view := r.pendingLink.view
	if len(view.Candidates) > 0 {
		copied := make([]LauncherLinkCandidate, len(view.Candidates))
		copy(copied, view.Candidates)
		view.Candidates = copied
	}
	return &view
}

func (r *Runtime) ChoosePendingLink(promptID, appID string) error {
	targetID := strings.ToLower(strings.TrimSpace(appID))
	r.mu.Lock()
	if r.pendingLink == nil || r.pendingLink.view.ID != strings.TrimSpace(promptID) {
		r.mu.Unlock()
		return fmt.Errorf("pending link has expired")
	}
	allowed := false
	for _, c := range r.pendingLink.view.Candidates {
		if c.ID == targetID {
			allowed = true
			break
		}
	}
	if !allowed {
		r.mu.Unlock()
		return fmt.Errorf("mini-app %q is not a candidate for this link", targetID)
	}
	rawURL := r.pendingLink.rawURL
	r.pendingLink = nil
	r.mu.Unlock()

	res, err := r.registry.ResolveDeepLinkForApp(rawURL, targetID)
	if err != nil {
		r.notifyLauncherRefresh()
		return err
	}
	r.notifyLauncherRefresh()
	return r.dispatchResolvedAppLink(res)
}

func (r *Runtime) DismissPendingLink(promptID string) {
	r.mu.Lock()
	if r.pendingLink != nil && (promptID == "" || r.pendingLink.view.ID == strings.TrimSpace(promptID)) {
		r.pendingLink = nil
	}
	r.mu.Unlock()
	r.notifyLauncherRefresh()
}

func (r *Runtime) launcherStates() []LauncherAppState {
	apps := r.registry.List()
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]LauncherAppState, len(apps))
	for i, m := range apps {
		st := LauncherAppState{Manifest: m}
		if inst, ok := r.instances[m.ID]; ok && !inst.closed.Load() {
			st.Running = true
			st.Origin = inst.proxy.Origin()
			st.TunnelCount = inst.tunnelCount()
			st.Connecting = inst.proxy.IsConnecting()
			st.LastError = inst.proxy.LastError()
		}
		out[i] = st
	}
	return out
}

func (r *Runtime) notifyLauncherRefresh() {
	r.mu.RLock()
	win := r.launcherWin
	r.mu.RUnlock()
	if win != nil {
		win.ExecJS("window.__tshellLauncherRefresh?.();")
	}
}

func (r *Runtime) shutdown() {
	r.mu.Lock()
	list := make([]*appInstance, 0, len(r.instances))
	for _, inst := range r.instances {
		list = append(list, inst)
	}
	clear(r.instances)
	clear(r.windowIndex)
	r.mu.Unlock()

	for _, inst := range list {
		inst.closed.Store(true)
		if inst.proxy != nil {
			if r.gateway != nil {
				r.gateway.Unregister(r.gateway.HostFor(inst.appID))
			}
			inst.proxy.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = inst.proxy.Shutdown(ctx)
			cancel()
		}
		inst.entryTunnelMu.Lock()
		inst.entryTunnelHandle = ""
		inst.entryTunnelMu.Unlock()
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	_ = r.launcher.Shutdown(ctx)
	if r.gateway != nil {
		_ = r.gateway.Shutdown(ctx)
	}
	cancel()

	if r.downloads != nil {
		r.downloads.Close()
	}
	mobile.CloseAll()
}

func parseMobileOpenResult(encoded string) (handle string, httpBaseURL string, err error) {
	var result struct {
		Handle      string `json:"handle"`
		HTTPBaseURL string `json:"httpBaseUrl"`
	}
	if err := json.Unmarshal([]byte(encoded), &result); err != nil || result.Handle == "" || result.HTTPBaseURL == "" {
		return "", "", fmt.Errorf("invalid tailcat open response")
	}
	return result.Handle, result.HTTPBaseURL, nil
}

func DefaultDataDir(homeDir, appName string) string {
	folder := strings.ReplaceAll(strings.TrimSpace(appName), " ", "")
	if folder == "" {
		folder = "TShell"
	}
	return filepath.Join(homeDir, "Library", "Application Support", folder)
}
