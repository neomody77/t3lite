package mobile_test

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/t3tools/t3-tailcat/internal/host"
	"github.com/t3tools/t3-tailcat/mobile"
	"github.com/tailscale/tailcat"
	"tailscale.com/derp/derpserver"
	"tailscale.com/tailcfg"
	"tailscale.com/types/key"
)

func localRegion(t *testing.T) *tailcfg.DERPRegion {
	t.Helper()
	relay := derpserver.New(key.NewNode(), func(string, ...any) {})
	srv := httptest.NewTLSServer(derpserver.Handler(relay))
	t.Cleanup(func() { srv.Close(); relay.Close() })
	u, _ := url.Parse(srv.URL)
	port, _ := strconv.Atoi(u.Port())
	return &tailcfg.DERPRegion{RegionID: 999, RegionCode: "test", Nodes: []*tailcfg.DERPNode{{Name: "test", RegionID: 999, HostName: "127.0.0.1", IPv4: "127.0.0.1", IPv6: "none", STUNPort: -1, DERPPort: port, InsecureForTests: true}}}
}

// The full mobile API runs WireGuard, discovery, a local TLS DERP relay, the
// host's fixed-port listener, and both TCP forwarding hops. No public relay is used.
func TestNativeTransportHTTPWebSocketAndClose(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ws" {
			io.WriteString(w, "tailcat-http")
			return
		}
		ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer ws.CloseNow()
		ws.SetReadLimit(1024 * 1024)
		kind, data, err := ws.Read(ctx)
		if err == nil {
			ws.Write(ctx, kind, data)
		}
		// Stay open until the native handle closes the accepted TCP socket.
		ws.Read(ctx)
	}))
	defer backend.Close()
	state, err := host.LoadState(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	state.Region = localRegion(t)
	server, err := host.Start(ctx, strings.TrimPrefix(backend.URL, "http://"), 3773, state)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	address := server.Address()
	ci, err := tailcat.ParseAddr(tailcat.Addr(address))
	if err != nil || len(ci.Region) != 1 {
		t.Fatal("address did not embed its full region")
	}
	identity, err := mobile.CreateIdentity()
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := mobile.Open(address, 3773, identity)
	if err != nil {
		t.Fatal(err)
	}
	var opened struct {
		Handle      string `json:"handle"`
		HTTPBaseURL string `json:"httpBaseUrl"`
	}
	if err = json.Unmarshal([]byte(encoded), &opened); err != nil {
		t.Fatal(err)
	}
	defer mobile.Close(opened.Handle)
	u, _ := url.Parse(opened.HTTPBaseURL)
	if u.Hostname() != "127.0.0.1" {
		t.Fatal("listener escaped IPv4 loopback")
	}
	req, _ := http.NewRequestWithContext(ctx, "GET", opened.HTTPBaseURL+"/health", nil)
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	response, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil || string(body) != "tailcat-http" {
		t.Fatal("HTTP payload was not forwarded intact")
	}
	ws, _, err := websocket.Dial(ctx, "ws://"+u.Host+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	payload := strings.Repeat("tailcat-websocket-", 8192)
	if err = ws.Write(ctx, websocket.MessageBinary, []byte(payload)); err != nil {
		t.Fatal(err)
	}
	ws.SetReadLimit(1024 * 1024)
	kind, data, err := ws.Read(ctx)
	if err != nil || kind != websocket.MessageBinary || string(data) != payload {
		t.Fatal("WebSocket payload was not forwarded intact", err)
	}
	path, err := mobile.Path(opened.Handle)
	if err != nil || !strings.Contains(path, "kind") {
		t.Fatal("missing native path result", err)
	}
	peer := tailcat.NewClient(tailcat.Addr(address))
	peer.Logf = func(string, ...any) {}
	defer peer.Close()
	blockedCtx, blockedCancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer blockedCancel()
	if c, err := peer.DialTCPPort(blockedCtx, 3774); err == nil {
		c.Close()
		t.Fatal("unadvertised peer port was exposed")
	}
	if err = mobile.Close(opened.Handle); err != nil {
		t.Fatal(err)
	}
	if err = mobile.Close(opened.Handle); err != nil {
		t.Fatal("repeated close failed", err)
	}
	if _, _, err = ws.Read(ctx); err == nil {
		t.Fatal("active socket survived handle close")
	}
	if c, err := net.DialTimeout("tcp", u.Host, time.Second); err == nil {
		c.Close()
		t.Fatal("listener survived close")
	}
	if _, err = mobile.Path(opened.Handle); err == nil {
		t.Fatal("closed handle remained active")
	}
	if err = server.Close(); err != nil {
		t.Fatal(err)
	}
	restarted, err := host.Start(ctx, strings.TrimPrefix(backend.URL, "http://"), 3773, state)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	if restarted.Address() != address {
		t.Fatal("persistent identity changed the address after restart")
	}
}

func TestValidationBeforeNetwork(t *testing.T) {
	if _, err := mobile.Open("invalid", 3773, "invalid"); err == nil {
		t.Fatal("invalid address accepted")
	}
	if _, err := mobile.Open("tc", -1, "invalid"); err == nil {
		t.Fatal("invalid port accepted")
	}
	if err := mobile.Close("invalid"); err == nil {
		t.Fatal("invalid handle accepted")
	}
}
