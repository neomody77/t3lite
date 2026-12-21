//go:build tailcatrtc && rtcfixture

package rtc

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/tailscale/tailcat"
	"t3lite.local/server/internal/auth"
	"tailscale.com/derp/derpserver"
	"tailscale.com/types/key"
)

// The DERP fixture and its self-signed TLS exception exist only in fixture builds.
func TestWebLoopback(t *testing.T) {
	quiet := func(string, ...any) {}
	relay := derpserver.New(key.NewNode(), quiet)
	tls := httptest.NewTLSServer(derpserver.Handler(relay))
	t.Cleanup(func() { tls.Close(); relay.Close() })
	port := tls.Listener.Addr().(*net.TCPAddr).Port
	cfg := fmt.Sprintf(`{"enabled":true,"derpHost":"127.0.0.1","derpPort":%d,"regionId":901,"stun":"","sharedBytesPerSec":524288}`, port)
	f := setup(t)
	cookie, session := browser(t, f)
	mux, s, err := webMux(t, f, cfg, func(context.Context, *auth.Session, RPCStream) { t.Error("relay RPC admitted") })
	must(t, err)
	type bootstrap struct {
		RPCVersion  int          `json:"rpcVersion"`
		Addr        tailcat.Addr `json:"addr"`
		Token       string       `json:"token"`
		Environment string       `json:"environmentId"`
		Version     int          `json:"version"`
		Stun        string       `json:"stun"`
	}
	open := func() bootstrap {
		w := postWeb(t, mux, cookie, testRequest, "http://localhost", "")
		if w.Code != 200 {
			t.Fatalf("bootstrap: %d", w.Code)
		}
		var b bootstrap
		must(t, json.Unmarshal(w.Body.Bytes(), &b, json.RejectUnknownMembers(true)))
		if b.RPCVersion != 1 || b.Token == "" || b.Version != 1 || b.Environment != "test" || b.Stun != "" {
			t.Fatal("bad bootstrap")
		}
		return b
	}
	previous, b := open(), open()
	old, err := tailcat.ParseAddr(previous.Addr)
	must(t, err)
	ci, err := tailcat.ParseAddr(b.Addr)
	must(t, err)
	if previous.Token == b.Token || old.ServerPublic == ci.ServerPublic || ci.PresharedKey.IsZero() || old.PresharedKey.Equal(ci.PresharedKey) {
		t.Fatal("reused identity")
	}
	if len(ci.Region) != 1 || len(ci.Region[0].Nodes) != 1 {
		t.Fatal("missing embedded region")
	}
	n := ci.Region[0].Nodes[0]
	if n.HostName != "127.0.0.1" || n.DERPPort != port || !n.InsecureForTests || n.STUNPort != -1 {
		t.Fatal("unexpected relay")
	}
	c := &tailcat.Client{Server: b.Addr, Logf: quiet}
	defer c.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	dial := func(port uint16, role string) net.Conn {
		conn, err := c.DialTCPPort(ctx, port)
		must(t, err)
		t.Cleanup(func() { conn.Close() })
		must(t, conn.SetDeadline(time.Now().Add(8*time.Second)))
		sendJSON(t, conn, map[string]any{"type": "auth", "role": role, "token": b.Token, "environmentId": "test", "version": 1})
		ready := recvJSON(t, conn, "ready")
		if ready["environmentId"] != "test" || ready["version"] != float64(1) {
			t.Fatal("bad ready")
		}
		return conn
	}
	business := dial(8888, "business")
	sendJSON(t, business, map[string]any{"type": "request", "id": 1, "method": "GET", "size": 0, "path": "/api/assets/a.b", "headers": map[string]string{}})
	if recvJSON(t, business, "error")["code"] != "not_direct" {
		t.Fatal("relay business allowed")
	}
	control := dial(8889, "control")
	rpc, err := c.DialTCPPort(ctx, 8890)
	must(t, err)
	defer rpc.Close()
	must(t, rpc.SetDeadline(time.Now().Add(5*time.Second)))
	data, err := json.Marshal(map[string]any{"type": "auth", "role": "rpc", "version": 1, "token": b.Token, "environmentId": "test", "orchestrationProtocol": 2})
	must(t, err)
	if writeFrame(rpc, data, true) == nil {
		if _, err := readFrame(rpc, maxFrame); err == nil || os.IsTimeout(err) {
			t.Fatalf("relay RPC was not promptly refused: %v", err)
		}
	}
	// No ICE answer is supplied. Revocation must terminate even while gathering.
	_, err = f.s.auth.Revoke(session.SessionID)
	must(t, err)
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	await(t, done)
	business.Close()
	control.Close()
}
