package auth

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"
	"time"
)

func publicProof(t *testing.T, key *ecdsa.PrivateKey, method, htu, token, jti string) string {
	t.Helper()
	encode := func(v any) string { return base64.RawURLEncoding.EncodeToString([]byte(jsonString(v))) }
	header := map[string]any{"typ": "dpop+jwt", "alg": "ES256", "jwk": map[string]string{"kty": "EC", "crv": "P-256", "x": base64.RawURLEncoding.EncodeToString(key.X.FillBytes(make([]byte, 32))), "y": base64.RawURLEncoding.EncodeToString(key.Y.FillBytes(make([]byte, 32)))}}
	payload := map[string]any{"htm": method, "htu": htu, "jti": jti, "iat": time.Now().Unix()}
	if token != "" {
		hash := sha256.Sum256([]byte(token))
		payload["ath"] = base64.RawURLEncoding.EncodeToString(hash[:])
	}
	input := encode(header) + "." + encode(payload)
	digest := sha256.Sum256([]byte(input))
	r, s, err := ecdsa.Sign(rand.Reader, key, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	signature := append(r.FillBytes(make([]byte, 32)), s.FillBytes(make([]byte, 32))...)
	return input + "." + base64.RawURLEncoding.EncodeToString(signature)
}
func TestCanonicalOriginStrictPublicConfiguration(t *testing.T) {
	for _, test := range []struct{ input, want string }{{"https://Public.Example.test:443/", "https://public.example.test"}, {"http://EXAMPLE.test:80", "http://example.test"}, {"http://10.0.2.2:49200", "http://10.0.2.2:49200"}, {"https://[::1]:9443/", "https://[::1]:9443"}, {"http://127.0.0.1:0", "http://127.0.0.1:0"}} {
		t.Run(test.input, func(t *testing.T) {
			got, err := CanonicalOrigin(test.input)
			if err != nil || got != test.want {
				t.Fatalf("origin=%q want=%q err=%v", got, test.want, err)
			}
		})
	}
	for _, raw := range []string{"", " https://example.test", "https://example.test ", "https://user:fixture@example.test", "https://user@example.test", "https://example.test/path", "https://example.test//", "https://example.test/%2f", "https://example.test?", "https://example.test?key=fixture", "https://example.test#", "https://example.test#fragment", "ftp://example.test", "javascript:example", "//example.test", "https://example.test:", "https://example.test:65536", "https://example.test:-1", "https://example.test:abc", "https://:443", "http://[invalid]", "http://[::1%25zone]", "https://example.test\\other", "https://exa_mple.test"} {
		t.Run("reject-"+raw, func(t *testing.T) {
			if got, err := CanonicalOrigin(raw); err == nil {
				t.Fatalf("accepted invalid origin %q as %q", raw, got)
			}
		})
	}
	for _, raw := range []string{"https://example.test/path", "https://example.test?", "https://user:fixture@example.test", "https://example.test#"} {
		t.Run("new-reject-"+raw, func(t *testing.T) {
			s, err := New(Config{BaseDir: t.TempDir(), EnvironmentID: "fixture", BaseURL: raw})
			if err == nil {
				s.Close()
				t.Fatal("New silently discarded invalid configured URL components")
			}
		})
	}
}
func TestPublicOriginTLSReverseProxyDPoPAndCookies(t *testing.T) {
	mux := http.NewServeMux()
	backend := httptest.NewServer(mux)
	defer backend.Close()
	target, _ := url.Parse(backend.URL)
	proxy := httputil.NewSingleHostReverseProxy(target)
	director := proxy.Director
	proxy.Director = func(r *http.Request) {
		director(r)
		r.Host = target.Host
		r.Header.Set("Forwarded", "proto=http;host=untrusted.example.test")
		r.Header.Set("X-Forwarded-Host", "untrusted.example.test")
		r.Header.Set("X-Forwarded-Proto", "http")
	}
	public := httptest.NewTLSServer(proxy)
	defer public.Close()
	s, err := New(Config{BaseDir: t.TempDir(), EnvironmentID: "public-fixture", BaseURL: public.URL, TrustedOrigins: []string{"https://trusted-browser.example.test"}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.Register(mux)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	client := public.Client()
	request := func(method, path, body, authorization, proof, origin, cookie string) (int, http.Header, map[string]any) {
		t.Helper()
		req, e := http.NewRequest(method, public.URL+path, strings.NewReader(body))
		if e != nil {
			t.Fatal(e)
		}
		req.Header.Set("Content-Type", "application/json")
		if path == "/oauth/token" {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		if authorization != "" {
			req.Header.Set("Authorization", authorization)
		}
		if proof != "" {
			req.Header.Set("DPoP", proof)
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if cookie != "" {
			req.Header.Set("Cookie", cookie)
		}
		response, e := client.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		defer response.Body.Close()
		var v map[string]any
		if e = json.NewDecoder(response.Body).Decode(&v); e != nil {
			t.Fatal(e)
		}
		return response.StatusCode, response.Header, v
	}
	pairing := pair(t, s, []string{"orchestration:read"})
	form := TokenExchangeForm(pairing.Credential)
	status, headers, body := request("POST", "/oauth/token", form.Encode(), "", publicProof(t, key, "POST", public.URL+"/oauth/token", "", "bootstrap"), "", "")
	if status != 200 {
		t.Fatalf("public bootstrap status=%d body=%v", status, body)
	}
	if headers.Get("Cache-Control") != "no-store" {
		t.Fatal(headers)
	}
	token := body["access_token"].(string)
	for _, test := range []struct{ name, htu string }{{"host", "https://wrong.example.test/api/auth/websocket-ticket/rpc"}, {"scheme", strings.Replace(public.URL, "https:", "http:", 1) + "/api/auth/websocket-ticket/rpc"}, {"path", public.URL + "/api/auth/websocket-ticket/media"}, {"backend", backend.URL + "/api/auth/websocket-ticket/rpc"}, {"trusted-browser", "https://trusted-browser.example.test/api/auth/websocket-ticket/rpc"}} {
		t.Run(test.name, func(t *testing.T) {
			code, h, v := request("POST", "/api/auth/websocket-ticket/rpc", "", "DPoP "+token, publicProof(t, key, "POST", test.htu, token, test.name), "", "")
			if code != 401 || v["dpopFailureReason"] != "request_mismatch" || h.Get("WWW-Authenticate") != "DPoP" {
				t.Fatalf("status=%d header=%v body=%v", code, h, v)
			}
		})
	}
	valid := publicProof(t, key, "POST", public.URL+"/api/auth/websocket-ticket/rpc", token, "valid-ticket")
	status, _, body = request("POST", "/api/auth/websocket-ticket/rpc", "", "DPoP "+token, valid, "", "")
	if status != 200 {
		t.Fatalf("public ticket status=%d body=%v", status, body)
	}
	ticket := body["ticket"].(string)
	req := httptest.NewRequest("GET", backend.URL+"/ws?orchestrationProtocol=2&wsTicket="+url.QueryEscape(ticket)+"&dpop="+url.QueryEscape(publicProof(t, key, "GET", public.URL+"/ws", ticket, "socket")), nil)
	if _, err = s.AuthenticateWebSocket(req); err != nil {
		t.Fatal("public websocket proof failed", err)
	}
	if _, err = s.AuthenticateWebSocket(req); err == nil {
		t.Fatal("ticket proof replay accepted")
	}
	status, _, body = request("POST", "/api/auth/websocket-ticket/rpc", "", "DPoP "+token, valid, "", "")
	if status != 401 || body["dpopFailureReason"] != "replay" {
		t.Fatalf("proof replay status=%d body=%v", status, body)
	}
	form = TokenExchangeForm(token)
	form.Set("subject_token_type", AccessTokenType)
	status, _, body = request("POST", "/oauth/token", form.Encode(), "", publicProof(t, key, "POST", public.URL+"/oauth/token", "", "renew"), "", "")
	if status != 200 {
		t.Fatal("public renewal failed", status, body)
	}
	browserPair := pair(t, s, nil)
	status, headers, body = request("POST", "/api/auth/browser-session", jsonString(map[string]string{"credential": browserPair.Credential}), "", "", public.URL, "")
	if status != 200 {
		t.Fatal(status, body)
	}
	response := &http.Response{Header: headers}
	cookies := response.Cookies()
	if len(cookies) != 1 || !cookies[0].Secure || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteLaxMode {
		t.Fatalf("public HTTPS cookie options=%v", cookies)
	}
	cookie := cookies[0].Name + "=" + cookies[0].Value
	for _, test := range []struct {
		origin string
		want   int
	}{{public.URL, 200}, {"https://trusted-browser.example.test", 200}, {backend.URL, 200}, {"https://untrusted.example.test", 401}, {strings.Replace(public.URL, "https:", "http:", 1), 401}} {
		t.Run("cookie-"+test.origin, func(t *testing.T) {
			status, _, body := request("POST", "/api/auth/websocket-ticket/rpc", "", "", "", test.origin, cookie)
			if status != test.want {
				t.Fatal(status, body)
			}
		})
	}
	introspection, _, body := request("GET", "/api/auth/session", "", "DPoP "+token, publicProof(t, key, "GET", public.URL+"/api/auth/session", token, "session"), "", "")
	if introspection != 200 || body["authenticated"] != true {
		t.Fatal(introspection, body)
	}
	session, _, err := s.verifySession(token, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Revoke(session.SessionID); err != nil {
		t.Fatal(err)
	}
	status, _, body = request("POST", "/api/auth/websocket-ticket/rpc", "", "DPoP "+token, publicProof(t, key, "POST", public.URL+"/api/auth/websocket-ticket/rpc", token, "revoked"), "", "")
	if status != 401 {
		t.Fatal("revoked public bearer accepted", status, body)
	}
}
func TestDefaultLoopbackBrowserAliasKeepsCookieAndWebSocketAccess(t *testing.T) {
	mux := http.NewServeMux()
	backend := httptest.NewServer(mux)
	defer backend.Close()
	s, err := New(Config{BaseDir: t.TempDir(), EnvironmentID: "loopback-alias-fixture", BaseURL: backend.URL})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.Register(mux)
	alias := strings.Replace(backend.URL, "127.0.0.1", "localhost", 1)
	aliasURL, _ := url.Parse(alias)
	send := func(path, body, origin, cookie, authorization, proof string) *http.Response {
		t.Helper()
		req, e := http.NewRequest("POST", backend.URL+path, strings.NewReader(body))
		if e != nil {
			t.Fatal(e)
		}
		req.Host = aliasURL.Host
		req.Header.Set("Origin", origin)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Forwarded-Proto", "https")
		if cookie != "" {
			req.Header.Set("Cookie", cookie)
		}
		if authorization != "" {
			req.Header.Set("Authorization", authorization)
		}
		if proof != "" {
			req.Header.Set("DPoP", proof)
		}
		response, e := backend.Client().Do(req)
		if e != nil {
			t.Fatal(e)
		}
		return response
	}
	pairing := pair(t, s, nil)
	response := send("/api/auth/browser-session", jsonString(map[string]string{"credential": pairing.Credential}), alias, "", "", "")
	response.Body.Close()
	cookies := response.Cookies()
	if response.StatusCode != 200 || len(cookies) != 1 || cookies[0].Secure {
		t.Fatalf("localhost pairing status=%d count=%d", response.StatusCode, len(cookies))
	}
	cookie := cookies[0].Name + "=" + cookies[0].Value
	response = send("/api/auth/websocket-ticket/rpc", "", alias, cookie, "", "")
	var ticket Ticket
	decodeErr := json.NewDecoder(response.Body).Decode(&ticket)
	response.Body.Close()
	if response.StatusCode != 200 || decodeErr != nil || ticket.Ticket == "" {
		t.Fatalf("localhost ticket status=%d decode=%v", response.StatusCode, decodeErr)
	}
	upgrade := httptest.NewRequest("GET", alias+"/ws?orchestrationProtocol=2&wsTicket="+url.QueryEscape(ticket.Ticket), nil)
	upgrade.Header.Set("Origin", alias)
	if _, err = s.AuthenticateWebSocket(upgrade); err != nil {
		t.Fatal("localhost ticket upgrade failed", err)
	}
	upgrade = httptest.NewRequest("GET", alias+"/ws?orchestrationProtocol=2", nil)
	upgrade.Header.Set("Cookie", cookie)
	upgrade.Header.Set("Origin", alias)
	if _, err = s.AuthenticateWebSocket(upgrade); err != nil {
		t.Fatal("localhost cookie upgrade failed", err)
	}
	for _, origin := range []string{"http://localhost:1", strings.Replace(alias, "http:", "https:", 1)} {
		response = send("/api/auth/websocket-ticket/rpc", "", origin, cookie, "", "")
		response.Body.Close()
		if response.StatusCode != 401 {
			t.Fatalf("different localhost origin accepted: status=%d", response.StatusCode)
		}
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	paired := pair(t, s, []string{"orchestration:read"})
	token := exchangeHTTP(t, mux, paired.Credential, "DPoP", publicProof(t, key, "POST", backend.URL+"/oauth/token", "", "loopback-bootstrap"))
	response = send("/api/auth/websocket-ticket/rpc", "", alias, "", "DPoP "+token, publicProof(t, key, "POST", alias+"/api/auth/websocket-ticket/rpc", token, "alias-proof"))
	response.Body.Close()
	if response.StatusCode != 401 {
		t.Fatal("browser alias expanded DPoP origins")
	}
	response = send("/api/auth/websocket-ticket/rpc", "", alias, "", "DPoP "+token, publicProof(t, key, "POST", backend.URL+"/api/auth/websocket-ticket/rpc", token, "loopback-proof"))
	response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatal("configured loopback proof rejected")
	}
}

func TestExplicitAndroidHostAliasOriginOverLocalHTTP(t *testing.T) {
	const public = "http://10.0.2.2:49200"
	s, err := New(Config{BaseDir: t.TempDir(), EnvironmentID: "host-alias-fixture", BaseURL: public})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	mux := http.NewServeMux()
	s.Register(mux)
	backend := httptest.NewServer(mux)
	defer backend.Close()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	// The connection stays on httptest loopback; only the signed client URL uses the emulator alias.
	pairing := pair(t, s, []string{"orchestration:read"})
	req, err := http.NewRequest("POST", backend.URL+"/oauth/token", strings.NewReader(TokenExchangeForm(pairing.Credential).Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("DPoP", publicProof(t, key, "POST", public+"/oauth/token", "", "host-alias"))
	response, err := backend.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatalf("configured alias proof status=%d", response.StatusCode)
	}
}

func TestDirectTLSWithoutConfiguredOriginUsesActualTLS(t *testing.T) {
	s, err := New(Config{BaseDir: t.TempDir(), EnvironmentID: "direct-tls-fixture"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	mux := http.NewServeMux()
	s.Register(mux)
	server := httptest.NewTLSServer(mux)
	defer server.Close()
	client := server.Client()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pairing := pair(t, s, []string{"orchestration:read"})
	req, err := http.NewRequest("POST", server.URL+"/oauth/token", strings.NewReader(TokenExchangeForm(pairing.Credential).Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("DPoP", publicProof(t, key, "POST", server.URL+"/oauth/token", "", "direct-tls"))
	req.Header.Set("X-Forwarded-Proto", "http")
	response, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatalf("actual TLS proof status=%d", response.StatusCode)
	}
	browserPair := pair(t, s, nil)
	req, err = http.NewRequest("POST", server.URL+"/api/auth/browser-session", strings.NewReader(jsonString(map[string]string{"credential": browserPair.Credential})))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", server.URL)
	req.Header.Set("X-Forwarded-Proto", "http")
	response, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	cookies := response.Cookies()
	if response.StatusCode != 200 || len(cookies) != 1 || !cookies[0].Secure {
		t.Fatalf("actual TLS cookie status=%d count=%d", response.StatusCode, len(cookies))
	}
}

func TestNoConfiguredOriginIgnoresForwardedHeaders(t *testing.T) {
	s, err := New(Config{BaseDir: t.TempDir(), EnvironmentID: "direct-fixture"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	mux := http.NewServeMux()
	s.Register(mux)
	backend := httptest.NewServer(mux)
	defer backend.Close()
	client := backend.Client()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pairing := pair(t, s, []string{"orchestration:read"})
	form := TokenExchangeForm(pairing.Credential)
	send := func(htu, jti string) *http.Response {
		req, err := http.NewRequest("POST", backend.URL+"/oauth/token", strings.NewReader(form.Encode()))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("DPoP", publicProof(t, key, "POST", htu, "", jti))
		req.Header.Set("Forwarded", "proto=https;host=forged.example.test")
		req.Header.Set("X-Forwarded-Proto", "https")
		req.Header.Set("X-Forwarded-Host", "forged.example.test")
		response, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return response
	}
	for _, htu := range []string{"https://forged.example.test/oauth/token", strings.Replace(backend.URL, "http:", "https:", 1) + "/oauth/token"} {
		response := send(htu, htu)
		raw, _ := io.ReadAll(response.Body)
		response.Body.Close()
		if response.StatusCode != 401 || !strings.Contains(string(raw), `"dpopFailureReason":"request_mismatch"`) {
			t.Fatalf("forwarded origin accepted: status=%d body=%s", response.StatusCode, raw)
		}
	}
	response := send(backend.URL+"/oauth/token", "direct")
	raw, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatalf("direct origin failed status=%d body=%s", response.StatusCode, raw)
	}
	browserPair := pair(t, s, nil)
	for _, origin := range []string{"https://forged.example.test", strings.Replace(backend.URL, "http:", "https:", 1), backend.URL} {
		req, err := http.NewRequest("POST", backend.URL+"/api/auth/browser-session", strings.NewReader(jsonString(map[string]string{"credential": browserPair.Credential})))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", origin)
		req.Header.Set("X-Forwarded-Proto", "https")
		req.Header.Set("X-Forwarded-Host", "forged.example.test")
		reply, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(reply.Body)
		reply.Body.Close()
		want := 401
		if origin == backend.URL {
			want = 200
			cookies := reply.Cookies()
			if len(cookies) != 1 || cookies[0].Secure {
				t.Fatal("forged scheme set secure cookie", cookies)
			}
		}
		if reply.StatusCode != want {
			t.Fatalf("cookie origin=%s status=%d body=%s", origin, reply.StatusCode, raw)
		}
	}
}
