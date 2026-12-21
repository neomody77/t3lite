package auth

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestMultiTransportProofOriginPolicy(t *testing.T) {
	s, err := New(Config{BaseDir: t.TempDir(), EnvironmentID: "transport-fixture", BaseURL: "https://public.fixture.test", DirectHTTPOrigin: "http://127.0.0.1:49199", TrustedOrigins: []string{"https://browser.fixture.test"}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, requestURL, host, signedOrigin, signedPath, signedMethod string
		tailcat                                                        bool
		want                                                           int
	}{
		{"canonical-public", "http://127.0.0.1:49199/oauth/token", "", "https://public.fixture.test", "/oauth/token", "POST", false, 200},
		{"configured-direct", "http://127.0.0.1:49199/oauth/token", "", "http://127.0.0.1:49199", "/oauth/token", "POST", false, 200},
		{"tailcat-native-proxy", "http://127.0.0.1:53123/oauth/token", "", "http://127.0.0.1:53123", "/oauth/token", "POST", true, 200},
		{"tailcat-localhost", "http://localhost:53124/oauth/token", "", "http://localhost:53124", "/oauth/token", "POST", true, 200},
		{"tailcat-ipv6", "http://[::1]:53125/oauth/token", "", "http://[::1]:53125", "/oauth/token", "POST", true, 200},
		{"public-cannot-opt-in", "http://127.0.0.1:53123/oauth/token", "", "http://127.0.0.1:53123", "/oauth/token", "POST", false, 401},
		{"actual-host-mismatch", "http://127.0.0.1:53123/oauth/token", "", "http://127.0.0.1:53124", "/oauth/token", "POST", true, 401},
		{"direct-needs-actual-authority", "http://127.0.0.1:53123/oauth/token", "", "http://127.0.0.1:49199", "/oauth/token", "POST", false, 401},
		{"no-remote-host-alias", "http://other.fixture.test/oauth/token", "", "http://other.fixture.test", "/oauth/token", "POST", true, 401},
		{"not-browser-trusted-origin", "http://127.0.0.1:53123/oauth/token", "", "https://browser.fixture.test", "/oauth/token", "POST", true, 401},
		{"no-wildcard-loopback", "http://127.0.0.2:53123/oauth/token", "", "http://127.0.0.2:53123", "/oauth/token", "POST", true, 401},
		{"no-loopback-lookalike", "http://127.0.0.1.evil.invalid:53123/oauth/token", "", "http://127.0.0.1.evil.invalid:53123", "/oauth/token", "POST", true, 401},
		{"no-zero-port", "http://127.0.0.1:0/oauth/token", "", "http://127.0.0.1:0", "/oauth/token", "POST", true, 401},
		{"no-userinfo-host", "http://127.0.0.1:53123/oauth/token", "user@127.0.0.1:53123", "http://127.0.0.1:53123", "/oauth/token", "POST", true, 401},
		{"wrong-scheme", "http://127.0.0.1:53123/oauth/token", "", "https://127.0.0.1:53123", "/oauth/token", "POST", true, 401},
		{"wrong-path", "http://127.0.0.1:53123/oauth/token", "", "http://127.0.0.1:53123", "/api/auth/session", "POST", true, 401},
		{"wrong-method", "http://127.0.0.1:53123/oauth/token", "", "http://127.0.0.1:53123", "/oauth/token", "GET", true, 401},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proof := publicProof(t, key, tc.signedMethod, tc.signedOrigin+tc.signedPath, "", tc.name)
			r := httptest.NewRequest("POST", tc.requestURL, nil)
			if tc.host != "" {
				r.Host = tc.host
			}
			r.Header.Set("Forwarded", "proto=http;host=127.0.0.1:53123")
			r.Header.Set("X-Forwarded-Host", "127.0.0.1:53123")
			r.Header.Set("X-Forwarded-Proto", "http")
			r.Header.Set("X-T3-Tailcat-Transport", "true")
			h := http.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if _, e := s.checkProof(r, proof, "", ""); e != nil {
					w.WriteHeader(401)
					return
				}
				w.WriteHeader(200)
			}))
			if tc.tailcat {
				h = TailcatTransportHandler(h)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.want {
				t.Fatalf("status=%d want=%d", w.Code, tc.want)
			}
		})
	}
}

func TestDirectHTTPOriginRejectsUnboundOrNonHTTPConfiguration(t *testing.T) {
	for _, origin := range []string{"http://127.0.0.1:0", "https://127.0.0.1:49199", "http://user@127.0.0.1:49199", "http://127.0.0.1:49199/path", "http://127.0.0.1:49199?query"} {
		t.Run(origin, func(t *testing.T) {
			s, err := New(Config{BaseDir: t.TempDir(), EnvironmentID: "transport-fixture", DirectHTTPOrigin: origin})
			if err == nil {
				s.Close()
				t.Fatal("invalid direct origin accepted")
			}
		})
	}
}
