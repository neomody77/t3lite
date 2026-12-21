//go:build tailcatrtc

package rtc

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json/v2"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/time/rate"
	"t3lite.local/server/internal/auth"
	"tailscale.com/tailcfg"
	"tailscale.com/types/key"
)

const testConfig = `{"enabled":true,"derpHost":"relay.example.test","derpPort":443,"regionId":901,"stun":"","sharedBytesPerSec":524288}`
const testRequest = `{"version":1,"environmentId":"test"}`

func webMux(t *testing.T, f *fixture, config string, handler RPCHandler) (*http.ServeMux, *Service, error) {
	t.Helper()
	base := t.TempDir()
	if config != "" {
		must(t, os.WriteFile(filepath.Join(base, "rtc-web.json"), []byte(config), 0600))
	}
	mux := http.NewServeMux()
	s, err := RegisterWeb(t.Context(), mux, base, f.s.auth, f.s.assets, "test", f.s.drain, handler)
	if s != nil {
		t.Cleanup(s.Close)
	}
	return mux, s, err
}
func browser(t *testing.T, f *fixture, scopes ...string) (*http.Cookie, *auth.Session) {
	t.Helper()
	p, err := f.s.auth.CreatePairing(auth.PairingInput{Scopes: scopes})
	must(t, err)
	body, err := json.Marshal(map[string]string{"credential": p.Credential})
	must(t, err)
	mux := http.NewServeMux()
	f.s.auth.Register(mux)
	req := httptest.NewRequest("POST", "http://localhost/api/auth/browser-session", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	cookies := w.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("browser session status %d", w.Code)
	}
	req.AddCookie(cookies[0])
	session, err := f.s.auth.Authenticate(req)
	must(t, err)
	return cookies[0], session
}
func postWeb(t *testing.T, mux http.Handler, cookie *http.Cookie, body, origin, bearer string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("POST", "http://localhost"+webRoute, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", origin)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("cacheable signaling")
	}
	return w
}
func TestWebConfigAndBoundary(t *testing.T) {
	f := setup(t)
	for _, config := range []string{"", `{"enabled":false}`} {
		_, s, err := webMux(t, f, config, nil)
		must(t, err)
		if s != nil {
			t.Fatal("unexpected web service")
		}
	}
	for _, config := range []string{`null`, `{}`, `{"enabled":true}`, testConfig + `{}`, strings.Replace(testConfig, `"stun":""`, `"stun":"turn:relay.example.test:3478"`, 1), strings.Replace(testConfig, `"stun":""`, `"stun":null`, 1), strings.Replace(testConfig, "443", "8443", 1), strings.Replace(testConfig, "relay.example.test", "host.invalid/", 1), strings.Replace(testConfig, "{", `{"enabled":true,`, 1), strings.Replace(testConfig, "{", `{"insecureForTests":true,`, 1)} {
		if _, _, err := webMux(t, f, config, nil); err == nil {
			t.Fatalf("accepted %s", config)
		}
	}
	mux, _, err := webMux(t, f, testConfig, nil)
	must(t, err)
	cookie, session := browser(t, f)
	for _, scopes := range [][]string{{readScope}, {readScope, writeScope, "filesystem:write"}, {readScope, "access:write", writeScope}, {readScope, "access:write", "filesystem:write"}} {
		restricted, _ := browser(t, f, scopes...)
		if w := postWeb(t, mux, restricted, testRequest, "http://localhost", ""); w.Code != 403 {
			t.Fatalf("restricted %v got %d", scopes, w.Code)
		}
	}
	for _, tc := range []struct {
		body, origin, bearer string
		cookie               *http.Cookie
		status               int
	}{
		{testRequest, "http://localhost", "", nil, 401},
		{testRequest, "http://localhost", f.session.Token, cookie, 403},
		{testRequest, "http://other.test", "", cookie, 403},
		{testRequest, "", "", cookie, 403},
		{`{"version":1,"environmentId":"other"}`, "http://localhost", "", cookie, 400},
		{`{"version":1,"environmentId":"test","sdp":""}`, "http://localhost", "", cookie, 400},
	} {
		if w := postWeb(t, mux, tc.cookie, tc.body, tc.origin, tc.bearer); w.Code != tc.status {
			t.Fatalf("expected %d, got %d", tc.status, w.Code)
		}
	}
	_, err = f.s.auth.Revoke(session.SessionID)
	must(t, err)
	if postWeb(t, mux, cookie, testRequest, "http://localhost", "").Code != 401 {
		t.Fatal("revoked session accepted")
	}
}

