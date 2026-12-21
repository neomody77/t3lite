package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func newTestService(t *testing.T) (*Service, *http.ServeMux) {
	t.Helper()
	s, err := New(Config{BaseDir: t.TempDir(), EnvironmentID: "fixture-environment", BaseURL: "http://example.test", Host: "0.0.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	mux := http.NewServeMux()
	s.Register(mux)
	return s, mux
}
func call(mux http.Handler, method, path, body, authorization string, headers ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "http://example.test"+path, strings.NewReader(body))
	if strings.HasPrefix(path, "/oauth/token") {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		req.Header.Set("Content-Type", "application/json")
	}
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	return w
}
func decodeBody(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("invalid JSON status=%d body=%s: %v", w.Code, w.Body.String(), err)
	}
	return out
}
func pair(t *testing.T, s *Service, scopes []string) *PairingCredential {
	t.Helper()
	v, err := s.CreatePairing(PairingInput{Scopes: scopes})
	if err != nil {
		t.Fatal(err)
	}
	return v
}
func exchangeHTTP(t *testing.T, mux http.Handler, credential string, headers ...string) string {
	t.Helper()
	w := call(mux, "POST", "/oauth/token", TokenExchangeForm(credential).Encode(), "", headers...)
	if w.Code != 200 {
		t.Fatalf("exchange failed %d %s", w.Code, w.Body.String())
	}
	return decodeBody(t, w)["access_token"].(string)
}
func assertStatus(t *testing.T, w *httptest.ResponseRecorder, want int) {
	t.Helper()
	if w.Code != want {
		t.Fatalf("status=%d want=%d body=%s", w.Code, want, w.Body.String())
	}
}
func testRequest(token string) *http.Request {
	r := httptest.NewRequest("GET", "http://example.test/api/test", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	return r
}

func TestPairingExchangeAuthorizationRevocation(t *testing.T) {
	s, mux := newTestService(t)
	p := pair(t, s, []string{"orchestration:read", "filesystem:read"})
	token := exchangeHTTP(t, mux, p.Credential)
	w := call(mux, "GET", "/api/auth/session", "", "Bearer "+token)
	assertStatus(t, w, 200)
	body := decodeBody(t, w)
	if body["authenticated"] != true {
		t.Fatal(body)
	}
	if len(body["scopes"].([]any)) != 1 || len(body["permissions"].([]any)) != 2 {
		t.Fatalf("legacy/exact scopes wrong: %v", body)
	}
	if err := s.Authorize(testRequest(token), "orchestration:read"); err != nil {
		t.Fatal(err)
	}
	if err := s.Authorize(testRequest(token), "terminal:operate"); err == nil {
		t.Fatal("scope escalation accepted")
	}
	replay := call(mux, "POST", "/oauth/token", TokenExchangeForm(p.Credential).Encode(), "")
	assertStatus(t, replay, 401)
	session, err := s.Authenticate(testRequest(token))
	if err != nil {
		t.Fatal(err)
	}
	revoked, err := s.Revoke(session.SessionID)
	if err != nil || !revoked {
		t.Fatal(revoked, err)
	}
	w = call(mux, "POST", "/api/auth/websocket-ticket/rpc", "", "Bearer "+token)
	assertStatus(t, w, 401)
	if err = s.CheckSession(session, "orchestration:read"); err == nil {
		t.Fatal("live RPC accepted revoked session")
	}
	w = call(mux, "GET", "/api/auth/session", "", "Bearer "+token)
	assertStatus(t, w, 200)
	if decodeBody(t, w)["authenticated"] != false {
		t.Fatal("revoked session introspection authenticated")
	}
}
func TestExchangeNarrowsBeforeConsuming(t *testing.T) {
	s, mux := newTestService(t)
	p := pair(t, s, []string{"orchestration:read"})
	form := TokenExchangeForm(p.Credential)
	form.Set("scope", "terminal:operate unknown:future")
	w := call(mux, "POST", "/oauth/token", form.Encode(), "")
	assertStatus(t, w, 400)
	if decodeBody(t, w)["reason"] != "scope_not_granted" {
		t.Fatal(w.Body.String())
	}
	form.Set("scope", "unknown:future review:write")
	w = call(mux, "POST", "/oauth/token", form.Encode(), "")
	assertStatus(t, w, 400)
	form.Set("scope", "orchestration:read unknown:future terminal:operate")
	w = call(mux, "POST", "/oauth/token", form.Encode(), "")
	assertStatus(t, w, 200)
	body := decodeBody(t, w)
	if body["scope"] != "orchestration:read" {
		t.Fatal(body)
	}
	token := body["access_token"].(string)
	if err := s.Authorize(testRequest(token), "terminal:operate"); err == nil {
		t.Fatal("exchange widened grant")
	}
}
func TestPairingDelegationAndSafeListings(t *testing.T) {
	s, mux := newTestService(t)
	issued, err := s.Issue(IssueInput{Scopes: []string{"access:write", "orchestration:read"}})
	if err != nil {
		t.Fatal(err)
	}
	w := call(mux, "POST", "/api/auth/pairing-token", `{"scopes":["terminal:operate"]}`, "Bearer "+issued.Token)
	assertStatus(t, w, 403)
	body := decodeBody(t, w)
	if body["requiredPermission"] != "terminal:operate" {
		t.Fatal(body)
	}
	w = call(mux, "POST", "/api/auth/pairing-token", `{"scopes":["orchestration:read"],"label":"test phone"}`, "Bearer "+issued.Token)
	assertStatus(t, w, 200)
	p := decodeBody(t, w)
	if p["credential"] == "" {
		t.Fatal("creation missing credential")
	}
	snapshot, err := s.AccessSnapshot(issued.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	encoded := jsonString(snapshot)
	if strings.Contains(encoded, p["credential"].(string)) || strings.Contains(encoded, issued.Token) {
		t.Fatal("listing leaks credential")
	}
	if !strings.Contains(encoded, `"permissions"`) || !strings.Contains(encoded, `"current":true`) {
		t.Fatal(encoded)
	}
	w = call(mux, "POST", "/api/auth/clients/revoke", jsonString(map[string]string{"sessionId": issued.SessionID}), "Bearer "+issued.Token)
	assertStatus(t, w, 403)
	other, err := s.Issue(IssueInput{})
	if err != nil {
		t.Fatal(err)
	}
	w = call(mux, "POST", "/api/auth/clients/revoke", jsonString(map[string]string{"sessionId": other.SessionID}), "Bearer "+issued.Token)
	assertStatus(t, w, 200)
	w = call(mux, "POST", "/api/auth/websocket-ticket", "", "Bearer "+other.Token)
	assertStatus(t, w, 401)
}
func TestWebSocketTicketsAudienceReplayAndRevocation(t *testing.T) {
	s, mux := newTestService(t)
	issued, err := s.Issue(IssueInput{Scopes: []string{"orchestration:read"}})
	if err != nil {
		t.Fatal(err)
	}
	w := call(mux, "POST", "/api/auth/websocket-ticket/rpc", "", "Bearer "+issued.Token)
	assertStatus(t, w, 200)
	ticket := decodeBody(t, w)["ticket"].(string)
	req := httptest.NewRequest("GET", "http://example.test/ws?orchestrationProtocol=1&wsTicket="+url.QueryEscape(ticket), nil)
	if _, err = s.AuthenticateWebSocket(req); err == nil {
		t.Fatal("accepted old protocol")
	}
	req.URL.RawQuery = "orchestrationProtocol=2&wsTicket=" + url.QueryEscape(ticket)
	session, err := s.AuthenticateWebSocket(req)
	if err != nil {
		t.Fatal(err)
	}
	if session.SessionID != issued.SessionID {
		t.Fatal("wrong session")
	}
	if _, err = s.AuthenticateWebSocket(req); err == nil {
		t.Fatal("ticket replay accepted")
	}
	w = call(mux, "POST", "/api/auth/websocket-ticket/media", "", "Bearer "+issued.Token)
	assertStatus(t, w, 200)
	media := decodeBody(t, w)["ticket"].(string)
	if _, err = s.ConsumeWebSocketTicket(media); err == nil {
		t.Fatal("media ticket reached RPC")
	}
	request := httptest.NewRequest("GET", "http://example.test/media?wsTicket="+url.QueryEscape(media), nil)
	for range 2 {
		if _, err = s.AuthenticateTicketRequest(request, "media"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = s.Revoke(issued.SessionID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.AuthenticateTicketRequest(request, "media"); err == nil {
		t.Fatal("revoked media session accepted")
	}
}
func TestCookieOriginAndHeaderPrecedence(t *testing.T) {
	s, mux := newTestService(t)
	p := pair(t, s, nil)
	w := call(mux, "POST", "/api/auth/browser-session", jsonString(map[string]string{"credential": p.Credential}), "")
	assertStatus(t, w, 200)
	cookies := w.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].HttpOnly || cookies[0].Path != "/" || cookies[0].SameSite != http.SameSiteLaxMode {
		t.Fatal(cookies)
	}
	cookie := cookies[0].Name + "=" + cookies[0].Value
	w = call(mux, "POST", "/api/auth/websocket-ticket/rpc", "", "", "Cookie", cookie, "Origin", "http://evil.example.test")
	assertStatus(t, w, 401)
	w = call(mux, "POST", "/api/auth/websocket-ticket/rpc", "", "Bearer invalid-token", "Cookie", cookie)
	assertStatus(t, w, 401)
	w = call(mux, "POST", "/api/auth/websocket-ticket/rpc", "", "", "Cookie", cookie, "Origin", "http://example.test")
	assertStatus(t, w, 200)
	if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Pragma") != "no-cache" {
		t.Fatal(w.Header())
	}
}

func proofFor(t *testing.T, key *ecdsa.PrivateKey, method, path, token, jti string) string {
	t.Helper()
	x := key.X.FillBytes(make([]byte, 32))
	y := key.Y.FillBytes(make([]byte, 32))
	header := map[string]any{"typ": "dpop+jwt", "alg": "ES256", "jwk": map[string]string{"kty": "EC", "crv": "P-256", "x": base64.RawURLEncoding.EncodeToString(x), "y": base64.RawURLEncoding.EncodeToString(y)}}
	payload := map[string]any{"htm": method, "htu": "http://example.test" + path, "jti": jti, "iat": time.Now().Unix()}
	if token != "" {
		digest := sha256.Sum256([]byte(token))
		payload["ath"] = base64.RawURLEncoding.EncodeToString(digest[:])
	}
	encode := func(v any) string { return base64.RawURLEncoding.EncodeToString([]byte(jsonString(v))) }
	input := encode(header) + "." + encode(payload)
	digest := sha256.Sum256([]byte(input))
	r, s, err := ecdsa.Sign(rand.Reader, key, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	signature := append(r.FillBytes(make([]byte, 32)), s.FillBytes(make([]byte, 32))...)
	return input + "." + base64.RawURLEncoding.EncodeToString(signature)
}
func TestDpopProofReplayRenewalAndSocketBinding(t *testing.T) {
	s, mux := newTestService(t)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	p := pair(t, s, []string{"orchestration:read", "filesystem:read"})
	bootstrapProof := proofFor(t, key, "POST", "/oauth/token", "", "bootstrap")
	token := exchangeHTTP(t, mux, p.Credential, "DPoP", bootstrapProof)
	_, c, err := s.verifySession(token, false)
	if err != nil {
		t.Fatal(err)
	}
	if c.Renewable != 1 || c.Method != "dpop-access-token" {
		t.Fatal(c)
	}
	w := call(mux, "POST", "/api/auth/websocket-ticket/rpc", "", "Bearer "+token)
	assertStatus(t, w, 401)
	ticketProof := proofFor(t, key, "POST", "/api/auth/websocket-ticket/rpc", token, "ticket1")
	w = call(mux, "POST", "/api/auth/websocket-ticket/rpc", "", "DPoP "+token, "DPoP", ticketProof)
	assertStatus(t, w, 200)
	ticket := decodeBody(t, w)["ticket"].(string)
	w = call(mux, "POST", "/api/auth/websocket-ticket/rpc", "", "DPoP "+token, "DPoP", ticketProof)
	assertStatus(t, w, 401)
	if w.Header().Get("WWW-Authenticate") != "DPoP" || decodeBody(t, w)["dpopFailureReason"] != "replay" {
		t.Fatal(w.Body.String(), w.Header())
	}
	if _, err = s.ConsumeWebSocketTicket(ticket); err == nil {
		t.Fatal("DPoP ticket accepted without proof")
	}
	wrong := proofFor(t, key, "GET", "/ws", token, "ws-wrong")
	req := httptest.NewRequest("GET", "http://example.test/ws?orchestrationProtocol=2&wsTicket="+url.QueryEscape(ticket)+"&dpop="+url.QueryEscape(wrong), nil)
	if _, err = s.AuthenticateWebSocket(req); err == nil {
		t.Fatal("proof hashed token instead of ticket")
	}
	valid := proofFor(t, key, "GET", "/ws", ticket, "ws-valid")
	req.URL.RawQuery = "orchestrationProtocol=2&wsTicket=" + url.QueryEscape(ticket) + "&dpop=" + url.QueryEscape(valid)
	if _, err = s.AuthenticateWebSocket(req); err != nil {
		t.Fatal(err)
	}
	form := TokenExchangeForm(token)
	form.Set("subject_token_type", AccessTokenType)
	renewProof := proofFor(t, key, "POST", "/oauth/token", "", "renew")
	w = call(mux, "POST", "/oauth/token", form.Encode(), "", "DPoP", renewProof)
	assertStatus(t, w, 200)
	renewed := decodeBody(t, w)["access_token"].(string)
	_, next, err := s.verifySession(renewed, false)
	if err != nil {
		t.Fatal(err)
	}
	if next.SessionID != c.SessionID {
		t.Fatal("renewal changed session")
	}
	if _, err = s.Revoke(c.SessionID); err != nil {
		t.Fatal(err)
	}
	renewProof = proofFor(t, key, "POST", "/oauth/token", "", "renew2")
	w = call(mux, "POST", "/oauth/token", form.Encode(), "", "DPoP", renewProof)
	assertStatus(t, w, 401)
}
func TestMiddlewareAuthorizeDoesNotConsumeDpopTwice(t *testing.T) {
	s, mux := newTestService(t)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	token := exchangeHTTP(t, mux, pair(t, s, []string{"orchestration:read"}).Credential, "DPoP", proofFor(t, key, "POST", "/oauth/token", "", "bootstrap"))
	mux.Handle("GET /private", s.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := s.Authorize(r, "orchestration:read"); err != nil {
			WriteError(w, err)
			return
		}
		w.WriteHeader(204)
	})))
	w := call(mux, "GET", "/private", "", "DPoP "+token, "DPoP", proofFor(t, key, "GET", "/private", token, "private"))
	assertStatus(t, w, 204)
}
func TestPersistenceFixtureAndConcurrentOneTimeExchange(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "userdata", "secrets")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	fixtureKey := make([]byte, 32)
	for i := range fixtureKey {
		fixtureKey[i] = byte(i + 1)
	}
	if err := os.WriteFile(filepath.Join(dir, "server-signing-key.bin"), fixtureKey, 0600); err != nil {
		t.Fatal(err)
	}
	cfg := Config{BaseDir: root, EnvironmentID: "fixture", BaseURL: "http://example.test", Host: "0.0.0.0"}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	issued, err := s.Issue(IssueInput{Scopes: []string{"orchestration:read"}})
	if err != nil {
		t.Fatal(err)
	}
	session, c, err := s.verifySession(issued.Token, false)
	if err != nil {
		t.Fatal(err)
	}
	ticket, err := s.IssueWebSocketTicket(session, "rpc")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.ConsumeWebSocketTicket(ticket.Ticket); err != nil {
		t.Fatal(err)
	}
	p := pair(t, s, []string{"orchestration:read"})
	s.Close()
	s, err = New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, _, err = s.verifySession(issued.Token, false); err != nil {
		t.Fatal(err)
	}
	c.Version = 2
	if _, _, err = s.verifySession(s.sign(*c), false); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ConsumeWebSocketTicket(ticket.Ticket); err == nil {
		t.Fatal("ticket replay survived restart")
	}
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, _, e := s.exchange(p.Credential, nil, "", Client{DeviceType: "unknown"}, false)
			results <- e
		}()
	}
	wg.Wait()
	close(results)
	success := 0
	for e := range results {
		if e == nil {
			success++
		}
	}
	if success != 1 {
		t.Fatalf("pairing exchanged %d times", success)
	}
}

