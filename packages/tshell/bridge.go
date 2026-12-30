package tshell

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"

	"github.com/t3tools/t3-tailcat/mobile"
	"github.com/tailscale/tailcat"
)

type PickFolderOptions struct {
	DefaultPath string `json:"defaultPath"`
	Title       string `json:"title"`
}

type ShellActions interface {
	OpenExternal(url string) bool
	PickFolder(opts PickFolderOptions) (string, bool)
	Download(opts DownloadOptions) (DownloadResult, error)
	StartWindowDrag()
	ToggleMaximize()
	IsFullscreen() bool
	ShowAndActivate()
	OpenLauncher()
}

type TailcatDialer interface {
	CreateIdentity() (string, error)
	Open(address string, remotePort int, identity string) (handle string, httpBaseURL string, err error)
	Close(handle string) error
	Path(handle string) (map[string]any, error)
}

type defaultTailcatDialer struct{}

func (defaultTailcatDialer) CreateIdentity() (string, error) {
	return mobile.CreateIdentity()
}

func (defaultTailcatDialer) Open(address string, remotePort int, identity string) (string, string, error) {
	encoded, err := mobile.Open(address, remotePort, identity)
	if err != nil {
		return "", "", err
	}
	var result struct {
		Handle      string `json:"handle"`
		HTTPBaseURL string `json:"httpBaseUrl"`
	}
	if err := json.Unmarshal([]byte(encoded), &result); err != nil {
		return "", "", errors.New("invalid tailcat open response")
	}
	return result.Handle, result.HTTPBaseURL, nil
}

func (defaultTailcatDialer) Close(handle string) error {
	return mobile.Close(handle)
}

func (defaultTailcatDialer) Path(handle string) (map[string]any, error) {
	encoded, err := mobile.Path(handle)
	if err != nil {
		return nil, err
	}
	var result map[string]any
	if err := json.Unmarshal([]byte(encoded), &result); err != nil {
		return nil, errors.New("invalid tailcat path response")
	}
	return result, nil
}

type bridgeMessage struct {
	ID     *int64          `json:"id"`
	Action string          `json:"action"`
	Params json.RawMessage `json:"params"`
}

type AppBridgeOptions struct {
	AppID            string
	Permissions      []Permission
	Store            *SecretStore
	Shell            ShellActions
	Dialer           TailcatDialer
	EmitJS           func(script string)
	OnHandlesChanged func()
}

type AppBridge struct {
	appID            string
	store            *SecretStore
	shell            ShellActions
	dialer           TailcatDialer
	onHandlesChanged func()

	emitMu sync.RWMutex
	emitJS func(script string)

	permMu sync.RWMutex
	perms  map[Permission]bool

	mu              sync.Mutex
	handles         map[string]bool
	pageLoaded      bool
	pendingOpenURLs []string
}

func NewAppBridge(opts AppBridgeOptions) *AppBridge {
	dialer := opts.Dialer
	if dialer == nil {
		dialer = defaultTailcatDialer{}
	}
	permMap := make(map[Permission]bool, len(opts.Permissions))
	for _, p := range opts.Permissions {
		permMap[p] = true
	}
	return &AppBridge{
		appID:            opts.AppID,
		store:            opts.Store,
		shell:            opts.Shell,
		dialer:           dialer,
		emitJS:           opts.EmitJS,
		onHandlesChanged: opts.OnHandlesChanged,
		perms:            permMap,
		handles:          make(map[string]bool),
	}
}

func (b *AppBridge) SetEmitJS(fn func(script string)) {
	b.emitMu.Lock()
	b.emitJS = fn
	b.emitMu.Unlock()
}

func (b *AppBridge) SetPermissions(perms []Permission) {
	next := make(map[Permission]bool, len(perms))
	for _, p := range perms {
		next[p] = true
	}
	b.permMu.Lock()
	b.perms = next
	b.permMu.Unlock()
}

func (b *AppBridge) hasPermission(p Permission) bool {
	b.permMu.RLock()
	ok := b.perms[p]
	b.permMu.RUnlock()
	return ok
}

