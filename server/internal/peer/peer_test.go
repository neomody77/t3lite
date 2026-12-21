package peer

import (
	"bufio"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"t3lite.local/server/internal/auth"
	"t3lite.local/server/internal/orchestration"
	"t3lite.local/server/internal/store"
)

type realm struct {
	s        *Service
	auth     *auth.Service
	engine   *orchestration.Engine
	root     string
	enabled  atomic.Bool
	settings chan struct{}
	mux      *http.ServeMux
	admin    *auth.Session
	ctx      context.Context
}

func newRealm(t *testing.T, id string) *realm {
	t.Helper()
	r := &realm{root: t.TempDir(), settings: make(chan struct{}, 1)}
	r.enabled.Store(true)
	db, err := store.Open(r.root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	r.engine = orchestration.New(db)
	r.auth, err = auth.New(auth.Config{BaseDir: r.root, EnvironmentID: id, BaseURL: "http://example.test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.auth.Close() })
	r.s, err = New(Config{BaseDir: r.root, EnvironmentID: id, Label: id, Engine: r.engine, Auth: r.auth, Settings: func() Object { return Object{"linkedEnvironmentsEnabled": r.enabled.Load()} }, SubscribeSettings: func() (<-chan struct{}, func()) { return r.settings, func() {} }, IsOwnLoopback: func(string) bool { return false }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.s.Close() })
	r.mux = http.NewServeMux()
	r.s.Register(r.mux)
	issued, err := r.auth.Issue(auth.IssueInput{})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "http://example.test/", nil)
	req.Header.Set("Authorization", "Bearer "+issued.Token)
	r.admin, err = r.auth.Authenticate(req)
	if err != nil {
		t.Fatal(err)
	}
	r.ctx = auth.WithSession(context.Background(), r.admin)
	return r
}
func (r *realm) setEnabled(enabled bool) {
	r.enabled.Store(enabled)
	select {
	case r.settings <- struct{}{}:
	default:
	}
}
func (r *realm) seedThread(t *testing.T, id string, count int) {
	t.Helper()
	_, err := r.engine.Store.Update(context.Background(), "", nil, func(tx *store.Tx) (any, error) {
		items, rows := []any{}, []any{}
		for i := 0; i < count; i++ {
			item := Object{"id": fmt.Sprintf("%s-item-%03d", id, i), "threadId": id, "runId": "run-" + id, "nodeId": "node-" + id, "providerThreadId": nil, "providerTurnId": nil, "nativeItemRef": nil, "parentItemId": nil, "ordinal": i, "status": "completed", "title": nil, "startedAt": orchestration.Now(), "completedAt": orchestration.Now(), "updatedAt": orchestration.Now(), "type": "system_notice", "message": "fixture text"}
			items = append(items, item)
			rows = append(rows, Object{"position": i, "visibility": "local", "sourceThreadId": id, "sourceItemId": item["id"], "item": item})
		}
		p := Object{"thread": Object{"id": id, "projectId": "project", "title": id, "deletedAt": nil, "archivedAt": nil, "linkOrigin": nil}, "turnItems": items, "visibleTurnItems": rows, "messages": []any{}, "runs": []any{}, "updatedAt": orchestration.Now()}
		return nil, tx.Put("thread", id, p)
	})
	if err != nil {
		t.Fatal(err)
	}
}
func (r *realm) appendItem(t *testing.T, thread, id string) {
	t.Helper()
	_, err := r.engine.Store.Update(context.Background(), "", nil, func(tx *store.Tx) (any, error) {
		p, err := tx.Get("thread", thread)
		if err != nil {
			return nil, err
		}
		item := Object{"id": id, "threadId": thread, "type": "system_notice", "message": id}
		p["turnItems"] = append(arr(p["turnItems"]), item)
		p["visibleTurnItems"] = append(arr(p["visibleTurnItems"]), Object{"position": len(arr(p["visibleTurnItems"])), "visibility": "local", "sourceThreadId": thread, "sourceItemId": id, "item": item})
		if err = emitPeerItem(tx, thread, item); err != nil {
			return nil, err
		}
		return nil, tx.Put("thread", thread, p)
	})
	if err != nil {
		t.Fatal(err)
	}
}

type oauthFixture struct {
	realm                                                 *realm
	server                                                *httptest.Server
	mu                                                    sync.Mutex
	environmentID                                         string
	protocol                                              int
	capabilities                                          map[string]bool
	pairingCode, redirect, scopeOverride                  string
	oauthMissing                                          bool
	threadHandler                                         http.Handler
	registers, decisions, tokens, revokes, authenticated  int
	state, challenge, clientID, clientName, access, token string
}

func startOAuthPeer(t *testing.T, r *realm) *oauthFixture {
	t.Helper()
	f := &oauthFixture{realm: r, environmentID: r.s.cfg.EnvironmentID, protocol: 2, pairingCode: "FIXTURE-PAIRING-CODE", capabilities: map[string]bool{"mcpModeLimitHeader": true, "linkFence": true, "linkThreadStream": true, "linkClientPairing": true, "linkPairingForLink": true}}
	f.server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.server.Close)
	return f
}
func (f *oauthFixture) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	id, protocol := f.environmentID, f.protocol
	caps := map[string]bool{}
	for key, value := range f.capabilities {
		caps[key] = value
	}
	missing, redirect := f.oauthMissing, f.redirect
	threadHandler := f.threadHandler
	if r.Header.Get("Authorization") != "" {
		f.authenticated++
	}
	f.mu.Unlock()
	if r.URL.Path == "/.well-known/t3/environment" {
		jsonResponse(w, 200, Object{"environmentId": id, "label": "Remote " + id, "platform": Object{"os": "linux", "arch": "arm64"}, "serverVersion": "fixture", "orchestrationProtocolVersion": protocol, "capabilities": caps})
		return
	}
	if threadHandler != nil && strings.HasPrefix(r.URL.Path, "/api/links/thread/") {
		threadHandler.ServeHTTP(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/oauth/mcp/") && missing {
		http.NotFound(w, r)
		return
	}
	if redirect != "" && strings.HasPrefix(r.URL.Path, "/oauth/mcp/") {
		http.Redirect(w, r, redirect, 307)
		return
	}
	switch r.URL.Path {
	case "/oauth/mcp/register":
		var p Object
		if json.NewDecoder(r.Body).Decode(&p) != nil {
			refusal(w, 400, "bad_json")
			return
		}
		uris := arr(p["redirect_uris"])
		if p["software_id"] != "t3code-peer-link" || len(uris) != 1 || uris[0] != redirectURI {
			refusal(w, 400, "bad_registration")
			return
		}
		f.mu.Lock()
		f.registers++
		f.clientID = "fixture-client"
		f.clientName = text(p["client_name"])
		f.mu.Unlock()
		jsonResponse(w, 201, Object{"client_id": "fixture-client", "client_name": p["client_name"], "redirect_uris": uris, "grant_types": []string{"authorization_code"}, "response_types": []string{"code"}, "token_endpoint_auth_method": "none"})
	case "/oauth/mcp/decision":
		var p Object
		if json.NewDecoder(r.Body).Decode(&p) != nil {
			refusal(w, 400, "bad_json")
			return
		}
		a, decision := obj(p["authorization"]), obj(p["decision"])
		f.mu.Lock()
		valid := a["client_id"] == f.clientID && a["code_challenge_method"] == "S256" && a["redirect_uri"] == redirectURI && a["resource"] == f.server.URL+"/mcp" && decision["code"] == f.pairingCode && decision["_tag"] == "pairing-code"
		if valid {
			f.decisions++
			f.state = text(a["state"])
			f.challenge = text(a["code_challenge"])
			f.access = text(decision["access"])
		}
		state := f.state
		f.mu.Unlock()
		if !valid {
			refusal(w, 400, "pairing_rejected")
			return
		}
		jsonResponse(w, 200, Object{"redirectTo": redirectURI + "?" + url.Values{"code": {"fixture-code"}, "state": {state}, "iss": {f.server.URL}}.Encode()})
	case "/oauth/mcp/token":
		_ = r.ParseForm()
		digest := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		f.mu.Lock()
		valid := r.PostForm.Get("grant_type") == "authorization_code" && r.PostForm.Get("client_id") == f.clientID && r.PostForm.Get("redirect_uri") == redirectURI && r.PostForm.Get("resource") == f.server.URL+"/mcp" && r.PostForm.Get("code") == "fixture-code" && base64.RawURLEncoding.EncodeToString(digest[:]) == f.challenge
		access, label, override := f.access, f.clientName, f.scopeOverride
		if valid {
			f.tokens++
		}
		f.mu.Unlock()
		if !valid {
			refusal(w, 400, "pkce_rejected")
			return
		}
		issued, err := f.realm.auth.IssuePeerSession(access, label)
		if err != nil {
			refusal(w, 500, "fixture_issue_failed")
			return
		}
		f.mu.Lock()
		f.token = issued.Token
		f.mu.Unlock()
		grant, _ := scopes(access)
		scope := strings.Join(grant, " ")
		if override != "" {
			scope = override
		}
		jsonResponse(w, 200, Object{"access_token": issued.Token, "token_type": "Bearer", "expires_in": 3600, "scope": scope})
	case "/oauth/mcp/revoke":
		_ = r.ParseForm()
		req := httptest.NewRequest("GET", "http://example.test/mcp", nil)
		req.Header.Set("Authorization", "Bearer "+r.PostForm.Get("token"))
		session, err := f.realm.auth.AuthenticatePeer(req)
		if err == nil {
			_, _ = f.realm.auth.Revoke(session.SessionID)
		}
		f.mu.Lock()
		f.revokes++
		f.mu.Unlock()
		w.WriteHeader(200)
	default:
		f.realm.mux.ServeHTTP(w, r)
	}
}
func linkRealFixture(t *testing.T, source *realm, remote *oauthFixture, access string) Link {
	t.Helper()
	value, err := source.s.Dispatch(source.ctx, "peerLinks.link", Object{"url": remote.server.URL, "pairingCode": remote.pairingCode, "access": access, "expectedEnvironmentId": remote.realm.s.cfg.EnvironmentID})
	if err != nil {
		t.Fatal(err)
	}
	return value.(Link)
}
func callHTTP(handler http.Handler, method, path, token string, body Object, headers ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "http://example.test"+path, strings.NewReader(string(jsonValue(body))))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	return w
}
func requireStatus(t *testing.T, w *httptest.ResponseRecorder, status int) {
	t.Helper()
	if w.Code != status {
		t.Fatalf("status %d want %d body %s", w.Code, status, w.Body.String())
	}
}
func decodeResponse(t *testing.T, w *httptest.ResponseRecorder) Object {
	t.Helper()
	var out Object
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}
func requirePeerReason(t *testing.T, err error, tag, reason string) {
	t.Helper()
	var e *Error
	if !errors.As(err, &e) || e.Tag != tag || e.Reason != reason {
		t.Fatalf("want %s/%s got %v", tag, reason, err)
	}
}

