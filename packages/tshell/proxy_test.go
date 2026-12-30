package tshell

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func startTestAppProxy(t *testing.T, opts AppProxyOptions) *AppProxy {
	t.Helper()
	p, err := NewAppProxy(opts)
	if err != nil {
		t.Fatalf("NewAppProxy: %v", err)
	}
	if err := p.Start(0); err != nil {
		t.Fatalf("proxy.Start: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = p.Shutdown(ctx)
	})
	return p
}

func TestProxyCookieIsolationAndRewrites(t *testing.T) {
	var seenCookie atomic.Value
	var seenHost atomic.Value
	var seenOrigin atomic.Value
	var assetHits atomic.Int32

	var upstream *httptest.Server
	upstream = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenCookie.Store(r.Header.Get("Cookie"))
		seenHost.Store(r.Host)
		seenOrigin.Store(r.Header.Get("Origin"))
		switch r.URL.Path {
		case "/":
			w.Header().Set("Strict-Transport-Security", "max-age=31536000")
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Add("Set-Cookie", "sid=aaa; Domain=example.com; Path=/; HttpOnly; Secure; SameSite=None")
			w.Header().Add("Set-Cookie", "theme=dark; Path=/")
			_, _ = w.Write([]byte("<html>ok</html>"))
		case "/redirect":
			http.Redirect(w, r, upstream.URL+"/done", http.StatusFound)
		case "/assets/app.js":
			n := assetHits.Add(1)
			w.Header().Set("Content-Type", "application/javascript")
			_, _ = w.Write([]byte("body-" + string(rune('0'+n))))
		default:
			_, _ = w.Write([]byte("ok"))
		}
	}))
	defer upstream.Close()

	p := startTestAppProxy(t, AppProxyOptions{
		AppID:      "app-a",
		AppName:    "App A",
		EntryType:  EntryTypeURL,
		InitialURL: upstream.URL,
		DefaultURL: upstream.URL,
	})
	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	req, _ := http.NewRequest(http.MethodGet, p.Origin()+"/", nil)
	req.Header.Set("Origin", p.Origin())
	req.Header.Set("Cookie", "__tshell_app-a__sid=aaa; __tshell_app-b__sid=bbb; theme=dark")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	resp.Body.Close()

	if resp.Header.Get("Strict-Transport-Security") != "" {
		t.Fatal("expected HSTS stripped")
	}
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("expected no-store, got %q", resp.Header.Get("Cache-Control"))
	}

	// HttpOnly cookie gets app-scoped prefix; non-HttpOnly cookie stays unprefixed.
	cookies := resp.Header.Values("Set-Cookie")
	if len(cookies) != 2 {
		t.Fatalf("expected 2 Set-Cookie headers, got %v", cookies)
	}
	if !strings.HasPrefix(cookies[0], "__tshell_app-a__sid=aaa") {
		t.Fatalf("expected HttpOnly cookie prefixed, got %q", cookies[0])
	}
	if strings.Contains(strings.ToLower(cookies[0]), "domain=") || strings.Contains(strings.ToLower(cookies[0]), "secure") {
		t.Fatalf("expected Domain/Secure stripped, got %q", cookies[0])
	}
	if !strings.Contains(cookies[0], "SameSite=Lax") {
		t.Fatalf("expected SameSite=Lax, got %q", cookies[0])
	}
	if !strings.HasPrefix(cookies[1], "theme=dark") {
		t.Fatalf("expected non-HttpOnly cookie unprefixed, got %q", cookies[1])
	}

	// Outbound request strips own prefix and drops app-b's HttpOnly cookie.
	gotCookie := seenCookie.Load().(string)
	if gotCookie != "sid=aaa; theme=dark" {
		t.Fatalf("upstream Cookie=%q want %q", gotCookie, "sid=aaa; theme=dark")
	}
	if got := seenOrigin.Load().(string); got != upstream.URL {
		t.Fatalf("upstream Origin=%q want %q", got, upstream.URL)
	}

	// Redirect rewrite stays on loopback.
	redirResp, err := client.Get(p.Origin() + "/redirect")
	if err != nil {
		t.Fatal(err)
	}
	redirResp.Body.Close()
	if got := redirResp.Header.Get("Location"); got != p.Origin()+"/done" {
		t.Fatalf("Location=%q want %q", got, p.Origin()+"/done")
	}

	// Asset cache hit.
	for i := 0; i < 2; i++ {
		assetResp, err := client.Get(p.Origin() + "/assets/app.js")
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(assetResp.Body)
		assetResp.Body.Close()
		if string(body) != "body-1" {
			t.Fatalf("attempt %d body=%q", i, string(body))
		}
	}
	if assetHits.Load() != 1 {
		t.Fatalf("expected 1 upstream hit, got %d", assetHits.Load())
	}
}