func (b *AppBridge) HandleCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.handles)
}

func (b *AppBridge) runJS(script string) {
	b.emitMu.RLock()
	fn := b.emitJS
	b.emitMu.RUnlock()
	if fn != nil {
		fn(script)
	}
}

func (b *AppBridge) notifyHandlesChanged() {
	if b.onHandlesChanged != nil {
		b.onHandlesChanged()
	}
}

func isAllowedExternalURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	return scheme == "http" || scheme == "https" || scheme == "mailto"
}

func isAllowedOrigin(originURL, appOrigin string) bool {
	return sameOrigin(originURL, appOrigin)
}

func DescribeTailcatAddress(address string) (any, error) {
	if len(address) > 16384 || !strings.HasPrefix(address, "tc") {
		return nil, errors.New("invalid tailcat address")
	}
	ci, err := tailcat.ParseAddr(tailcat.Addr(address))
	if err != nil {
		return nil, errors.New("invalid tailcat address")
	}
	if len(ci.Region) > 0 && ci.Region[0] != nil {
		region := ci.Region[0]
		for _, node := range region.Nodes {
			if node != nil && strings.TrimSpace(node.HostName) != "" {
				return strings.TrimSpace(node.HostName), nil
			}
		}
		if code := strings.TrimSpace(region.RegionCode); code != "" {
			return code, nil
		}
		if name := strings.TrimSpace(region.RegionName); name != "" {
			return name, nil
		}
	}
	if ci.RegionID > 0 {
		return fmt.Sprintf("DERP #%d", ci.RegionID), nil
	}
	return nil, nil
}

func (b *AppBridge) handleRawMessage(raw string, async bool) {
	if strings.HasPrefix(raw, "wails:") {
		return
	}
	var msg bridgeMessage
	if err := json.Unmarshal([]byte(raw), &msg); err != nil || msg.Action == "" {
		return
	}

	switch msg.Action {
	case "shell.startWindowDrag":
		if b.hasPermission(PermShellWindow) && b.shell != nil {
			b.shell.StartWindowDrag()
		}
		return
	case "shell.toggleMaximize":
		if b.hasPermission(PermShellWindow) && b.shell != nil {
			b.shell.ToggleMaximize()
		}
		return
	}

	if msg.ID == nil {
		return
	}
	if async {
		paramsCopy := append(json.RawMessage(nil), msg.Params...)
		go b.dispatchRequest(*msg.ID, msg.Action, paramsCopy)
		return
	}
	b.dispatchRequest(*msg.ID, msg.Action, msg.Params)
}

func (b *AppBridge) HandleRawMessage(raw string) {
	b.handleRawMessage(raw, false)
}

func (b *AppBridge) HandleRawMessageAsync(raw string) {
	b.handleRawMessage(raw, true)
}

func (b *AppBridge) dispatchRequest(id int64, action string, params json.RawMessage) {
	result, err := b.dispatch(action, params)
	if err != nil {
		b.rejectJS(id, err.Error())
		return
	}
	b.resolveJS(id, result)
}