func TestPKCELinkingSafeStorageListingAndUnlink(t *testing.T) {
	source, target := newRealm(t, "source"), newRealm(t, "target")
	remote := startOAuthPeer(t, target)
	linked := linkRealFixture(t, source, remote, "full-access")
	if linked.EnvironmentID != "target" || linked.Access != "full-access" {
		t.Fatal(linked)
	}
	remote.mu.Lock()
	counts := []int{remote.registers, remote.decisions, remote.tokens}
	token := remote.token
	challenge := remote.challenge
	remote.mu.Unlock()
	for _, count := range counts {
		if count != 1 {
			t.Fatal("PKCE stage not exercised", counts)
		}
	}
	if len(challenge) != 43 {
		t.Fatal("invalid challenge")
	}
	listed, err := source.s.Dispatch(source.ctx, "peerLinks.list", Object{})
	if err != nil {
		t.Fatal(err)
	}
	encoded := string(jsonValue(listed))
	if strings.Contains(encoded, token) || strings.Contains(encoded, "secretName") || strings.Contains(encoded, remote.pairingCode) {
		t.Fatal("listing exposes credentials")
	}
	if !strings.Contains(encoded, `"status":"reachable"`) {
		t.Fatal(encoded)
	}
	names, err := source.s.Dispatch(source.ctx, "peerLinks.names", Object{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(jsonValue(names)), "urls") {
		t.Fatal("names expose routes")
	}
	stored, err := source.s.get(source.ctx, "target")
	if err != nil {
		t.Fatal(err)
	}
	path, err := source.s.secretPath(stored.SecretName)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal(info, err)
	}
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != token {
		t.Fatal("secret format not compatible", err)
	}
	var record Object
	_ = source.engine.Store.View(source.ctx, func(tx *store.Tx) error { record, err = tx.Get("peer-link", "target"); return err })
	if strings.Contains(string(jsonValue(record)), token) {
		t.Fatal("database stores raw token")
	}
	result, err := source.s.Dispatch(source.ctx, "peerLinks.unlink", Object{"environmentId": "target"})
	if err != nil {
		t.Fatal(err)
	}
	if obj(result)["removed"] != true || obj(result)["endedThere"] != true {
		t.Fatal(result)
	}
	if _, err = os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unlinked secret retained")
	}
	remote.mu.Lock()
	revokes := remote.revokes
	remote.mu.Unlock()
	if revokes != 1 {
		t.Fatal("remote session not revoked")
	}
}
func TestLinkRefusesWrongIdentityProtocolPermissionsAndRedirect(t *testing.T) {
	for _, kind := range []string{"identity", "protocol", "fence", "permissions", "missing_oauth", "redirect"} {
		t.Run(kind, func(t *testing.T) {
			source, target := newRealm(t, "source"), newRealm(t, "target")
			remote := startOAuthPeer(t, target)
			var exfil atomic.Int32
			destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { exfil.Add(1); w.WriteHeader(200) }))
			defer destination.Close()
			remote.mu.Lock()
			switch kind {
			case "identity":
				remote.environmentID = "wrong"
			case "protocol":
				remote.protocol = 1
			case "fence":
				remote.capabilities["linkFence"] = false
			case "permissions":
				remote.scopeOverride = "orchestration:read terminal:operate"
			case "missing_oauth":
				remote.oauthMissing = true
			case "redirect":
				remote.redirect = destination.URL
			}
			remote.mu.Unlock()
			_, err := source.s.Link(source.ctx, CreateInput{URL: remote.server.URL, PairingCode: remote.pairingCode, Access: "read-only", ExpectedEnvironmentID: "target"})
			if err == nil {
				t.Fatal("invalid peer linked")
			}
			if strings.Contains(err.Error(), remote.pairingCode) {
				t.Fatal("error exposes pairing code")
			}
			if exfil.Load() != 0 {
				t.Fatal("OAuth redirect followed")
			}
			rows, e := source.s.all(source.ctx)
			if e != nil || len(rows) != 0 {
				t.Fatal("failed link stored as successful", rows, e)
			}
			if contains([]string{"identity", "protocol", "fence"}, kind) {
				remote.mu.Lock()
				registers := remote.registers
				remote.mu.Unlock()
				if registers != 0 {
					t.Fatal("credentials sent before identity/protocol verification")
				}
			}
		})
	}
}
func TestPeerOriginPolicyAndAuthScope(t *testing.T) {
	source := newRealm(t, "source")
	for _, raw := range []string{"http://192.168.10.2", "ftp://127.0.0.1", "garbage"} {
		if _, err := source.s.Link(source.ctx, CreateInput{URL: raw, PairingCode: "fixture-code", Access: "read-only"}); err == nil {
			t.Fatal("unsafe origin accepted")
		}
	}
	for _, raw := range []string{"http://127.0.0.1:42/path?secret=hidden#x", "http://100.64.10.20", "http://sample.ts.net", "https://peer.example.test"} {
		origin, err := peerOrigin(raw)
		if err != nil || strings.Contains(origin, "secret") || strings.Contains(origin, "#") {
			t.Fatal(origin, err)
		}
	}
	read, err := source.auth.Issue(auth.IssueInput{Scopes: []string{"orchestration:read"}})
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest("GET", "http://example.test/", nil)
	request.Header.Set("Authorization", "Bearer "+read.Token)
	session, err := source.auth.Authenticate(request)
	if err != nil {
		t.Fatal(err)
	}
	ctx := auth.WithSession(context.Background(), session)
	if _, err = source.s.Dispatch(ctx, "peerLinks.list", Object{}); err == nil {
		t.Fatal("read-only caller listed link metadata")
	}
	if _, err = source.s.Dispatch(ctx, "peerLinks.names", Object{}); err != nil {
		t.Fatal(err)
	}
	if _, err = source.s.Dispatch(ctx, "peerLinks.link", Object{}); err == nil {
		t.Fatal("read-only caller managed links")
	}
}
func TestIdentityIsRecheckedBeforeBearerOrRevocation(t *testing.T) {
	source, target := newRealm(t, "source"), newRealm(t, "target")
	remote := startOAuthPeer(t, target)
	linkRealFixture(t, source, remote, "full-access")
	remote.mu.Lock()
	remote.environmentID = "different"
	before := remote.authenticated
	remote.mu.Unlock()
	result, err := source.s.Dispatch(source.ctx, "peerLinks.pairClient", Object{"environmentId": "target"})
	if err != nil || obj(result)["reason"] != "unreachable" {
		t.Fatal(result, err)
	}
	_, err = source.s.Dispatch(source.ctx, "peerLinks.threadItem", Object{"environmentId": "target", "threadId": "one", "itemId": "item"})
	requirePeerReason(t, err, "PeerLinkThreadReadError", "unreachable")
	unlinked, err := source.s.Unlink(source.ctx, "target")
	if err != nil || unlinked["endedThere"] != false {
		t.Fatal(unlinked, err)
	}
	remote.mu.Lock()
	after := remote.authenticated
	remote.mu.Unlock()
	if before != after {
		t.Fatal("bearer sent to changed identity")
	}
}
func TestPeerOnlyClientPairingAndSessionAudience(t *testing.T) {
	r := newRealm(t, "target")
	normal, err := r.auth.Issue(auth.IssueInput{})
	if err != nil {
		t.Fatal(err)
	}
	payload := Object{"scopes": []string{"orchestration:read"}, "clientLabel": "phone"}
	w := callHTTP(r.mux, "POST", "/api/peer-link/client-pairing", normal.Token, payload)
	requireStatus(t, w, 401)
	full, err := r.auth.IssuePeerSession("full-access", "T3Lite · source")
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "http://example.test/api/auth/websocket-ticket", nil)
	req.Header.Set("Authorization", "Bearer "+full.Token)
	if _, err = r.auth.Authenticate(req); err == nil {
		t.Fatal("peer session accepted by ordinary auth")
	}
	w = callHTTP(r.mux, "POST", "/api/peer-link/client-pairing", full.Token, payload, "Origin", "")
	requireStatus(t, w, 403)
	narrow, err := r.auth.IssuePeerSession("read-only", "read peer")
	if err != nil {
		t.Fatal(err)
	}
	w = callHTTP(r.mux, "POST", "/api/peer-link/client-pairing", narrow.Token, payload)
	requireStatus(t, w, 403)
	w = callHTTP(r.mux, "POST", "/api/peer-link/client-pairing", full.Token, payload)
	requireStatus(t, w, 200)
	body := decodeResponse(t, w)
	expiry, err := time.Parse(time.RFC3339Nano, text(body["expiresAt"]))
	if err != nil || time.Until(expiry) > 3*time.Minute || time.Until(expiry) < 170*time.Second {
		t.Fatal(expiry, err)
	}
	form := auth.TokenExchangeForm(text(body["credential"]))
	authMux := http.NewServeMux()
	r.auth.Register(authMux)
	exchange := httptest.NewRequest("POST", "http://example.test/oauth/token", strings.NewReader(form.Encode()))
	exchange.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response := httptest.NewRecorder()
	authMux.ServeHTTP(response, exchange)
	requireStatus(t, response, 200)
	access := decodeResponse(t, response)
	token := text(access["access_token"])
	req.Header.Set("Authorization", "Bearer "+token)
	if err = r.auth.Authorize(req, "orchestration:read"); err != nil {
		t.Fatal(err)
	}
	if err = r.auth.Authorize(req, "providers:manage"); err == nil {
		t.Fatal("client pairing widened grant")
	}
	w = callHTTP(r.mux, "POST", "/api/peer-link/client-pairing", full.Token, Object{"scopes": []string{}, "clientLabel": "link client", "link": Object{"access": "read-only"}})
	requireStatus(t, w, 200)
	r.setEnabled(false)
	w = callHTTP(r.mux, "POST", "/api/peer-link/client-pairing", full.Token, payload)
	requireStatus(t, w, 403)
}