func TestWebFramesAndPin(t *testing.T) {
	var pin peerPin
	k := key.NewNode().Public()
	if pin.allow(key.NodePublic{}) || !pin.allow(k) || !pin.allow(k) || pin.allow(key.NewNode().Public()) {
		t.Fatal("invalid peer pin")
	}
	var b bytes.Buffer
	payload := bytes.Repeat([]byte{0xff}, maxFrame-1)
	must(t, writeFrame(&b, payload, false))
	m, err := readFrame(&b, maxFrame)
	must(t, err)
	if m.IsString || !bytes.Equal(m.Data, payload) {
		t.Fatal("binary frame")
	}
	if writeFrame(&b, append(payload, 0), false) == nil {
		t.Fatal("oversize frame")
	}
	for _, in := range [][]byte{{0, 0, 0, 0}, {0, 0, 0, 1, 1}, {0, 1, 0, 1}, {0, 0, 0, 2, 3, 1}, {0, 0, 0, 2, 1, 255}, {0, 0, 0, 3, 2, 1}} {
		if _, err := readFrame(bytes.NewReader(in), maxFrame); err == nil {
			t.Fatalf("accepted %v", in)
		}
	}
}
func sendJSON(t *testing.T, w io.Writer, v any) {
	t.Helper()
	b, err := json.Marshal(v)
	must(t, err)
	must(t, writeFrame(w, b, true))
}
func recvJSON(t *testing.T, r io.Reader, typ string) map[string]any {
	t.Helper()
	m, err := readFrame(r, maxFrame)
	must(t, err)
	var v map[string]any
	must(t, json.Unmarshal(m.Data, &v))
	if !m.IsString || v["type"] != typ {
		t.Fatalf("expected %s got %v", typ, v["type"])
	}
	return v
}
func TestWebBusinessFallback(t *testing.T) {
	f := setup(t)
	_, session := browser(t, f)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	a, b := net.Pipe()
	defer b.Close()
	must(t, b.SetDeadline(time.Now().Add(8*time.Second)))
	gate := &directGate{parent: ctx}
	h := &webHandler{Service: f.s}
	done := make(chan struct{})
	go func() { defer close(done); h.runBusiness(&lease{ctx: ctx, cancel: cancel}, session, a, gate) }()
	path, _ := f.uploadURL(5)
	request := func(id int, path string) {
		sendJSON(t, b, map[string]any{"type": "request", "id": id, "method": "POST", "size": 5, "headers": map[string]string{}, "path": path})
	}
	request(1, path)
	if recvJSON(t, b, "error")["code"] != "not_direct" {
		t.Fatal("relay permitted")
	}
	gate.change(true)
	request(2, "/api/auth/session")
	if recvJSON(t, b, "error")["code"] != "invalid_request" {
		t.Fatal("whitelist bypass")
	}
	request(3, path)
	recvJSON(t, b, "continue")
	old := gate.snapshot()
	gate.change(false)
	gate.change(true)
	if old.Err() == nil || gate.snapshot() == old {
		t.Fatal("stream not retired")
	}
	if recvJSON(t, b, "error")["code"] != "not_direct" {
		t.Fatal("fallback not reported")
	}
	// Late bytes from a cancelled ID are drained, never fed into a new request.
	frame := []byte{0, 0, 0, 3, 'h', 'e', 'l', 'l', 'o'}
	must(t, writeFrame(b, frame, false))
	sendJSON(t, b, map[string]any{"type": "end", "id": 3})
	other, attachmentID := f.uploadURL(5)
	request(4, other)
	recvJSON(t, b, "continue")
	binary.BigEndian.PutUint32(frame, 4)
	must(t, writeFrame(b, frame, false))
	recvJSON(t, b, "ack")
	sendJSON(t, b, map[string]any{"type": "end", "id": 4})
	if v := recvJSON(t, b, "response"); v["status"] != float64(204) {
		t.Fatal(v["status"])
	}
	recvJSON(t, b, "end")
	link, err := f.s.assets.CreateURL(ctx, map[string]any{"_tag": "attachment", "attachmentId": attachmentID, "fileName": "notes.txt"})
	must(t, err)
	sendJSON(t, b, map[string]any{"type": "request", "id": 5, "method": "GET", "path": link["relativeUrl"], "size": 0, "headers": map[string]string{"range": "bytes=1-3"}})
	if recvJSON(t, b, "response")["status"] != float64(206) {
		t.Fatal("expected partial content")
	}
	part, err := readFrame(b, maxFrame)
	must(t, err)
	if part.IsString || !bytes.Equal(part.Data, []byte{0, 0, 0, 5, 'e', 'l', 'l'}) {
		t.Fatal("unexpected framed range")
	}
	recvJSON(t, b, "end")
	request(4, other) // IDs survive path transitions and are not reusable.
	await(t, done)
}
func TestWebHandshakeRejects(t *testing.T) {
	f := setup(t)
	_, session := browser(t, f)
	h := &webHandler{Service: f.s}
	for i, v := range []string{`"role":"control","token":"test"`, `"role":"business","token":"wrong"`, `"role":"business","token":"test","extra":1`} {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			a, b := net.Pipe()
			defer a.Close()
			defer b.Close()
			result := make(chan bool, 1)
			go func() {
				result <- h.authenticate(a, session, "test", "business", time.Now().Add(time.Second))
				a.Close()
			}()
			must(t, writeFrame(b, []byte(`{"type":"auth","version":1,"environmentId":"test",`+v+`}`), true))
			var first [1]byte
			n, err := b.Read(first[:])
			if <-result || n != 0 || err != io.EOF {
				t.Fatal("invalid handshake accepted or acknowledged")
			}
		})
	}
}