func TestProxyConnectingStateAndConfigGuards(t *testing.T) {
	live := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("connected-ok"))
	}))
	defer live.Close()

	p := startTestAppProxy(t, AppProxyOptions{
		AppID:      "tc-app",
		AppName:    "Private Box",
		EntryType:  EntryTypeTailcat,
		Tailcat:    &TailcatEntry{Address: "tcDemo", RemotePort: 8080},
		Connecting: true,
		StatusMsg:  "Dialing…",
	})

	navReq, _ := http.NewRequest(http.MethodGet, p.Origin()+"/", nil)
	navReq.Header.Set("Accept", "text/html")
	navResp, err := http.DefaultClient.Do(navReq)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(navResp.Body)
	navResp.Body.Close()
	if navResp.StatusCode != http.StatusOK || !strings.Contains(string(body), "connecting-bar") {
		t.Fatalf("expected connecting page, status=%d", navResp.StatusCode)
	}

	cfgResp, err := http.Get(p.Origin() + "/__shell/config")
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	_ = json.NewDecoder(cfgResp.Body).Decode(&cfg)
	cfgResp.Body.Close()
	if cfg["connecting"] != true || cfg["entryType"] != "tailcat" {
		t.Fatalf("unexpected connecting config: %v", cfg)
	}

	// Cross-site POST rejected.
	badReq, _ := http.NewRequest(http.MethodPost, p.Origin()+"/__shell/config", strings.NewReader(`{"clearCache":true}`))
	badReq.Header.Set("Sec-Fetch-Site", "cross-site")
	badResp, err := http.DefaultClient.Do(badReq)
	if err != nil {
		t.Fatal(err)
	}
	badResp.Body.Close()
	if badResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-site POST, got %d", badResp.StatusCode)
	}

	// Transition to connected upstream.
	if err := p.SetUpstream(live.URL); err != nil {
		t.Fatal(err)
	}
	okResp, err := http.Get(p.Origin() + "/ping")
	if err != nil {
		t.Fatal(err)
	}
	okBody, _ := io.ReadAll(okResp.Body)
	okResp.Body.Close()
	if okResp.StatusCode != http.StatusOK || string(okBody) != "connected-ok" {
		t.Fatalf("expected connected-ok, got status=%d body=%q", okResp.StatusCode, string(okBody))
	}
}

func TestProxyWebSocketForwarding(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer conn.CloseNow()
		for {
			mt, data, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			if err := conn.Write(r.Context(), mt, data); err != nil {
				return
			}
		}
	}))
	defer upstream.Close()

	p := startTestAppProxy(t, AppProxyOptions{
		AppID:      "ws-app",
		AppName:    "WS",
		EntryType:  EntryTypeURL,
		InitialURL: upstream.URL,
	})
	wsURL := "ws" + strings.TrimPrefix(p.Origin(), "http") + "/ws"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	headers := http.Header{}
	headers.Set("Origin", p.Origin())
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: headers})
	if err != nil {
		t.Fatalf("websocket.Dial: %v", err)
	}
	defer conn.CloseNow()

	payload := bytes.Repeat([]byte("tshell-"), 64)
	if err := conn.Write(ctx, websocket.MessageBinary, payload); err != nil {
		t.Fatal(err)
	}
	mt, echoed, err := conn.Read(ctx)
	if err != nil || mt != websocket.MessageBinary || !bytes.Equal(echoed, payload) {
		t.Fatalf("echo mismatch: type=%v len=%d err=%v", mt, len(echoed), err)
	}
}

func TestListenLoopbackFallbackAndSmartTransportLoopback(t *testing.T) {
	occupied, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	busyPort := occupied.Addr().(*net.TCPAddr).Port

	fallback, err := listenLoopback(busyPort)
	if err != nil {
		t.Fatal(err)
	}
	defer fallback.Close()
	if fallback.Addr().(*net.TCPAddr).Port == busyPort {
		t.Fatal("expected ephemeral fallback port")
	}

	if !isLoopbackHost("127.0.0.1") || !isLoopbackHost("localhost") || !isLoopbackHost("::1") {
		t.Fatal("expected loopback hosts detected")
	}
	if isLoopbackHost("example.com") {
		t.Fatal("expected remote host not loopback")
	}
}

func TestSmartProxyResolverDirectBypassAndFallback(t *testing.T) {
	proxyURL, _ := url.Parse("http://localhost:7890")
	req, _ := http.NewRequest(http.MethodGet, "https://app.example.test/", nil)
	now := time.Date(2026, 12, 29, 4, 0, 0, 0, time.UTC)

	t.Run("direct reachable bypasses proxy and caches", func(t *testing.T) {
		probes := 0
		r := newSmartProxyResolver()
		r.now = func() time.Time { return now }
		r.baseProxy = func(*http.Request) (*url.URL, error) { return proxyURL, nil }
		r.probe = func(scheme, dialAddr, serverName string) bool {
			probes++
			if scheme != "https" || dialAddr != "app.example.test:443" || serverName != "app.example.test" {
				t.Fatalf("unexpected probe: %q %q %q", scheme, dialAddr, serverName)
			}
			return true
		}
		if got, err := r.ResolveRequest(req); err != nil || got != nil {
			t.Fatalf("ResolveRequest = (%v, %v), want (nil, nil)", got, err)
		}
		if got, err := r.ResolveRequest(req); err != nil || got != nil {
			t.Fatalf("cached ResolveRequest = (%v, %v), want (nil, nil)", got, err)
		}
		if probes != 1 {
			t.Fatalf("probes = %d, want 1", probes)
		}
	})

	t.Run("unreachable direct falls back to proxy", func(t *testing.T) {
		r := newSmartProxyResolver()
		r.now = func() time.Time { return now }
		r.baseProxy = func(*http.Request) (*url.URL, error) { return proxyURL, nil }
		r.probe = func(string, string, string) bool { return false }
		got, err := r.ResolveRequest(req)
		if err != nil || got == nil || got.String() != proxyURL.String() {
			t.Fatalf("ResolveRequest = (%v, %v), want %v", got, err, proxyURL)
		}
	})

	t.Run("no proxy skips probe", func(t *testing.T) {
		probes := 0
		r := newSmartProxyResolver()
		r.baseProxy = func(*http.Request) (*url.URL, error) { return nil, nil }
		r.probe = func(string, string, string) bool {
			probes++
			return true
		}
		if got, err := r.ResolveRequest(req); err != nil || got != nil {
			t.Fatalf("ResolveRequest = (%v, %v), want (nil, nil)", got, err)
		}
		if probes != 0 {
			t.Fatalf("probes = %d, want 0", probes)
		}
	})
}
