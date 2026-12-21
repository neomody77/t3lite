package host

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
	"t3lite.local/server/internal/auth"
	"t3lite.local/server/internal/compat"
)

type transportProofOracle struct {
	t   *testing.T
	in  *json.Encoder
	out *bufio.Scanner
}

func startTransportProofOracle(t *testing.T) *transportProofOracle {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, "node", filepath.Join("testdata", "multitransport-dpop-client.mjs"))
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var diagnostic bytes.Buffer
	cmd.Stderr = &diagnostic
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = in.Close(); cancel(); _ = cmd.Wait() })
	scanner := bufio.NewScanner(out)
	scanner.Buffer(make([]byte, 4096), 1<<20)
	return &transportProofOracle{t: t, in: json.NewEncoder(in), out: scanner}
}
func (o *transportProofOracle) ask(input Object) Object {
	o.t.Helper()
	if err := o.in.Encode(input); err != nil {
		o.t.Fatal("client oracle input failed")
	}
	if !o.out.Scan() {
		o.t.Fatal("original client proof oracle exited before response")
	}
	var result Object
	if json.Unmarshal(o.out.Bytes(), &result) != nil || result["error"] != nil {
		o.t.Fatal("original client proof oracle rejected test input")
	}
	return result
}
func (o *transportProofOracle) proof(key, method, target, token string) string {
	o.t.Helper()
	result := o.ask(Object{"key": key, "method": method, "url": target, "token": token})
	if result["verified"] != true {
		o.t.Fatal("original shared verifier did not accept original shared signer")
	}
	proof, _ := result["proof"].(string)
	if proof == "" {
		o.t.Fatal("client oracle omitted proof")
	}
	return proof
}

// This builds and runs mobile's actual internal/forward implementation under its
// own permitted Go internal import namespace. Only the Tailcat network dial is
// replaced by an owned loopback TCP dial, with no DERP or public networking.
func startActualMobileForward(t *testing.T, upstream string) string {
	t.Helper()
	_, source, _, _ := runtime.Caller(0)
	repo := filepath.Clean(filepath.Join(filepath.Dir(source), "../../.."))
	dir := t.TempDir()
	module := fmt.Sprintf("module github.com/t3tools/t3-tailcat/offlinefixture\n\ngo 1.27.4\n\nrequire github.com/t3tools/t3-tailcat v0.0.0\nreplace github.com/t3tools/t3-tailcat => %q\n", filepath.Join(repo, "packages/tailcat"))
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(module), 0600); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(filepath.Join(filepath.Dir(source), "testdata/tailcat-forward-fixture/main.go"))
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "main.go"), body, 0600); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(dir, "forward")
	build := exec.Command(filepath.Join(runtime.GOROOT(), "bin/go"), "build", "-mod=mod", "-o", binary, ".")
	build.Dir = dir
	build.Env = append(os.Environ(), "GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("offline actual-forward build failed: %v (diagnostic bytes %d)", err, len(output))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, binary, upstream)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Signal(syscall.SIGTERM); _ = cmd.Wait(); cancel() })
	var info struct {
		URL string `json:"url"`
	}
	if err = json.NewDecoder(stdout).Decode(&info); err != nil {
		t.Fatal("actual mobile forward fixture did not start")
	}
	return info.URL
}