type streamResult struct {
	item Object
	err  error
}

func readSSE(body io.ReadCloser) <-chan streamResult {
	out := make(chan streamResult, 16)
	go func() {
		defer close(out)
		scanner := bufio.NewScanner(body)
		scanner.Buffer(make([]byte, 4096), 8<<20)
		for scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(line, "data: ") {
				var item Object
				if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &item); err != nil {
					out <- streamResult{err: err}
					return
				}
				out <- streamResult{item: item}
			}
		}
		out <- streamResult{err: scanner.Err()}
	}()
	return out
}
func nextStream(t *testing.T, events <-chan streamResult) Object {
	t.Helper()
	select {
	case result, open := <-events:
		if !open || result.err != nil || result.item == nil {
			t.Fatalf("stream ended: %v", result.err)
		}
		return result.item
	case <-time.After(3 * time.Second):
		t.Fatal("stream fixture timed out")
		return nil
	}
}
func openThreadStream(t *testing.T, server, token, thread string) (*http.Response, <-chan streamResult) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, "GET", server+"/api/links/thread/stream?thread="+url.QueryEscape(thread), nil)
	req.Header.Set("Authorization", "Bearer "+token)
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != 200 {
		body, _ := io.ReadAll(response.Body)
		response.Body.Close()
		t.Fatalf("stream status=%d body=%s", response.StatusCode, body)
	}
	t.Cleanup(func() { response.Body.Close() })
	return response, readSSE(response.Body)
}
func TestLocalThreadRelayBoundsIsolationHistoryAndImmediateRevoke(t *testing.T) {
	r := newRealm(t, "target")
	r.seedThread(t, "one", 700)
	r.seedThread(t, "other", 1)
	server := httptest.NewServer(r.mux)
	defer server.Close()
	peer, err := r.auth.IssuePeerSession("read-only", "peer")
	if err != nil {
		t.Fatal(err)
	}
	_, events := openThreadStream(t, server.URL, peer.Token, "one")
	snapshot := nextStream(t, events)
	p := obj(snapshot["projection"])
	if snapshot["kind"] != "snapshot" || len(arr(p["visibleTurnItems"])) != 600 || snapshot["hasMoreHistory"] != true {
		t.Fatal("invalid bounded snapshot")
	}
	if strings.Contains(string(jsonValue(snapshot)), "other-item") {
		t.Fatal("unrelated thread leaked")
	}
	cursor := text(snapshot["historyCursor"])
	w := callHTTP(r.mux, "GET", "/api/links/thread/history?thread=one&cursor="+url.QueryEscape(cursor), peer.Token, nil)
	requireStatus(t, w, 200)
	history := decodeResponse(t, w)
	if len(arr(history["items"])) != 100 || history["hasMoreHistory"] != false {
		t.Fatal("bad history window")
	}
	w = callHTTP(r.mux, "GET", "/api/links/thread/history?thread=other&cursor="+url.QueryEscape(cursor), peer.Token, nil)
	requireStatus(t, w, 500)
	w = callHTTP(r.mux, "GET", "/api/links/thread/item?thread=one&item=other-item-000", peer.Token, nil)
	requireStatus(t, w, 200)
	if decodeResponse(t, w)["item"] != nil {
		t.Fatal("item from another thread leaked")
	}
	r.appendItem(t, "other", "foreign-event")
	r.appendItem(t, "one", "allowed-event")
	event := nextStream(t, events)
	if text(obj(event["event"])["threadId"]) != "one" || text(obj(obj(event["event"])["payload"])["id"]) != "allowed-event" {
		t.Fatal("wrong thread event", event)
	}
	if _, err = r.auth.Revoke(peer.SessionID); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-events:
		if result.item != nil {
			t.Fatal("revoked stream emitted item", result.item)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("revoke did not immediately close stream")
	}
}
func TestOutboundThreadRelayExpiryPairingAndReconnect(t *testing.T) {
	source, target := newRealm(t, "source"), newRealm(t, "target")
	target.seedThread(t, "one", 650)
	remote := startOAuthPeer(t, target)
	linkRealFixture(t, source, remote, "full-access")
	ctx, cancel := context.WithCancel(source.ctx)
	defer cancel()
	items := make(chan Object, 16)
	done := make(chan error, 1)
	go func() {
		done <- source.s.Subscribe(ctx, "peerLinks.subscribeThread", Object{"environmentId": "target", "threadId": "one"}, func(item Object) error { items <- item; return nil })
	}()
	var snapshot Object
	select {
	case snapshot = <-items:
	case err := <-done:
		t.Fatal(err)
	case <-time.After(3 * time.Second):
		t.Fatal("relay did not open")
	}
	if snapshot["kind"] != "snapshot" {
		t.Fatal(snapshot)
	}
	history, err := source.s.Dispatch(source.ctx, "peerLinks.threadHistoryPage", Object{"environmentId": "target", "threadId": "one", "cursor": snapshot["historyCursor"]})
	if err != nil || len(arr(obj(history)["items"])) != 50 {
		t.Fatal(history, err)
	}
	item, err := source.s.Dispatch(source.ctx, "peerLinks.threadItem", Object{"environmentId": "target", "threadId": "one", "itemId": "one-item-649"})
	if err != nil || obj(obj(item)["item"])["id"] != "one-item-649" {
		t.Fatal(item, err)
	}
	pairing, err := source.s.Dispatch(source.ctx, "peerLinks.pairClient", Object{"environmentId": "target"})
	if err != nil || obj(pairing)["type"] != "credential" || text(obj(pairing)["credential"]) == "" {
		t.Fatal(pairing, err)
	}
	linkPairing, err := source.s.Dispatch(source.ctx, "peerLinks.pairLink", Object{"environmentId": "target", "access": "read-only"})
	if err != nil || obj(linkPairing)["type"] != "credential" {
		t.Fatal(linkPairing, err)
	}
	stored, err := source.s.get(source.ctx, "target")
	if err != nil || time.Until(stored.ExpiresAt) < 29*24*time.Hour {
		t.Fatal("peer renewal not recorded", stored.ExpiresAt, err)
	}
	target.appendItem(t, "one", "relay-event")
	select {
	case event := <-items:
		if obj(obj(event["event"])["payload"])["id"] != "relay-event" {
			t.Fatal(event)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("live event not relayed")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("cancelled relay stayed open")
	}
	// A new subscription probes again and obtains its own snapshot and response.
	nextCtx, nextCancel := context.WithCancel(source.ctx)
	defer nextCancel()
	reconnected := make(chan Object, 1)
	nextDone := make(chan error, 1)
	go func() {
		nextDone <- source.s.Subscribe(nextCtx, "peerLinks.subscribeThread", Object{"environmentId": "target", "threadId": "one"}, func(item Object) error { reconnected <- item; return nil })
	}()
	select {
	case <-reconnected:
	case err := <-nextDone:
		t.Fatal(err)
	case <-time.After(3 * time.Second):
		t.Fatal("relay could not reconnect")
	}
	_, err = source.s.Unlink(source.ctx, "target")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-nextDone:
	case <-time.After(3 * time.Second):
		t.Fatal("unlink did not close owned relay")
	}
}
func TestAuthPeerRenewalUsesRowDeadlineAndRevocation(t *testing.T) {
	r := newRealm(t, "target")
	issued, err := r.auth.IssuePeerSession("approval-required", "fixture peer")
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(r.root, "userdata", "statev2.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`UPDATE auth_sessions SET expires_at=? WHERE session_id=?`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano), issued.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "http://example.test/api/links/thread/item", nil)
	req.Header.Set("Authorization", "Bearer "+issued.Token)
	session, err := r.auth.AuthenticatePeer(req)
	if err != nil || auth.PeerAccess(session) != "approval-required" || time.Until(session.ExpiresAt) < 29*24*time.Hour {
		t.Fatal(session, err)
	}
	if _, err = r.auth.Revoke(issued.SessionID); err != nil {
		t.Fatal(err)
	}
	if _, err = r.auth.AuthenticatePeer(req); err == nil {
		t.Fatal("revoked peer renewed")
	}
}
