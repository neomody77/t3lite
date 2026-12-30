package tshell

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed fallback.html
var fallbackHTML []byte

const (
	cookiePrefixBase         = "__tshell_"
	htmlRevalidateInterval   = 10 * time.Second
	staticRevalidateInterval = 30 * time.Second
	revalidateTimeout        = 15 * time.Second
	maxPrewarmAssets         = 8
)

type cacheTier int

const (
	cacheTierNone cacheTier = iota
	cacheTierImmutable
	cacheTierRevalidateStatic
	cacheTierHTML
)

type cacheReqMeta struct {
	key            string
	tier           cacheTier
	requestURI     string
	acceptEncoding string
	targetOrigin   string
	cacheScope     string
}

type cacheReqCtxKey struct{}

var htmlAssetAttrPattern = regexp.MustCompile(`(?i)(?:src|href)\s*=\s*["'](/assets/[^"'?#]+(?:\?[^"'#]*)?)["']`)

type AppProxyCallbacks struct {
	OnSaveURL      func(rawURL string) (AppManifest, error)
	OnResetURL     func() (AppManifest, error)
	OnReconnect    func() error
	OnOpenLauncher func()
}

type AppProxyOptions struct {
	AppID       string
	AppName     string
	EntryType   EntryType
	InitialURL  string
	DefaultURL  string
	Tailcat     *TailcatEntry
	CacheDir    string
	CacheScope  string
	HasCustom   bool
	Connecting  bool
	StatusMsg   string
	LauncherURL string
	Callbacks   AppProxyCallbacks
}

type AppProxy struct {
	mu           sync.RWMutex
	appID        string
	appName      string
	entryType    EntryType
	target       *url.URL
	defaultURL   string
	tailcat      *TailcatEntry
	cacheScope   string
	hasCustom    bool
	connecting   bool
	statusMsg    string
	lastErr      string
	launcherURL  string
	callbacks    AppProxyCallbacks
	localOrigin  string
	cache        *persistentCache
	transport    *http.Transport
	rp           *httputil.ReverseProxy
	server       *http.Server
	listener     net.Listener
	bgCtx        context.Context
	bgCancel     context.CancelFunc
	revalMu      sync.Mutex
	revalidating map[string]bool
}