func TestMultiTransportNativeDpopFlow(t *testing.T) {
	if os.Getenv("T3LITE_TS_ORACLE") != "1" {
		t.Skip("set T3LITE_TS_ORACLE=1 for original shared signer + actual mobile forward")
	}
	oracle := startTransportProofOracle(t)
	base := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "userdata"), 0700); err != nil {
		t.Fatal(err)
	}
	settings := `{"providerInstances":{"codex":{"driver":"codex","enabled":false,"config":{}},"claudeAgent":{"driver":"claudeAgent","enabled":false,"config":{}}}}`
	if err := os.WriteFile(filepath.Join(base, "userdata/settings.json"), []byte(settings), 0600); err != nil {
		t.Fatal(err)
	}
	// Mint a bound session before restarting the auth service with public HTTPS
	// configured. This is synthetic persistent state, never a real user's DB.
	legacy, err := auth.New(auth.Config{BaseDir: base, EnvironmentID: "multi-transport-fixture", BaseURL: "http://previous.fixture.test"})
	if err != nil {
		t.Fatal(err)
	}
	pairing, err := legacy.CreatePairing(auth.PairingInput{Scopes: auth.StandardScopes()})
	if err != nil {
		t.Fatal(err)
	}
	legacyMux := http.NewServeMux()
	legacy.Register(legacyMux)
	oldRequest := httptest.NewRequest("POST", "http://previous.fixture.test/oauth/token", strings.NewReader(auth.TokenExchangeForm(pairing.Credential).Encode()))
	oldRequest.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	oldRequest.Header.Set("DPoP", oracle.proof("existing", "POST", "http://previous.fixture.test/oauth/token", ""))
	oldResult := httptest.NewRecorder()
	legacyMux.ServeHTTP(oldResult, oldRequest)
	if oldResult.Code != 200 {
		t.Fatalf("old bound fixture exchange status=%d", oldResult.Code)
	}
	var oldBody Object
	if json.Unmarshal(oldResult.Body.Bytes(), &oldBody) != nil {
		t.Fatal("old fixture token response invalid")
	}
	oldToken, _ := oldBody["access_token"].(string)
	if oldToken == "" {
		t.Fatal("old fixture token missing")
	}
	if err = legacy.Close(); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	backend := httptest.NewServer(mux)
	defer backend.Close()
	target, _ := url.Parse(backend.URL)
	reverse := httputil.NewSingleHostReverseProxy(target)
	director := reverse.Director
	reverse.Director = func(r *http.Request) {
		director(r)
		r.Host = target.Host
		r.Header.Set("Forwarded", "proto=https;host=forged.fixture.test")
		r.Header.Set("X-Forwarded-Host", "forged.fixture.test")
		r.Header.Set("X-Forwarded-Proto", "https")
	}
	public := httptest.NewTLSServer(reverse)
	defer public.Close()
	streams := map[string]bool{}
	for method, info := range compat.RPCMethods() {
		streams[method] = info.Stream
	}
	app, err := New(context.Background(), Config{BaseDir: base, EnvironmentID: "multi-transport-fixture", BaseURL: public.URL, DirectHTTPOrigin: backend.URL, RPCScopes: compat.RPCScopes(), RPCStreams: streams})
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	mux.Handle("/", app.Handler())
	var hostMu sync.Mutex
	var forwardedHosts []string
	tailcat := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hostMu.Lock()
		forwardedHosts = append(forwardedHosts, r.Host)
		hostMu.Unlock()
		app.TailcatHandler().ServeHTTP(w, r)
	}))
	defer tailcat.Close()
	mobileURL := startActualMobileForward(t, tailcat.URL)

	type route struct {
		name, origin string
		client       *http.Client
	}
	routes := []route{{"https-public", public.URL, public.Client()}, {"actual-mobile-forward", mobileURL, http.DefaultClient}, {"bound-direct", backend.URL, http.DefaultClient}}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	request := func(route route, method, path, body, token, proof string, headers http.Header) (int, Object) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, route.origin+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if path == "/oauth/token" {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		} else {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("x-t3-orchestration-protocol", "2")
		if token != "" {
			req.Header.Set("Authorization", "DPoP "+token)
		}
		if proof != "" {
			req.Header.Set("DPoP", proof)
		}
		for k, vs := range headers {
			if strings.EqualFold(k, "Host") && len(vs) == 1 {
				req.Host = vs[0]
				continue
			}
			for _, v := range vs {
				req.Header.Add(k, v)
			}
		}
		response, err := route.client.Do(req)
		if err != nil {
			t.Fatal("owned transport HTTP request failed", err)
		}
		defer response.Body.Close()
		var value Object
		if json.NewDecoder(response.Body).Decode(&value) != nil {
			t.Fatalf("non-JSON owned response status=%d", response.StatusCode)
		}
		return response.StatusCode, value
	}
	checkWS := func(route route, token, key string) {
		t.Helper()
		code, body := request(route, "POST", "/api/auth/websocket-ticket/rpc", "", token, oracle.proof(key, "POST", route.origin+"/api/auth/websocket-ticket/rpc", token), nil)
		if code != 200 {
			t.Fatalf("WS ticket status=%d", code)
		}
		ticket, _ := body["ticket"].(string)
		if ticket == "" {
			t.Fatal("missing WS ticket")
		}
		u, _ := url.Parse(route.origin + "/ws")
		if u.Scheme == "https" {
			u.Scheme = "wss"
		} else {
			u.Scheme = "ws"
		}
		q := u.Query()
		q.Set("orchestrationProtocol", "2")
		q.Set("wsTicket", ticket)
		q.Set("dpop", oracle.proof(key, "GET", route.origin+"/ws?ignored=1#fragment", ticket))
		u.RawQuery = q.Encode()
		conn, _, err := websocket.Dial(ctx, u.String(), &websocket.DialOptions{HTTPClient: route.client})
		if err != nil {
			t.Fatal("owned DPoP WS upgrade failed")
		}
		defer conn.CloseNow()
		frame := Object{"_tag": "Request", "id": "transport-settings", "tag": "server.getSettings", "payload": Object{}, "headers": []any{}}
		raw, _ := json.Marshal(frame)
		if conn.Write(ctx, websocket.MessageText, raw) != nil {
			t.Fatal("authenticated RPC send failed")
		}
		_, raw, err = conn.Read(ctx)
		if err != nil {
			t.Fatal("authenticated RPC receive failed")
		}
		var response Object
		if json.Unmarshal(raw, &response) != nil {
			t.Fatal("invalid RPC frame")
		}
		exit, _ := response["exit"].(map[string]any)
		if response["_tag"] != "Exit" || exit["_tag"] != "Success" {
			t.Fatal("authenticated RPC did not succeed")
		}
		if oracle.ask(Object{"op": "validate-exit", "method": "server.getSettings", "exit": exit})["ok"] != true {
			t.Fatal("original RPC codec rejected authenticated result")
		}
	}
	for _, route := range routes {
		t.Run(route.name, func(t *testing.T) {
			code, body := request(route, "GET", "/api/auth/session", "", oldToken, oracle.proof("existing", "GET", route.origin+"/api/auth/session", oldToken), nil)
			if code != 200 || body["authenticated"] != true {
				t.Fatalf("persisted bound-session read status=%d authenticated=%v", code, body["authenticated"])
			}
			checkWS(route, oldToken, "existing")
			form := auth.TokenExchangeForm(oldToken)
			form.Set("subject_token_type", auth.AccessTokenType)
			code, body = request(route, "POST", "/oauth/token", form.Encode(), "", oracle.proof("existing", "POST", route.origin+"/oauth/token", ""), nil)
			if code != 200 || body["token_type"] != "DPoP" {
				t.Fatalf("persisted bound-session renew status=%d", code)
			}
			newPair, err := app.Auth.CreatePairing(auth.PairingInput{Scopes: auth.StandardScopes()})
			if err != nil {
				t.Fatal(err)
			}
			key := "fresh-" + route.name
			code, body = request(route, "POST", "/oauth/token", auth.TokenExchangeForm(newPair.Credential).Encode(), "", oracle.proof(key, "POST", route.origin+"/oauth/token", ""), nil)
			if code != 200 || body["token_type"] != "DPoP" {
				t.Fatalf("new pairing registration/token status=%d", code)
			}
			token, _ := body["access_token"].(string)
			if token == "" {
				t.Fatal("fresh transport token missing")
			}
			checkWS(route, token, key)
		})
	}
	// These requests exercise real HTTP authority, not a fabricated success-only
	// Host in a recorder. A foreign signed origin and spoofed forwarding headers
	// cannot opt the public listener into Tailcat's dynamic authority policy.
	for _, tc := range []struct {
		name                              string
		route                             route
		signedURL, method, key, hashToken string
		want                              string
	}{
		{"public-cannot-use-mobile-origin", routes[0], mobileURL + "/api/auth/websocket-ticket/rpc", "POST", "existing", oldToken, "request_mismatch"},
		{"mobile-actual-host-mismatch", routes[1], backend.URL + "/api/auth/websocket-ticket/rpc", "POST", "existing", oldToken, "request_mismatch"},
		{"mobile-foreign-host", routes[1], "http://foreign.fixture.test/api/auth/websocket-ticket/rpc", "POST", "existing", oldToken, "request_mismatch"},
		{"mobile-wrong-path", routes[1], mobileURL + "/api/auth/session", "POST", "existing", oldToken, "request_mismatch"},
		{"mobile-wrong-method", routes[1], mobileURL + "/api/auth/websocket-ticket/rpc", "GET", "existing", oldToken, "request_mismatch"},
		{"mobile-wrong-key", routes[1], mobileURL + "/api/auth/websocket-ticket/rpc", "POST", "other", oldToken, "key_mismatch"},
		{"mobile-wrong-token-hash", routes[1], mobileURL + "/api/auth/websocket-ticket/rpc", "POST", "existing", "unrelated-fixture-token", "token_mismatch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			headers := http.Header{"Forwarded": []string{"proto=http;host=" + strings.TrimPrefix(mobileURL, "http://")}, "X-Forwarded-Host": []string{strings.TrimPrefix(mobileURL, "http://")}, "X-Forwarded-Proto": []string{"http"}, "X-T3-Tailcat-Transport": []string{"true"}}
			code, body := request(tc.route, "POST", "/api/auth/websocket-ticket/rpc", "", oldToken, oracle.proof(tc.key, tc.method, tc.signedURL, tc.hashToken), headers)
			if code != 401 || body["dpopFailureReason"] != tc.want {
				t.Fatalf("status=%d reason=%v want=%s", code, body["dpopFailureReason"], tc.want)
			}
		})
	}
	proof := oracle.proof("existing", "POST", mobileURL+"/api/auth/websocket-ticket/rpc", oldToken)
	for i, want := range []int{200, 401} {
		code, body := request(routes[1], "POST", "/api/auth/websocket-ticket/rpc", "", oldToken, proof, nil)
		if code != want || (i == 1 && body["dpopFailureReason"] != "replay") {
			t.Fatalf("replay check status=%d want=%d", code, want)
		}
	}
	hostMu.Lock()
	hosts := append([]string(nil), forwardedHosts...)
	hostMu.Unlock()
	mobileOrigin, _ := url.Parse(mobileURL)
	if len(hosts) == 0 {
		t.Fatal("actual mobile forward carried no authenticated request")
	}
	for _, host := range hosts {
		if host != mobileOrigin.Host {
			t.Fatal("real forward changed the client gateway Host")
		}
	}
	for _, badHost := range []string{"127.0.0.1.evil.invalid:53123", "localhost.evil.invalid:53123", "127.0.0.2:53123", "127.0.0.1:0"} {
		t.Run("actual-forward-reject-host-"+badHost, func(t *testing.T) {
			code, body := request(routes[1], "POST", "/api/auth/websocket-ticket/rpc", "", oldToken,
				oracle.proof("existing", "POST", "http://"+badHost+"/api/auth/websocket-ticket/rpc", oldToken), http.Header{"Host": []string{badHost}})
			if code != 401 || body["dpopFailureReason"] != "request_mismatch" {
				t.Fatalf("malformed/lookalike actual authority status=%d reason=%v", code, body["dpopFailureReason"])
			}
		})
	}
	if report := os.Getenv("T3LITE_MULTITRANSPORT_REPORT"); report != "" {
		result := Object{"status": "PASS", "clientSigner": "original shared DpopProof.createProof + platform WebCrypto P256/Signature adapter + original shared verifier", "forward": "actual packages/tailcat/internal/forward byte splice; only transport dial replaced by owned local TCP", "routes": []string{"HTTPS public", "actual mobile random-port HTTP forward", "explicit bound direct HTTP"}, "persistedBoundSessionReadRenewAndRpc": true, "newPairingTokenAndRpc": true, "negativeOriginPathMethodKeyTokenAndReplay": true, "originalRpcExitCodec": true, "forwardedHostPreserved": true, "forwardedRequests": len(hosts), "malformedActualForwardAuthoritiesRejected": 4, "realDERPOrPhone": false}
		raw, _ := json.MarshalIndent(result, "", "  ")
		if os.WriteFile(report, raw, 0600) != nil {
			t.Fatal("cannot write non-secret fixture report")
		}
	}
}