func (b *AppBridge) dispatch(action string, rawParams json.RawMessage) (any, error) {
	switch action {
	case "tailcat.createIdentity":
		if !b.hasPermission(PermTailcat) {
			return nil, errors.New("permission denied: tailcat")
		}
		return b.dialer.CreateIdentity()

	case "tailcat.open":
		if !b.hasPermission(PermTailcat) {
			return nil, errors.New("permission denied: tailcat")
		}
		var params struct {
			Address    string `json:"address"`
			RemotePort int    `json:"remotePort"`
			Identity   string `json:"identity"`
		}
		if err := json.Unmarshal(rawParams, &params); err != nil {
			return nil, errors.New("invalid tailcat.open params")
		}
		handle, httpBaseURL, err := b.dialer.Open(params.Address, params.RemotePort, params.Identity)
		if err != nil {
			return nil, err
		}
		b.mu.Lock()
		b.handles[handle] = true
		b.mu.Unlock()
		b.notifyHandlesChanged()
		return map[string]string{
			"handle":      handle,
			"httpBaseUrl": httpBaseURL,
		}, nil

	case "tailcat.close":
		if !b.hasPermission(PermTailcat) {
			return nil, errors.New("permission denied: tailcat")
		}
		var params struct {
			Handle string `json:"handle"`
		}
		if err := json.Unmarshal(rawParams, &params); err != nil {
			return nil, errors.New("invalid tailcat.close params")
		}
		b.mu.Lock()
		owned := b.handles[params.Handle]
		b.mu.Unlock()
		if !owned {
			return nil, errors.New("tailcat handle not owned by app")
		}
		err := b.dialer.Close(params.Handle)
		b.mu.Lock()
		delete(b.handles, params.Handle)
		b.mu.Unlock()
		b.notifyHandlesChanged()
		if err != nil {
			return nil, err
		}
		return true, nil

	case "tailcat.isHandleOpen":
		if !b.hasPermission(PermTailcat) {
			return nil, errors.New("permission denied: tailcat")
		}
		var params struct {
			Handle string `json:"handle"`
		}
		if err := json.Unmarshal(rawParams, &params); err != nil {
			return nil, errors.New("invalid tailcat.isHandleOpen params")
		}
		b.mu.Lock()
		open := b.handles[params.Handle]
		b.mu.Unlock()
		return open, nil

	case "tailcat.path":
		if !b.hasPermission(PermTailcat) {
			return nil, errors.New("permission denied: tailcat")
		}
		var params struct {
			Handle string `json:"handle"`
		}
		if err := json.Unmarshal(rawParams, &params); err != nil {
			return nil, errors.New("invalid tailcat.path params")
		}
		b.mu.Lock()
		owned := b.handles[params.Handle]
		b.mu.Unlock()
		if !owned {
			return nil, errors.New("tailcat handle not owned by app")
		}
		return b.dialer.Path(params.Handle)

	case "tailcat.closeAll":
		if !b.hasPermission(PermTailcat) {
			return nil, errors.New("permission denied: tailcat")
		}
		b.CloseAllHandles()
		return true, nil

	case "tailcat.describeAddress":
		if !b.hasPermission(PermTailcat) {
			return nil, errors.New("permission denied: tailcat")
		}
		var params struct {
			Address string `json:"address"`
		}
		if err := json.Unmarshal(rawParams, &params); err != nil {
			return nil, errors.New("invalid tailcat.describeAddress params")
		}
		return DescribeTailcatAddress(params.Address)

	case "secrets.get":
		if !b.hasPermission(PermSecrets) {
			return nil, errors.New("permission denied: secrets")
		}
		var params struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(rawParams, &params); err != nil || params.Key == "" {
			return nil, errors.New("invalid secrets.get params")
		}
		val, ok := b.store.Get(params.Key)
		if !ok {
			return nil, nil
		}
		return val, nil

	case "secrets.set":
		if !b.hasPermission(PermSecrets) {
			return nil, errors.New("permission denied: secrets")
		}
		var params struct {
			Key   string `json:"key"`
			Value string `json:"value"`
		}
		if err := json.Unmarshal(rawParams, &params); err != nil || params.Key == "" {
			return nil, errors.New("invalid secrets.set params")
		}
		if err := b.store.Set(params.Key, params.Value); err != nil {
			return nil, err
		}
		return true, nil

	case "secrets.delete":
		if !b.hasPermission(PermSecrets) {
			return nil, errors.New("permission denied: secrets")
		}
		var params struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(rawParams, &params); err != nil || params.Key == "" {
			return nil, errors.New("invalid secrets.delete params")
		}
		if err := b.store.Delete(params.Key); err != nil {
			return nil, err
		}
		return true, nil

	case "shell.openExternal":
		if !b.hasPermission(PermShellOpenExternal) {
			return nil, errors.New("permission denied: shell.openExternal")
		}
		var params struct {
			URL string `json:"url"`
		}
		if err := json.Unmarshal(rawParams, &params); err != nil || !isAllowedExternalURL(params.URL) {
			return false, nil
		}
		if b.shell == nil {
			return false, nil
		}
		return b.shell.OpenExternal(strings.TrimSpace(params.URL)), nil

	case "shell.pickFolder":
		if !b.hasPermission(PermShellPickFolder) {
			return nil, errors.New("permission denied: shell.pickFolder")
		}
		var opts PickFolderOptions
		if len(rawParams) > 0 && string(rawParams) != "null" {
			if err := json.Unmarshal(rawParams, &opts); err != nil {
				return nil, errors.New("invalid shell.pickFolder params")
			}
		}
		if b.shell == nil {
			return nil, nil
		}
		path, ok := b.shell.PickFolder(opts)
		if !ok {
			return nil, nil
		}
		return path, nil

	case "shell.openLauncher":
		if b.shell != nil {
			b.shell.OpenLauncher()
		}
		return true, nil

	case "shell.download":
		if !b.hasPermission(PermShellWindow) && !b.hasPermission(PermShellOpenExternal) {
			return nil, errors.New("permission denied: shell.download")
		}
		var opts DownloadOptions
		if err := json.Unmarshal(rawParams, &opts); err != nil {
			return nil, errors.New("invalid shell.download params")
		}
		if b.shell == nil {
			return nil, errors.New("download unavailable")
		}
		return b.shell.Download(opts)

	default:
		return nil, fmt.Errorf("unknown method: %s", action)
	}
}