func isLoopbackHost(host string) bool {
	h := strings.TrimSpace(strings.ToLower(host))
	if h == "" {
		return false
	}
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

const (
	smartProxyDirectTTL = 5 * time.Minute
	smartProxyFallbackTTL = 30 * time.Second
)

type smartProxyCacheEntry struct {
	direct    bool
	expiresAt time.Time
}

type smartProxyResolver struct {
	baseProxy func(*http.Request) (*url.URL, error)
	probe     func(scheme, dialAddr, serverName string) bool
	now       func() time.Time
	cache     sync.Map
}

func newSmartProxyResolver() *smartProxyResolver {
	return &smartProxyResolver{
		baseProxy: http.ProxyFromEnvironment,
		probe:     defaultDirectReachabilityProbe,
		now:       time.Now,
	}
}

func defaultDirectReachabilityProbe(scheme, dialAddr, serverName string) bool {
	switch scheme {
	case "https", "wss":
		conn, err := tls.DialWithDialer(
			&net.Dialer{Timeout: 600 * time.Millisecond},
			"tcp",
			dialAddr,
			&tls.Config{
				ServerName:         serverName,
				InsecureSkipVerify: false,
				MinVersion:         tls.VersionTLS12,
			},
		)
		if err != nil {
			return false
		}
		_ = conn.Close()
		return true
	case "http", "ws":
		conn, err := net.DialTimeout("tcp", dialAddr, 400*time.Millisecond)
		if err != nil {
			return false
		}
		_ = conn.Close()
		return true
	default:
		return false
	}
}

func (r *smartProxyResolver) ResolveRequest(req *http.Request) (*url.URL, error) {
	if req == nil || req.URL == nil || isLoopbackHost(req.URL.Hostname()) {
		return nil, nil
	}
	proxyURL, err := r.baseProxy(req)
	if err != nil || proxyURL == nil {
		return proxyURL, err
	}
	scheme := strings.ToLower(strings.TrimSpace(req.URL.Scheme))
	host := strings.ToLower(strings.TrimSpace(req.URL.Hostname()))
	port := req.URL.Port()
	if port == "" {
		port = defaultPortForScheme(scheme)
	}
	if host == "" || port == "" {
		return proxyURL, nil
	}
	dialAddr := net.JoinHostPort(host, port)
	serverName := ""
	if net.ParseIP(host) == nil {
		serverName = host
	}
	key := scheme + "://" + dialAddr + "|" + serverName + "|" + proxyURL.String()
	now := r.now()
	if cached, ok := r.cache.Load(key); ok {
		entry := cached.(smartProxyCacheEntry)
		if now.Before(entry.expiresAt) {
			if entry.direct {
				return nil, nil
			}
			return proxyURL, nil
		}
	}
	direct := r.probe(scheme, dialAddr, serverName)
	ttl := smartProxyFallbackTTL
	if direct {
		ttl = smartProxyDirectTTL
	}
	r.cache.Store(key, smartProxyCacheEntry{direct: direct, expiresAt: now.Add(ttl)})
	if direct {
		return nil, nil
	}
	return proxyURL, nil
}

var defaultSmartProxyResolver = newSmartProxyResolver()

func newSmartTransport() *http.Transport {
	return &http.Transport{
		Proxy: defaultSmartProxyResolver.ResolveRequest,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          64,
		MaxIdleConnsPerHost:   32,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
}

func listenLoopback(port int) (net.Listener, error) {
	if port > 0 {
		listener, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
		if err == nil {
			return listener, nil
		}
	}
	return net.Listen("tcp4", "127.0.0.1:0")
}

func cookiePrefix(appID string) string {
	return cookiePrefixBase + appID + "__"
}

func rewriteSetCookieForApp(raw, appID string) string {
	parts := strings.Split(raw, ";")
	out := make([]string, 0, len(parts))
	isHTTPOnly := false
	strippedSecure := false
	for i, part := range parts {
		trimmed := strings.TrimSpace(part)
		if i == 0 {
			out = append(out, trimmed)
			continue
		}
		lower := strings.ToLower(trimmed)
		if lower == "httponly" {
			isHTTPOnly = true
			out = append(out, trimmed)
			continue
		}
		if lower == "secure" {
			strippedSecure = true
			continue
		}
		if strings.HasPrefix(lower, "domain=") {
			continue
		}
		if lower == "samesite=none" {
			out = append(out, "SameSite=Lax")
			continue
		}
		out = append(out, trimmed)
	}
	if strippedSecure {
		for i := 1; i < len(out); i++ {
			if strings.EqualFold(out[i], "SameSite=None") {
				out[i] = "SameSite=Lax"
			}
		}
	}
	if isHTTPOnly && appID != "" && len(out) > 0 {
		if eq := strings.IndexByte(out[0], '='); eq > 0 {
			name := out[0][:eq]
			prefix := cookiePrefix(appID)
			if !strings.HasPrefix(name, prefix) {
				out[0] = prefix + out[0]
			}
		}
	}
	return strings.Join(out, "; ")
}

func filterCookiesForApp(rawHeader, appID string) string {
	if strings.TrimSpace(rawHeader) == "" {
		return ""
	}
	myPrefix := cookiePrefix(appID)
	parts := strings.Split(rawHeader, ";")
	kept := make([]string, 0, len(parts))
	for _, part := range parts {
		trimmed := strings.TrimSpace(part)
		if trimmed == "" {
			continue
		}
		eq := strings.IndexByte(trimmed, '=')
		if eq <= 0 {
			kept = append(kept, trimmed)
			continue
		}
		name := trimmed[:eq]
		val := trimmed[eq+1:]
		if strings.HasPrefix(name, cookiePrefixBase) {
			if appID == "" || !strings.HasPrefix(name, myPrefix) {
				continue
			}
			kept = append(kept, strings.TrimPrefix(name, myPrefix)+"="+val)
			continue
		}
		kept = append(kept, trimmed)
	}
	return strings.Join(kept, "; ")
}

func NewAppProxy(opts AppProxyOptions) (*AppProxy, error) {
	entryType := opts.EntryType
	if entryType == "" {
		entryType = EntryTypeURL
	}
	var targetURL *url.URL
	if strings.TrimSpace(opts.InitialURL) != "" {
		normalizedInitial, err := NormalizeWebURL(opts.InitialURL)
		if err != nil {
			return nil, err
		}
		parsed, err := url.Parse(normalizedInitial)
		if err != nil {
			return nil, err
		}
		targetURL = parsed
	}
	defaultURL := ""
	if strings.TrimSpace(opts.DefaultURL) != "" {
		normalizedDefault, err := NormalizeWebURL(opts.DefaultURL)
		if err != nil {
			return nil, err
		}
		defaultURL = normalizedDefault
	}
	var tcCopy *TailcatEntry
	if opts.Tailcat != nil {
		c := *opts.Tailcat
		tcCopy = &c
	}

	transport := newSmartTransport()
	bgCtx, bgCancel := context.WithCancel(context.Background())
	p := &AppProxy{
		appID:        opts.AppID,
		appName:      opts.AppName,
		entryType:    entryType,
		target:       targetURL,
		defaultURL:   defaultURL,
		tailcat:      tcCopy,
		cacheScope:   strings.TrimSpace(opts.CacheScope),
		hasCustom:    opts.HasCustom,
		connecting:   opts.Connecting,
		statusMsg:    opts.StatusMsg,
		launcherURL:  opts.LauncherURL,
		callbacks:    opts.Callbacks,
		cache:        newPersistentCache(opts.CacheDir, maxMemoryCacheBytes, maxDiskCacheBytes, maxCacheEntryBytes),
		transport:    transport,
		bgCtx:        bgCtx,
		bgCancel:     bgCancel,
		revalidating: make(map[string]bool),
	}

	p.rp = &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(pr *httputil.ProxyRequest) {
			target := p.currentTarget()
			if target == nil {
				return
			}
			targetOrigin := originOf(target)
			localOrigin := p.Origin()
			pr.SetURL(target)
			pr.Out.Host = target.Host

			if origin := pr.In.Header.Get("Origin"); origin != "" && sameOrigin(origin, localOrigin) {
				pr.Out.Header.Set("Origin", targetOrigin)
			}
			if ref := pr.In.Header.Get("Referer"); ref != "" {
				if rewritten, ok := rewritePrefixOrigin(ref, localOrigin, targetOrigin); ok {
					pr.Out.Header.Set("Referer", rewritten)
				}
			}
			if rawCookie := pr.In.Header.Get("Cookie"); rawCookie != "" {
				filtered := filterCookiesForApp(rawCookie, p.appID)
				if filtered == "" {
					pr.Out.Header.Del("Cookie")
				} else {
					pr.Out.Header.Set("Cookie", filtered)
				}
			}
		},
		ModifyResponse: p.modifyResponse,
		ErrorHandler:   p.errorHandler,
	}

	return p, nil
}

func (p *AppProxy) Start(port int) error {
	listener, err := listenLoopback(port)
	if err != nil {
		return err
	}
	origin := "http://" + listener.Addr().String()
	p.mu.Lock()
	p.listener = listener
	p.localOrigin = origin
	p.server = &http.Server{Handler: p}
	p.mu.Unlock()

	go func() {
		_ = p.server.Serve(listener)
	}()
	return nil
}

func (p *AppProxy) AttachOrigin(origin string) {
	p.mu.Lock()
	p.localOrigin = strings.TrimRight(strings.TrimSpace(origin), "/")
	p.mu.Unlock()
}

func (p *AppProxy) URL() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.localOrigin + "/"
}