type guestFixture struct {
	share   GuestShare
	enabled bool
	host    string
}

func (g *guestFixture) LookupGuestShare(_ context.Context, id string) (*GuestShare, error) {
	if g.share.ID != id {
		return nil, nil
	}
	v := g.share
	return &v, nil
}
func (g *guestFixture) RedeemGuestShare(_ context.Context, thread, share, name string) error {
	if thread != g.share.ThreadID || share != g.share.ID {
		return guestError("inactive")
	}
	g.share.GuestName = name
	return nil
}
func (g *guestFixture) GuestPublicHost(context.Context) (string, error) { return g.host, nil }
func (g *guestFixture) GuestSharingEnabled(context.Context) bool        { return g.enabled }
func TestGuestPrincipalIsolationAndLiveShareRevocation(t *testing.T) {
	s, mux := newTestService(t)
	fixture := &guestFixture{share: GuestShare{ThreadID: "thread-1", ID: "share-1", Host: "public.example.test", ExpiresAt: time.Now().Add(time.Hour)}, enabled: true, host: "public.example.test"}
	s.cfg.Guest = fixture
	invite, err := s.CreateGuestInvite(context.Background(), "share-1")
	if err != nil {
		t.Fatal(err)
	}
	w := call(mux, "POST", "/api/guest/redeem", jsonString(map[string]string{"credential": invite, "name": "Guest"}), "")
	assertStatus(t, w, 204)
	cookies := w.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].Secure || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode || cookies[0].Path != "/api/guest" {
		t.Fatal(cookies)
	}
	token := cookies[0].Value
	guest, err := s.VerifyGuestSession(context.Background(), token)
	if err != nil || guest.ThreadID != "thread-1" {
		t.Fatal(guest, err)
	}
	if _, err = s.Authenticate(testRequest(token)); err == nil {
		t.Fatal("guest session reached environment API")
	}
	if _, err = s.ConsumeWebSocketTicket(token); err == nil {
		t.Fatal("guest session reached WS")
	}
	form := TokenExchangeForm(invite)
	w = call(mux, "POST", "/oauth/token", form.Encode(), "")
	assertStatus(t, w, 401)
	w = call(mux, "GET", "/api/guest/session?share=share-1", "", "", "Cookie", cookies[0].Name+"="+token)
	assertStatus(t, w, 204)
	fixture.host = "changed.example.test"
	if _, err = s.VerifyGuestSession(context.Background(), token); err == nil {
		t.Fatal("unserved guest hostname accepted")
	}
	fixture.host = fixture.share.Host
	fixture.share.Archived = true
	if _, err = s.VerifyGuestSession(context.Background(), token); err == nil {
		t.Fatal("archived guest share accepted")
	}
	fixture.share.Archived = false
	fixture.share.ID = "replacement"
	if _, err = s.VerifyGuestSession(context.Background(), token); err == nil {
		t.Fatal("replaced guest share accepted")
	}
}
func TestConnectApprovalAndTrustRevocation(t *testing.T) {
	s, mux := newTestService(t)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	raw := proofFor(t, key, "POST", "/oauth/token", "", "connect-bootstrap")
	req := httptest.NewRequest("POST", "http://example.test/oauth/token", nil)
	proof, err := s.checkProof(req, raw, "", "")
	if err != nil {
		t.Fatal(err)
	}
	pending, err := s.CreatePairing(PairingInput{Subject: "cloud-connect", Scopes: []string{"orchestration:read"}, ProofKeyThumbprint: proof.Thumbprint, RequiresConnectApproval: true})
	if err != nil {
		t.Fatal(err)
	}
	form := TokenExchangeForm(pending.Credential)
	form.Set("client_label", "test phone")
	form.Set("client_device_type", "mobile")
	w := call(mux, "POST", "/oauth/token", form.Encode(), "", "DPoP", raw)
	assertStatus(t, w, 403)
	if decodeBody(t, w)["code"] != "connect_approval_pending" {
		t.Fatal(w.Body.String())
	}
	links, err := s.ListPairings()
	if err != nil {
		t.Fatal(err)
	}
	if len(links) != 1 || links[0].ConnectDeviceRequest == nil || links[0].ConnectDeviceRequest.Client.Label != "test phone" {
		t.Fatal(links)
	}
	admin, err := s.Issue(IssueInput{Scopes: []string{"access:write"}})
	if err != nil {
		t.Fatal(err)
	}
	changes, stop := s.SubscribeChanges()
	defer stop()
	w = call(mux, "POST", "/api/auth/connect-devices/approve", jsonString(map[string]string{"pairingLinkId": pending.ID}), "Bearer "+admin.Token)
	expectChange(t, changes)
	assertStatus(t, w, 200)
	if decodeBody(t, w)["approved"] != true {
		t.Fatal(w.Body.String())
	}
	devices, err := s.ListConnectDevices()
	if err != nil || len(devices) != 1 || devices[0].VerificationCode != verificationCode(proof.Thumbprint) {
		t.Fatal(devices, err)
	}
	w = call(mux, "POST", "/oauth/token", form.Encode(), "", "DPoP", raw)
	assertStatus(t, w, 200)
	token := decodeBody(t, w)["access_token"].(string)
	_, c, err := s.verifySession(token, false)
	if err != nil {
		t.Fatal(err)
	}
	if c.Renewable != 0 {
		t.Fatal("Connect session became renewable")
	}
	second, err := s.CreatePairing(PairingInput{Subject: "cloud-connect", Scopes: []string{"orchestration:read"}, ProofKeyThumbprint: proof.Thumbprint})
	if err != nil {
		t.Fatal(err)
	}
	cloudClosed, adminClosed := 0, 0
	cloudRelease := s.TrackConnection(c.SessionID, func() { cloudClosed++ })
	defer cloudRelease()
	adminRelease := s.TrackConnection(admin.SessionID, func() { adminClosed++ })
	defer adminRelease()
	drainChanges(changes)
	w = call(mux, "POST", "/api/auth/connect-devices/revoke", jsonString(map[string]string{"proofKeyThumbprint": proof.Thumbprint}), "Bearer "+admin.Token)
	expectChange(t, changes)
	if cloudClosed != 1 || adminClosed != 0 {
		t.Fatal("device revocation closed wrong sockets", cloudClosed, adminClosed)
	}
	assertStatus(t, w, 200)
	if decodeBody(t, w)["revoked"] != true {
		t.Fatal(w.Body.String())
	}
	if _, _, err = s.verifySession(token, false); err == nil {
		t.Fatal("revoked device session survived")
	}
	w = call(mux, "POST", "/oauth/token", TokenExchangeForm(second.Credential).Encode(), "", "DPoP", raw)
	assertStatus(t, w, 401)
}