func (b *AppBridge) EmitOpenURL(raw string) {
	if !b.hasPermission(PermShellOpenURL) {
		return
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return
	}
	if b.shell != nil {
		b.shell.ShowAndActivate()
	}
	b.mu.Lock()
	if !b.pageLoaded {
		b.pendingOpenURLs = append(b.pendingOpenURLs, trimmed)
		b.mu.Unlock()
		return
	}
	b.mu.Unlock()
	b.callEvent("emitOpenUrl", trimmed)
}

func (b *AppBridge) OnNavigationStarted() {
	b.mu.Lock()
	b.pageLoaded = false
	b.mu.Unlock()
}

func (b *AppBridge) OnPageReady() {
	b.mu.Lock()
	b.pageLoaded = true
	queued := b.pendingOpenURLs
	b.pendingOpenURLs = nil
	b.mu.Unlock()

	if b.shell != nil {
		b.EmitFullscreen(b.shell.IsFullscreen())
	}
	for _, raw := range queued {
		b.callEvent("emitOpenUrl", raw)
	}
}

func (b *AppBridge) EmitFullscreen(fullscreen bool) {
	b.callEvent("emitFullscreen", fullscreen)
}

func (b *AppBridge) CloseAllHandles() {
	b.mu.Lock()
	if len(b.handles) == 0 {
		b.mu.Unlock()
		return
	}
	snapshot := make([]string, 0, len(b.handles))
	for h := range b.handles {
		snapshot = append(snapshot, h)
	}
	clear(b.handles)
	b.mu.Unlock()

	// Close only handles owned by this app so sibling mini-app tunnels stay alive.
	for _, h := range snapshot {
		_ = b.dialer.Close(h)
	}
	b.notifyHandlesChanged()
	b.callEvent("emitHandlesClosed", snapshot)
}

func (b *AppBridge) resolveJS(id int64, value any) {
	b.runJS(fmt.Sprintf("window.__tshellInternal?.resolve(%d, %s);", id, jsonLiteral(value)))
}

func (b *AppBridge) rejectJS(id int64, message string) {
	b.runJS(fmt.Sprintf("window.__tshellInternal?.reject(%d, %s);", id, jsonLiteral(message)))
}

func (b *AppBridge) callEvent(method string, payload any) {
	b.runJS(fmt.Sprintf("window.__tshellInternal?.%s(%s);", method, jsonLiteral(payload)))
}

func jsonLiteral(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return "null"
	}
	return string(encoded)
}