func (p *AppProxy) Origin() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.localOrigin
}

func (p *AppProxy) Close() {
	if p.bgCancel != nil {
		p.bgCancel()
	}
	if p.transport != nil {
		p.transport.CloseIdleConnections()
	}
}

func (p *AppProxy) Shutdown(ctx context.Context) error {
	if p.bgCancel != nil {
		p.bgCancel()
	}
	p.mu.RLock()
	srv := p.server
	p.mu.RUnlock()
	var err error
	if srv != nil {
		err = srv.Shutdown(ctx)
	}
	if p.transport != nil {
		p.transport.CloseIdleConnections()
	}
	return err
}

func (p *AppProxy) SetUpstream(rawURL string) error {
	normalized, err := NormalizeWebURL(rawURL)
	if err != nil {
		return err
	}
	parsed, err := url.Parse(normalized)
	if err != nil {
		return err
	}
	p.mu.Lock()
	prevEntryType := p.entryType
	prevScope := p.effectiveCacheScopeLocked()
	p.target = parsed
	p.connecting = false
	p.statusMsg = ""
	p.lastErr = ""
	nextScope := p.effectiveCacheScopeLocked()
	p.mu.Unlock()
	if prevEntryType != EntryTypeTailcat && prevScope != "" && nextScope != prevScope {
		p.cache.clear()
	}
	return nil
}

func (p *AppProxy) SetConnecting(connecting bool, statusMsg string) {
	p.mu.Lock()
	p.connecting = connecting
	p.statusMsg = statusMsg
	if connecting {
		p.lastErr = ""
	}
	p.mu.Unlock()
}

func (p *AppProxy) SetLastError(msg string) {
	p.mu.Lock()
	p.lastErr = msg
	p.mu.Unlock()
}

func (p *AppProxy) LastError() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.lastErr
}

func (p *AppProxy) IsConnecting() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.connecting
}

func (p *AppProxy) ClearCache() {
	p.cache.clear()
}