func TestWebSTUNPort(t *testing.T) {
	var cfg webConfig
	must(t, json.Unmarshal([]byte(testConfig), &cfg))
	for endpoint, valid := range map[string]bool{
		"stun:relay.example.test:3478":      true,
		"stun:stun.example.test:3479":       true,
		"stun:stun.example.test:65536":      false,
		"stun:stun.example.test:0":          false,
		"turn:relay.example.test:3479":      false,
		"stun:user@relay.example.test:3479": false,
	} {
		cfg.Stun = &endpoint
		region, err := cfg.region()
		if (err == nil) != valid || valid && region.Nodes[0].STUNPort != -1 {
			t.Errorf("unexpected region for %q: %v", endpoint, err)
		}
	}
}

func TestWebLimits(t *testing.T) {
	f := setup(t)
	var cfg webConfig
	must(t, json.Unmarshal([]byte(testConfig), &cfg))
	cfg.RegionID = 999
	for _, n := range []int{0, 32767, 32768, 1 << 30, 1<<30 + 1} {
		cfg.SharedBytesPerSec = n
		_, err := cfg.region()
		if (err == nil) != (n >= 32768 && n <= 1<<30) {
			t.Fatalf("budget %d", n)
		}
	}
	cfg.SharedBytesPerSec = 32768
	for _, n := range []int64{-1, 0, 1 << 53} {
		cfg.RegionID = tailcfg.DERPRegionID(n)
		if _, err := cfg.region(); err == nil {
			t.Fatalf("invalid region %d", n)
		}
	}
	mux, _, err := webMux(t, f, testConfig, nil)
	must(t, err)
	handler, _ := mux.Handler(httptest.NewRequest("POST", webRoute, nil))
	h := handler.(*webHandler)
	cookie, session := browser(t, f)
	var leases []*lease
	for i := range maxServers {
		id := fmt.Sprint(i)
		l, status := h.reserve(t.Context(), &auth.Session{SessionID: id, ExpiresAt: time.Now().Add(time.Hour)})
		if status != 0 {
			t.Fatal(status)
		}
		leases = append(leases, l)
		t.Cleanup(func() {
			select {
			case <-l.done:
			default:
				h.release(id, l)
			}
		})
	}
	w := postWeb(t, mux, cookie, testRequest, "http://localhost", "")
	if w.Code != 429 || w.Header().Get("Retry-After") == "" {
		t.Fatalf("full service: %d", w.Code)
	}
	// Free one slot and replenish the issuance bucket without waiting on time.
	h.release("0", leases[0])
	h.starts = rate.NewLimiter(rate.Inf, maxServers)
	l, status := h.reserve(t.Context(), session)
	if status != 0 {
		t.Fatal(status)
	}
	h.release(session.SessionID, l)
}