func TestCrossHandlePairingExchangeSerializes(t *testing.T) {
	s, _ := newTestService(t)
	other, err := New(s.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	p := pair(t, s, []string{"orchestration:read"})
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, service := range []*Service{s, other} {
		go func(current *Service) {
			<-start
			_, _, _, err := current.exchange(p.Credential, nil, "", Client{DeviceType: "unknown"}, false)
			results <- err
		}(service)
	}
	close(start)
	success := 0
	for range 2 {
		err := <-results
		if err == nil {
			success++
			continue
		}
		failure, ok := err.(*Error)
		if !ok || failure.Status != 401 {
			t.Fatalf("concurrent loser returned storage error: %v", err)
		}
	}
	if success != 1 {
		t.Fatalf("cross-handle exchange succeeded %d times", success)
	}
}

func TestDiscoveryAndUnsupportedFlows(t *testing.T) {
	s, mux := newTestService(t)
	w := call(mux, "GET", "/.well-known/oauth-authorization-server", "", "")
	assertStatus(t, w, 200)
	body := decodeBody(t, w)
	if body["issuer"] != "http://example.test" || body["token_endpoint"] != "http://example.test/oauth/mcp/token" {
		t.Fatal(body)
	}
	w = call(mux, "GET", "/.well-known/oauth-protected-resource/mcp", "", "")
	assertStatus(t, w, 200)
	if decodeBody(t, w)["resource"] != "http://example.test/mcp" {
		t.Fatal(w.Body.String())
	}
	w = call(mux, "POST", "/oauth/mcp/token", "", "")
	assertStatus(t, w, 404)
	admin, err := s.Issue(IssueInput{})
	if err != nil {
		t.Fatal(err)
	}
	w = call(mux, "POST", "/api/auth/connect-devices/approve", `{"pairingLinkId":"unknown"}`, "Bearer "+admin.Token)
	assertStatus(t, w, 200)
	if decodeBody(t, w)["approved"] != false {
		t.Fatal("approved nonexistent request")
	}
	w = call(mux, "GET", "/api/guest/session?share=unconfigured", "", "")
	assertStatus(t, w, 403)
}