func (p *AppProxy) UpdateManifest(m AppManifest) {
	p.mu.Lock()
	prevScope := p.effectiveCacheScopeLocked()
	p.appName = m.Name
	p.entryType = m.EntryType
	p.defaultURL = m.DefaultURL
	if m.Tailcat != nil {
		c := *m.Tailcat
		p.tailcat = &c
	} else {
		p.tailcat = nil
	}
	p.hasCustom = m.DefaultURL != "" && m.URL != m.DefaultURL
	nextScope := p.effectiveCacheScopeLocked()
	p.mu.Unlock()
	if prevScope != "" && nextScope != "" && prevScope != nextScope {
		p.cache.clear()
	}
}

func computeCacheScope(entryType EntryType, tc *TailcatEntry, target *url.URL, override string) string {
	if trimmed := strings.TrimSpace(override); trimmed != "" {
		return trimmed
	}
	if entryType == EntryTypeTailcat && tc != nil && strings.TrimSpace(tc.Address) != "" {
		return "tailcat://" + strings.TrimSpace(tc.Address) + ":" + strconv.Itoa(tc.RemotePort)
	}
	if target != nil {
		return originOf(target)
	}
	return ""
}

func (p *AppProxy) effectiveCacheScopeLocked() string {
	return computeCacheScope(p.entryType, p.tailcat, p.target, p.cacheScope)
}

func (p *AppProxy) effectiveCacheScope() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.effectiveCacheScopeLocked()
}

func (p *AppProxy) currentTarget() *url.URL {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.target == nil {
		return nil
	}
	u := *p.target
	return &u
}

func (p *AppProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/__shell/health", "/__t3lite_mac/health":
		p.handleHealth(w, r)
		return
	case "/__shell/settings", "/__t3lite_mac/settings":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(fallbackHTML)
		}
		return
	case "/__shell/config", "/__t3lite_mac/config":
		p.handleConfig(w, r)
		return
	}

	p.mu.RLock()
	hasTarget := p.target != nil
	connecting := p.connecting
	p.mu.RUnlock()

	if !hasTarget {
		if isHTMLNavigationRequest(r) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			if connecting {
				w.WriteHeader(http.StatusOK)
			} else {
				w.WriteHeader(http.StatusServiceUnavailable)
			}
			_, _ = w.Write(fallbackHTML)
			return
		}
		if connecting {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "connecting"})
			return
		}
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "upstream unreachable"})
		return
	}

	if tier := classifyCacheTier(r); tier != cacheTierNone {
		p.mu.RLock()
		var targetURL *url.URL
		if p.target != nil {
			u := *p.target
			targetURL = &u
		}
		cacheScope := p.effectiveCacheScopeLocked()
		p.mu.RUnlock()

		acceptEnc := r.Header.Get("Accept-Encoding")
		key := buildAssetCacheKey(cacheScope, r.URL.RequestURI(), acceptEnc)
		meta := cacheReqMeta{
			key:            key,
			tier:           tier,
			requestURI:     r.URL.RequestURI(),
			acceptEncoding: acceptEnc,
			targetOrigin:   originOf(targetURL),
			cacheScope:     cacheScope,
		}
		if !requestBypassesCache(r, tier) {
			if entry, ok := p.cache.get(key); ok {
				if entry.contentType != "" {
					w.Header().Set("Content-Type", entry.contentType)
				}
				if entry.contentEncoding != "" {
					w.Header().Set("Content-Encoding", entry.contentEncoding)
				}
				if entry.etag != "" {
					w.Header().Set("ETag", entry.etag)
				}
				if entry.lastModified != "" {
					w.Header().Set("Last-Modified", entry.lastModified)
				}
				age := time.Since(time.UnixMilli(entry.updatedAt))
				switch tier {
				case cacheTierImmutable:
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
					w.Header().Set("X-TShell-Cache", "HIT")
				case cacheTierRevalidateStatic:
					w.Header().Set("Cache-Control", "no-cache")
					if age >= staticRevalidateInterval {
						w.Header().Set("X-TShell-Cache", "STALE")
						go p.revalidateInBackground(meta, entry)
					} else {
						w.Header().Set("X-TShell-Cache", "HIT")
					}
				case cacheTierHTML:
					w.Header().Set("Cache-Control", "no-store")
					w.Header().Set("X-TShell-Cache", "STALE")
					if age >= htmlRevalidateInterval {
						go p.revalidateInBackground(meta, entry)
					}
				}
				w.Header().Set("Vary", "Accept-Encoding")
				w.Header().Set("Content-Length", strconv.Itoa(len(entry.body)))
				w.WriteHeader(http.StatusOK)
				if r.Method == http.MethodGet {
					_, _ = w.Write(entry.body)
				}
				return
			}
		}
		if r.Method == http.MethodGet {
			r = r.WithContext(context.WithValue(r.Context(), cacheReqCtxKey{}, meta))
		}
	}

	p.rp.ServeHTTP(w, r)
}

func (p *AppProxy) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	target := p.currentTarget()
	webURL := ""
	if target != nil {
		webURL = target.String()
	}
	p.mu.RLock()
	appID := p.appID
	connecting := p.connecting
	p.mu.RUnlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"appId":      appID,
		"webUrl":     webURL,
		"connecting": connecting,
	})
}

func (p *AppProxy) configSnapshot() map[string]any {
	p.mu.RLock()
	defer p.mu.RUnlock()
	webURL := ""
	if p.target != nil {
		webURL = p.target.String()
	}
	tcAddr := ""
	tcPort := 0
	if p.tailcat != nil {
		tcAddr = p.tailcat.Address
		tcPort = p.tailcat.RemotePort
	}
	return map[string]any{
		"appId":             p.appID,
		"appName":           p.appName,
		"entryType":         p.entryType,
		"webUrl":            webURL,
		"defaultWebUrl":     p.defaultURL,
		"tailcatAddress":    tcAddr,
		"tailcatRemotePort": tcPort,
		"hasCustom":         p.hasCustom,
		"connecting":        p.connecting,
		"statusMessage":     p.statusMsg,
		"lastError":         p.lastErr,
		"launcherUrl":       p.launcherURL,
	}
}

func (p *AppProxy) handleConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, p.configSnapshot())
	case http.MethodPost:
		if strings.EqualFold(r.Header.Get("Sec-Fetch-Site"), "cross-site") {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "forbidden origin"})
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" && !sameOrigin(origin, p.Origin()) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "forbidden origin"})
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 64*1024)
		var req struct {
			WebURL       string `json:"webUrl"`
			Reset        bool   `json:"reset"`
			Reconnect    bool   `json:"reconnect"`
			ClearCache   bool   `json:"clearCache"`
			OpenLauncher bool   `json:"openLauncher"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request body"})
			return
		}
		if req.OpenLauncher {
			if p.callbacks.OnOpenLauncher != nil {
				go p.callbacks.OnOpenLauncher()
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
			return
		}
		if req.ClearCache {
			p.cache.clear()
			writeJSON(w, http.StatusOK, p.configSnapshot())
			return
		}
		if req.Reconnect {
			if p.callbacks.OnReconnect != nil {
				if err := p.callbacks.OnReconnect(); err != nil {
					writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
					return
				}
			}
			snap := p.configSnapshot()
			snap["ok"] = true
			writeJSON(w, http.StatusOK, snap)
			return
		}
		if req.Reset {
			if p.callbacks.OnResetURL != nil {
				m, err := p.callbacks.OnResetURL()
				if err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
					return
				}
				parsed, err := url.Parse(m.URL)
				if err != nil {
					writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
					return
				}
				p.mu.Lock()
				p.target = parsed
				p.hasCustom = false
				p.lastErr = ""
				p.mu.Unlock()
				p.cache.clear()
			} else if p.defaultURL != "" {
				parsed, err := url.Parse(p.defaultURL)
				if err != nil {
					writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
					return
				}
				p.mu.Lock()
				p.target = parsed
				p.hasCustom = false
				p.lastErr = ""
				p.mu.Unlock()
				p.cache.clear()
			} else {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": "no default URL configured"})
				return
			}
			snap := p.configSnapshot()
			snap["ok"] = true
			writeJSON(w, http.StatusOK, snap)
			return
		}
		saved, err := NormalizeWebURL(req.WebURL)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		if p.callbacks.OnSaveURL != nil {
			m, err := p.callbacks.OnSaveURL(saved)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
			saved = m.URL
		}
		parsed, err := url.Parse(saved)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		p.mu.Lock()
		p.target = parsed
		p.hasCustom = p.defaultURL == "" || saved != p.defaultURL
		p.connecting = false
		p.lastErr = ""
		p.mu.Unlock()
		p.cache.clear()
		snap := p.configSnapshot()
		snap["ok"] = true
		writeJSON(w, http.StatusOK, snap)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (p *AppProxy) modifyResponse(resp *http.Response) error {
	p.mu.Lock()
	p.lastErr = ""
	if p.target == nil {
		p.mu.Unlock()
		return nil
	}
	targetOrigin := originOf(p.target)
	localOrigin := p.localOrigin
	appID := p.appID
	p.mu.Unlock()

	resp.Header.Del("Strict-Transport-Security")

	if loc := resp.Header.Get("Location"); loc != "" {
		if rewritten, ok := rewritePrefixOrigin(loc, targetOrigin, localOrigin); ok {
			resp.Header.Set("Location", rewritten)
		}
	}

	if cookies := resp.Header.Values("Set-Cookie"); len(cookies) > 0 {
		resp.Header.Del("Set-Cookie")
		for _, raw := range cookies {
			resp.Header.Add("Set-Cookie", rewriteSetCookieForApp(raw, appID))
		}
	}

	if resp.StatusCode == http.StatusSwitchingProtocols {
		return nil
	}

	reqPath := ""
	if resp.Request != nil && resp.Request.URL != nil {
		reqPath = resp.Request.URL.Path
	}
	contentType := strings.ToLower(resp.Header.Get("Content-Type"))
	if reqPath == "/" || reqPath == "/index.html" || reqPath == "/t3lite-assets-sw.js" || strings.HasPrefix(contentType, "text/html") {
		resp.Header.Set("Cache-Control", "no-store")
	}

	if resp.Request != nil && resp.Request.Method == http.MethodGet && resp.StatusCode == http.StatusOK {
		if meta, ok := resp.Request.Context().Value(cacheReqCtxKey{}).(cacheReqMeta); ok && meta.key != "" && meta.tier != cacheTierNone {
			shouldCache := len(resp.Header.Values("Set-Cookie")) == 0
			if shouldCache && meta.tier != cacheTierHTML && hasCacheDirective(strings.ToLower(resp.Header.Get("Cache-Control")), "private") {
				shouldCache = false
			}
			if shouldCache && meta.tier == cacheTierHTML && !strings.HasPrefix(contentType, "text/html") {
				shouldCache = false
			}
			if shouldCache {
				maxBytes := int64(maxCacheEntryBytes)
				if meta.tier == cacheTierHTML {
					maxBytes = maxHTMLCacheEntryBytes
				}
				if resp.ContentLength <= maxBytes {
					body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
					if err != nil {
						return err
					}
					if int64(len(body)) <= maxBytes {
						_ = resp.Body.Close()
						resp.Body = io.NopCloser(bytes.NewReader(body))
						resp.ContentLength = int64(len(body))
						resp.Header.Set("Content-Length", strconv.Itoa(len(body)))
						if p.effectiveCacheScope() == meta.cacheScope {
							p.cache.put(cachedAsset{
								key:             meta.key,
								contentType:     resp.Header.Get("Content-Type"),
								contentEncoding: resp.Header.Get("Content-Encoding"),
								acceptEncoding:  meta.acceptEncoding,
								etag:            resp.Header.Get("ETag"),
								lastModified:    resp.Header.Get("Last-Modified"),
								immutable:       meta.tier == cacheTierImmutable,
								updatedAt:       time.Now().UnixMilli(),
								body:            body,
							})
						}
						switch meta.tier {
						case cacheTierImmutable:
							resp.Header.Set("Cache-Control", "public, max-age=31536000, immutable")
						case cacheTierRevalidateStatic:
							resp.Header.Set("Cache-Control", "no-cache")
						case cacheTierHTML:
							resp.Header.Set("Cache-Control", "no-store")
						}
						resp.Header.Set("Vary", "Accept-Encoding")
						resp.Header.Set("X-TShell-Cache", "MISS")
						if meta.tier == cacheTierHTML {
							bodyCopy := append([]byte(nil), body...)
							enc := resp.Header.Get("Content-Encoding")
							go p.prewarmHTMLAssets(meta.targetOrigin, meta.cacheScope, bodyCopy, enc, meta.acceptEncoding)
						}
					} else {
						origBody := resp.Body
						resp.Body = struct {
							io.Reader
							io.Closer
						}{
							Reader: io.MultiReader(bytes.NewReader(body), origBody),
							Closer: origBody,
						}
					}
				}
			}
		}
	}

	return nil
}

func (p *AppProxy) revalidateInBackground(meta cacheReqMeta, entry cachedAsset) {
	if p.bgCtx == nil || p.bgCtx.Err() != nil {
		return
	}
	p.revalMu.Lock()
	if p.revalidating[meta.key] {
		p.revalMu.Unlock()
		return
	}
	p.revalidating[meta.key] = true
	p.revalMu.Unlock()

	defer func() {
		p.revalMu.Lock()
		delete(p.revalidating, meta.key)
		p.revalMu.Unlock()
	}()

	target := p.currentTarget()
	if target == nil || p.effectiveCacheScope() != meta.cacheScope {
		return
	}
	ctx, cancel := context.WithTimeout(p.bgCtx, revalidateTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, originOf(target)+meta.requestURI, nil)
	if err != nil {
		return
	}
	if entry.acceptEncoding != "" {
		req.Header.Set("Accept-Encoding", entry.acceptEncoding)
	}
	if entry.etag != "" {
		req.Header.Set("If-None-Match", entry.etag)
	}
	if entry.lastModified != "" {
		req.Header.Set("If-Modified-Since", entry.lastModified)
	}

	resp, err := p.transport.RoundTrip(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()

	if p.effectiveCacheScope() != meta.cacheScope {
		return
	}
	if resp.StatusCode == http.StatusNotModified {
		p.cache.touchUpdatedAt(meta.key, resp.Header.Get("ETag"), resp.Header.Get("Last-Modified"))
		return
	}
	if resp.StatusCode != http.StatusOK || len(resp.Header.Values("Set-Cookie")) > 0 {
		return
	}
	if meta.tier != cacheTierHTML && hasCacheDirective(strings.ToLower(resp.Header.Get("Cache-Control")), "private") {
		return
	}
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if meta.tier == cacheTierHTML && !strings.HasPrefix(ct, "text/html") {
		return
	}
	maxBytes := int64(maxCacheEntryBytes)
	if meta.tier == cacheTierHTML {
		maxBytes = maxHTMLCacheEntryBytes
	}
	if resp.ContentLength > maxBytes {
		return
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil || int64(len(body)) > maxBytes {
		return
	}
	if p.effectiveCacheScope() != meta.cacheScope {
		return
	}
	if bytes.Equal(body, entry.body) &&
		resp.Header.Get("Content-Encoding") == entry.contentEncoding &&
		resp.Header.Get("Content-Type") == entry.contentType {
		p.cache.touchUpdatedAt(meta.key, resp.Header.Get("ETag"), resp.Header.Get("Last-Modified"))
		return
	}
	p.cache.put(cachedAsset{
		key:             meta.key,
		contentType:     resp.Header.Get("Content-Type"),
		contentEncoding: resp.Header.Get("Content-Encoding"),
		acceptEncoding:  entry.acceptEncoding,
		etag:            resp.Header.Get("ETag"),
		lastModified:    resp.Header.Get("Last-Modified"),
		immutable:       meta.tier == cacheTierImmutable,
		updatedAt:       time.Now().UnixMilli(),
		body:            body,
	})
	if meta.tier == cacheTierHTML {
		p.prewarmHTMLAssets(originOf(target), meta.cacheScope, body, resp.Header.Get("Content-Encoding"), entry.acceptEncoding)
	}
}

func (p *AppProxy) prewarmHTMLAssets(targetOrigin, cacheScope string, body []byte, contentEncoding, acceptEncoding string) {
	if p.bgCtx == nil || p.bgCtx.Err() != nil || targetOrigin == "" {
		return
	}
	plain := body
	switch strings.ToLower(strings.TrimSpace(contentEncoding)) {
	case "":
	case "gzip":
		gr, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			return
		}
		decoded, err := io.ReadAll(io.LimitReader(gr, maxHTMLCacheEntryBytes))
		_ = gr.Close()
		if err != nil {
			return
		}
		plain = decoded
	default:
		return
	}

	matches := htmlAssetAttrPattern.FindAllSubmatch(plain, -1)
	if len(matches) == 0 {
		return
	}
	seen := make(map[string]bool, maxPrewarmAssets)
	assets := make([]string, 0, maxPrewarmAssets)
	for _, m := range matches {
		if len(m) < 2 {
			continue
		}
		assetURI := string(m[1])
		if seen[assetURI] {
			continue
		}
		seen[assetURI] = true
		assets = append(assets, assetURI)
		if len(assets) >= maxPrewarmAssets {
			break
		}
	}

	for _, assetURI := range assets {
		if p.bgCtx.Err() != nil || p.effectiveCacheScope() != cacheScope {
			return
		}
		key := buildAssetCacheKey(cacheScope, assetURI, acceptEncoding)
		if _, ok := p.cache.get(key); ok {
			continue
		}
		ctx, cancel := context.WithTimeout(p.bgCtx, revalidateTimeout)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetOrigin+assetURI, nil)
		if err != nil {
			cancel()
			continue
		}
		if acceptEncoding != "" {
			req.Header.Set("Accept-Encoding", acceptEncoding)
		}
		resp, err := p.transport.RoundTrip(req)
		if err != nil {
			cancel()
			continue
		}
		if resp.StatusCode == http.StatusOK &&
			len(resp.Header.Values("Set-Cookie")) == 0 &&
			!hasCacheDirective(strings.ToLower(resp.Header.Get("Cache-Control")), "private") &&
			resp.ContentLength <= maxCacheEntryBytes {
			data, rerr := io.ReadAll(io.LimitReader(resp.Body, maxCacheEntryBytes+1))
			if rerr == nil && int64(len(data)) <= maxCacheEntryBytes && p.effectiveCacheScope() == cacheScope {
				p.cache.put(cachedAsset{
					key:             key,
					contentType:     resp.Header.Get("Content-Type"),
					contentEncoding: resp.Header.Get("Content-Encoding"),
					acceptEncoding:  acceptEncoding,
					etag:            resp.Header.Get("ETag"),
					lastModified:    resp.Header.Get("Last-Modified"),
					immutable:       true,
					updatedAt:       time.Now().UnixMilli(),
					body:            data,
				})
			}
		}
		_ = resp.Body.Close()
		cancel()
	}
}

func (p *AppProxy) errorHandler(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, context.Canceled) {
		return
	}
	p.mu.Lock()
	p.lastErr = err.Error()
	p.mu.Unlock()

	if isHTMLNavigationRequest(r) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write(fallbackHTML)
		return
	}
	writeJSON(w, http.StatusBadGateway, map[string]any{"error": "upstream unreachable"})
}

func isHTMLNavigationRequest(r *http.Request) bool {
	if r.Method != http.MethodGet {
		return false
	}
	if r.URL.Path == "/" || r.URL.Path == "/index.html" {
		return true
	}
	if strings.EqualFold(r.Header.Get("Sec-Fetch-Mode"), "navigate") {
		return true
	}
	return strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/html")
}

func classifyCacheTier(r *http.Request) cacheTier {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return cacheTierNone
	}
	if r.Header.Get("Range") != "" || r.Header.Get("Upgrade") != "" || r.Header.Get("Authorization") != "" {
		return cacheTierNone
	}
	path := r.URL.Path
	if strings.HasPrefix(path, "/assets/") {
		return cacheTierImmutable
	}
	if strings.HasPrefix(path, "/rtc/") ||
		strings.HasPrefix(path, "/fonts/") ||
		path == "/manifest.webmanifest" ||
		strings.HasPrefix(path, "/favicon") ||
		strings.HasPrefix(path, "/icon-") ||
		strings.HasPrefix(path, "/apple-touch-icon") {
		return cacheTierRevalidateStatic
	}
	if (path == "/" || path == "/index.html") && r.URL.RawQuery == "" {
		return cacheTierHTML
	}
	return cacheTierNone
}

func hasCacheDirective(header, directive string) bool {
	if header == "" {
		return false
	}
	for _, part := range strings.Split(header, ",") {
		if strings.TrimSpace(part) == directive {
			return true
		}
	}
	return false
}

func requestBypassesCache(r *http.Request, tier cacheTier) bool {
	cc := strings.ToLower(r.Header.Get("Cache-Control"))
	pragma := strings.ToLower(r.Header.Get("Pragma"))
	if hasCacheDirective(cc, "no-cache") || hasCacheDirective(pragma, "no-cache") {
		return true
	}
	if hasCacheDirective(cc, "max-age=0") && tier != cacheTierImmutable {
		return true
	}
	return false
}

func buildAssetCacheKey(targetOrigin, requestURI, acceptEncoding string) string {
	return targetOrigin + "\x00" + requestURI + "\x00" + normalizeAcceptEncoding(acceptEncoding)
}

func normalizeAcceptEncoding(raw string) string {
	if raw == "" {
		return ""
	}
	parts := strings.Split(raw, ",")
	tokens := make([]string, 0, len(parts))
	for _, part := range parts {
		token := strings.TrimSpace(strings.ToLower(part))
		if token != "" {
			tokens = append(tokens, token)
		}
	}
	sort.Strings(tokens)
	return strings.Join(tokens, ",")
}

func originOf(u *url.URL) string {
	if u == nil {
		return ""
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
}

func defaultPortForScheme(scheme string) string {
	switch strings.ToLower(scheme) {
	case "http":
		return "80"
	case "https":
		return "443"
	default:
		return ""
	}
}

func sameOrigin(a, b string) bool {
	ua, errA := url.Parse(a)
	ub, errB := url.Parse(b)
	if errA != nil || errB != nil {
		return false
	}
	sa := strings.ToLower(ua.Scheme)
	sb := strings.ToLower(ub.Scheme)
	if sa == "" || sb == "" || sa != sb {
		return false
	}
	ha := strings.ToLower(ua.Hostname())
	hb := strings.ToLower(ub.Hostname())
	if ha == "" || hb == "" || ha != hb {
		return false
	}
	pa := ua.Port()
	if pa == "" {
		pa = defaultPortForScheme(sa)
	}
	pb := ub.Port()
	if pb == "" {
		pb = defaultPortForScheme(sb)
	}
	return pa == pb
}

func rewritePrefixOrigin(raw, fromOrigin, toOrigin string) (string, bool) {
	parsed, err := url.Parse(raw)
	if err != nil || !parsed.IsAbs() {
		return raw, false
	}
	if !sameOrigin(raw, fromOrigin) {
		return raw, false
	}
	target, err := url.Parse(toOrigin)
	if err != nil {
		return raw, false
	}
	parsed.Scheme = target.Scheme
	parsed.Host = target.Host
	return parsed.String(), true
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
