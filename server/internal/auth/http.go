package auth

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

func WriteError(w http.ResponseWriter, err error) {
	e, ok := err.(*Error)
	if !ok {
		e = internalError()
	}
	if e.Challenge != "" {
		w.Header().Set("WWW-Authenticate", e.Challenge)
	}
	writeJSON(w, e.Status, e)
}
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func readJSON(w http.ResponseWriter, r *http.Request, v any) error {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(v); err != nil {
		return invalidRequest("invalid_command")
	}
	var extra any
	if dec.Decode(&extra) != io.EOF {
		return invalidRequest("invalid_command")
	}
	return nil
}
func (s *Service) Descriptor() map[string]any {
	return map[string]any{"policy": s.policy, "bootstrapMethods": []string{"one-time-token"}, "sessionMethods": []string{"browser-session-cookie", "bearer-access-token", "dpop-access-token"}, "sessionCookieName": s.cookieName, "serverUpdateScope": "environment:maintain"}
}
func (s *Service) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/auth/session", s.handleSession)
	mux.HandleFunc("POST /api/auth/browser-session", s.handleBrowserSession)
	mux.HandleFunc("POST /oauth/token", s.handleToken)
	mux.Handle("POST /api/auth/websocket-ticket", s.Middleware(http.HandlerFunc(s.handleTicket)))
	mux.Handle("POST /api/auth/websocket-ticket/{use}", s.Middleware(http.HandlerFunc(s.handleTicket)))
	mux.Handle("POST /api/auth/pairing-token", s.Middleware(http.HandlerFunc(s.handlePairing)))
	mux.Handle("POST /api/auth/pairing-links/revoke", s.Middleware(http.HandlerFunc(s.handleRevokePairing)))
	mux.Handle("POST /api/auth/clients/revoke", s.Middleware(http.HandlerFunc(s.handleRevoke)))
	mux.Handle("POST /api/auth/clients/revoke-others", s.Middleware(http.HandlerFunc(s.handleRevokeOthers)))
	mux.Handle("POST /api/auth/connect-devices/approve", s.Middleware(http.HandlerFunc(s.handleApproveConnectDevice)))
	mux.Handle("POST /api/auth/connect-devices/revoke", s.Middleware(http.HandlerFunc(s.handleRevokeConnectDevice)))
	mux.HandleFunc("GET /.well-known/oauth-protected-resource", s.handleResourceMetadata)
	mux.HandleFunc("GET /.well-known/oauth-protected-resource/mcp", s.handleResourceMetadata)
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", s.handleAuthorizationMetadata)
	mux.HandleFunc("POST /api/guest/redeem", s.handleGuestRedeem)
	mux.HandleFunc("GET /api/guest/session", s.handleGuestSession)
}
func (s *Service) handleSession(w http.ResponseWriter, r *http.Request) {
	session, err := s.Authenticate(r)
	if err != nil {
		if _, ok := err.(*Error); !ok {
			WriteError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"authenticated": false, "auth": s.Descriptor()})
		return
	}
	writeJSON(w, 200, s.sessionResult(session, true))
}
func (s *Service) sessionResult(session *Session, descriptor bool) map[string]any {
	out := map[string]any{"authenticated": true, "scopes": legacyScopes(session.Scopes), "permissions": session.Scopes, "sessionMethod": session.Method, "expiresAt": timestamp(session.ExpiresAt)}
	if descriptor {
		out["auth"] = s.Descriptor()
	}
	return out
}
func (s *Service) handleBrowserSession(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Credential string `json:"credential"`
	}
	if err := readJSON(w, r, &in); err != nil {
		WriteError(w, err)
		return
	}
	if !s.browserOriginAllowed(r) {
		WriteError(w, invalid(false))
		return
	}
	session, _, token, err := s.exchange(in.Credential, nil, "", Client{DeviceType: "unknown", UserAgent: r.UserAgent()}, true)
	if err != nil {
		WriteError(w, err)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: s.cookieName, Value: token, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: strings.HasPrefix(s.requestOrigin(r), "https:"), Expires: session.ExpiresAt})
	writeJSON(w, 200, s.sessionResult(session, false))
}
func (s *Service) handleToken(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		WriteError(w, invalidRequest("invalid_command"))
		return
	}
	f := r.PostForm
	if f.Get("grant_type") != TokenExchangeGrantType || f.Get("requested_token_type") != AccessTokenType || strings.TrimSpace(f.Get("subject_token")) == "" {
		WriteError(w, invalidRequest("invalid_command"))
		return
	}
	var requested []string
	if raw, ok := f["scope"]; ok {
		if len(raw) != 1 || strings.TrimSpace(raw[0]) == "" {
			WriteError(w, invalidRequest("invalid_scope"))
			return
		}
		requested = []string{}
		for _, scope := range strings.Split(raw[0], " ") {
			if scope == "" || strings.ContainsAny(scope, "\t\n\r\"\\") {
				WriteError(w, invalidRequest("invalid_scope"))
				return
			}
			if contains(AdministrativeScopes(), scope) && !contains(requested, scope) {
				requested = append(requested, scope)
			}
		}
		if len(requested) == 0 {
			WriteError(w, invalidRequest("invalid_scope"))
			return
		}
	}
	var p *proof
	var err error
	jkt := ""
	if raw := r.Header.Get("DPoP"); raw != "" {
		p, err = s.checkProof(r, raw, "", "")
		if err != nil {
			WriteError(w, err)
			return
		}
		jkt = p.Thumbprint
	}
	if f.Get("subject_token_type") == AccessTokenType {
		if requested != nil {
			WriteError(w, invalidRequest("invalid_scope"))
			return
		}
		if p == nil {
			WriteError(w, dpopError("invalid_proof"))
			return
		}
		result, e := s.renew(f.Get("subject_token"), p)
		if e != nil {
			WriteError(w, e)
			return
		}
		writeJSON(w, 200, result)
		return
	}
	if f.Get("subject_token_type") != BootstrapTokenType {
		WriteError(w, invalidRequest("invalid_command"))
		return
	}
	device := f.Get("client_device_type")
	if device == "" {
		device = "unknown"
	}
	if !contains([]string{"desktop", "mobile", "tablet", "bot", "unknown"}, device) {
		WriteError(w, invalidRequest("invalid_command"))
		return
	}
	session, c, token, err := s.exchange(f.Get("subject_token"), requested, jkt, Client{Label: f.Get("client_label"), DeviceType: device, OS: f.Get("client_os"), UserAgent: r.UserAgent()}, false)
	if err != nil {
		WriteError(w, err)
		return
	}
	writeJSON(w, 200, tokenResult(session, c, token))
}
func tokenResult(v *Session, c *claims, token string) map[string]any {
	typ := "Bearer"
	if v.ProofKeyThumbprint != "" {
		typ = "DPoP"
	}
	return map[string]any{"access_token": token, "issued_token_type": AccessTokenType, "token_type": typ, "expires_in": float64(c.ExpiresAt-time.Now().UnixMilli()) / 1000, "scope": strings.Join(v.Scopes, " ")}
}
func (s *Service) exchange(credential string, requested []string, jkt string, client Client, browser bool) (*Session, *claims, string, error) {
	if strings.TrimSpace(credential) == "" {
		return nil, nil, "", invalid(false)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, nil, "", err
	}
	defer tx.Rollback()
	var id, subject, rawScopes, method, expires string
	var consumed, revoked, proofKey, label sql.NullString
	var approval int
	err = tx.QueryRow(`SELECT id,subject,scopes,method,expires_at,consumed_at,revoked_at,proof_key_thumbprint,label,requires_connect_approval FROM auth_pairing_links WHERE credential=?`, strings.TrimSpace(credential)).Scan(&id, &subject, &rawScopes, &method, &expires, &consumed, &revoked, &proofKey, &label, &approval)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, "", invalid(false)
	}
	if err != nil {
		return nil, nil, "", err
	}
	expiry, e := time.Parse(time.RFC3339Nano, expires)
	if e != nil {
		return nil, nil, "", e
	}
	if consumed.Valid || revoked.Valid || !expiry.After(time.Now()) || strings.HasPrefix(subject, "mcp-approval:") {
		return nil, nil, "", invalid(false)
	}
	if proofKey.Valid && proofKey.String != "" && proofKey.String != jkt {
		return nil, nil, "", dpopError("key_mismatch")
	}
	if approval != 0 {
		var trusted int
		if err = tx.QueryRow(`SELECT COUNT(*) FROM auth_connect_devices WHERE proof_key_thumbprint=?`, jkt).Scan(&trusted); err != nil {
			return nil, nil, "", err
		}
		if trusted == 0 {
			if _, err = tx.Exec(`UPDATE auth_pairing_links SET requested_client_json=COALESCE(requested_client_json,?) WHERE id=?`, jsonString(client), id); err != nil {
				return nil, nil, "", err
			}
			if err = tx.Commit(); err != nil {
				return nil, nil, "", err
			}
			s.notifyChanges()
			return nil, nil, "", &Error{Status: 403, Tag: "EnvironmentConnectApprovalPendingError", Code: "connect_approval_pending", TraceID: "unavailable"}
		}
	}
	var granted []string
	if err = json.Unmarshal([]byte(rawScopes), &granted); err != nil {
		return nil, nil, "", err
	}
	scopes := []string{}
	if requested == nil {
		for _, scope := range granted {
			if contains(AdministrativeScopes(), scope) {
				scopes = append(scopes, scope)
			}
		}
	} else {
		for _, scope := range requested {
			if contains(granted, scope) {
				scopes = append(scopes, scope)
			}
		}
	}
	if len(scopes) == 0 {
		return nil, nil, "", invalidRequest("scope_not_granted")
	}
	result, err := tx.Exec(`UPDATE auth_pairing_links SET consumed_at=? WHERE id=? AND consumed_at IS NULL AND revoked_at IS NULL`, timestamp(time.Now()), id)
	if err != nil {
		return nil, nil, "", err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return nil, nil, "", err
	}
	if n != 1 {
		return nil, nil, "", invalid(false)
	}
	if label.Valid && label.String != "" {
		client.Label = label.String
	}
	sessionMethod := "bearer-access-token"
	ttl := 30 * 24 * time.Hour
	renewable := false
	if browser {
		sessionMethod = "browser-session-cookie"
	} else if jkt != "" {
		sessionMethod = "dpop-access-token"
		ttl = time.Hour
		renewable = method == "one-time-token" && subject == "one-time-token"
	}
	if subject == "cloud-connect" && jkt != "" {
		if _, err = tx.Exec(`INSERT INTO auth_connect_devices(proof_key_thumbprint,client_json,approved_at) VALUES(?,?,?) ON CONFLICT(proof_key_thumbprint) DO UPDATE SET client_json=COALESCE(auth_connect_devices.client_json,excluded.client_json)`, jkt, jsonString(client), timestamp(time.Now())); err != nil {
			return nil, nil, "", err
		}
	}
	v, c, token, err := s.issueTx(tx, subject, scopes, sessionMethod, client, jkt, ttl, renewable)
	if err != nil {
		return nil, nil, "", err
	}
	if err = tx.Commit(); err != nil {
		return nil, nil, "", err
	}
	s.notifyChanges()
	return v, c, token, nil
}
func (s *Service) renew(token string, p *proof) (map[string]any, error) {
	session, c, err := s.verifySession(token, true)
	if err != nil {
		return nil, err
	}
	if c.Renewable != 1 || c.JKT == "" || c.JKT != p.Thumbprint || c.Subject != "one-time-token" || session.Method != "dpop-access-token" {
		return nil, dpopError("key_mismatch")
	}
	if err = s.consumeProof(p); err != nil {
		return nil, err
	}
	now := time.Now()
	res, err := s.db.Exec(`UPDATE auth_sessions SET expires_at=? WHERE session_id=? AND revoked_at IS NULL AND expires_at>?`, timestamp(now.Add(30*24*time.Hour)), session.SessionID, timestamp(now))
	if err != nil {
		return nil, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	if n != 1 {
		return nil, invalid(false)
	}
	c.IssuedAt = now.UnixMilli()
	c.ExpiresAt = now.Add(time.Hour).UnixMilli()
	session.ExpiresAt = time.UnixMilli(c.ExpiresAt)
	s.notifyChanges()
	return tokenResult(session, c, s.sign(*c)), nil
}
func (s *Service) handleTicket(w http.ResponseWriter, r *http.Request) {
	use := r.PathValue("use")
	ticket, err := s.IssueWebSocketTicket(CurrentSession(r.Context()), use)
	if err != nil {
		WriteError(w, err)
		return
	}
	writeJSON(w, 200, ticket)
}
func (s *Service) handlePairing(w http.ResponseWriter, r *http.Request) {
	session := CurrentSession(r.Context())
	if err := RequireScopes(session, "access:write"); err != nil {
		WriteError(w, err)
		return
	}
	var in PairingInput
	if err := readJSON(w, r, &in); err != nil {
		WriteError(w, err)
		return
	}
	scopes := in.Scopes
	if scopes == nil {
		scopes = StandardScopes()
	}
	if in.Access != "" {
		var err error
		scopes, err = accessScopes(in.Access)
		if err != nil {
			WriteError(w, err)
			return
		}
	}
	if err := validateScopes(scopes); err != nil {
		WriteError(w, err)
		return
	}
	if err := RequireScopes(session, scopes...); err != nil {
		WriteError(w, err)
		return
	}
	result, err := s.CreatePairing(in)
	if err != nil {
		WriteError(w, err)
		return
	}
	writeJSON(w, 200, result)
}
func (s *Service) handleRevokePairing(w http.ResponseWriter, r *http.Request) {
	if err := RequireScopes(CurrentSession(r.Context()), "access:write"); err != nil {
		WriteError(w, err)
		return
	}
	var in struct {
		ID string `json:"id"`
	}
	if err := readJSON(w, r, &in); err != nil {
		WriteError(w, err)
		return
	}
	if strings.TrimSpace(in.ID) == "" {
		WriteError(w, invalidRequest("invalid_command"))
		return
	}
	revoked, err := s.RevokePairing(in.ID)
	if err != nil {
		WriteError(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"revoked": revoked})
}
func (s *Service) handleRevoke(w http.ResponseWriter, r *http.Request) {
	session := CurrentSession(r.Context())
	if err := RequireScopes(session, "access:write"); err != nil {
		WriteError(w, err)
		return
	}
	var in struct {
		SessionID string `json:"sessionId"`
	}
	if err := readJSON(w, r, &in); err != nil {
		WriteError(w, err)
		return
	}
	if strings.TrimSpace(in.SessionID) == "" {
		WriteError(w, invalidRequest("invalid_command"))
		return
	}
	if in.SessionID == session.SessionID {
		WriteError(w, &Error{Status: 403, Tag: "EnvironmentOperationForbiddenError", Code: "operation_forbidden", Reason: "current_session_revoke_not_allowed", TraceID: "unavailable"})
		return
	}
	revoked, err := s.Revoke(in.SessionID)
	if err != nil {
		WriteError(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"revoked": revoked})
}
func (s *Service) handleRevokeOthers(w http.ResponseWriter, r *http.Request) {
	session := CurrentSession(r.Context())
	if err := RequireScopes(session, "access:write"); err != nil {
		WriteError(w, err)
		return
	}
	n, err := s.RevokeOthers(session.SessionID)
	if err != nil {
		WriteError(w, err)
		return
	}
	writeJSON(w, 200, map[string]int64{"revokedCount": n})
}
func (s *Service) oauthOrigin(r *http.Request) string {
	if s.cfg.BaseURL != "" {
		return s.cfg.BaseURL
	}
	return s.requestOrigin(r)
}
func (s *Service) handleResourceMetadata(w http.ResponseWriter, r *http.Request) {
	origin := s.oauthOrigin(r)
	writeJSON(w, 200, map[string]any{"resource": origin + "/mcp", "authorization_servers": []string{origin}, "scopes_supported": []string{"orchestration:read", "orchestration:operate"}, "bearer_methods_supported": []string{"header"}, "resource_name": "T3Lite"})
}
func (s *Service) handleAuthorizationMetadata(w http.ResponseWriter, r *http.Request) {
	origin := s.oauthOrigin(r)
	writeJSON(w, 200, map[string]any{"issuer": origin, "authorization_endpoint": origin + "/oauth/mcp/authorize", "token_endpoint": origin + "/oauth/mcp/token", "registration_endpoint": origin + "/oauth/mcp/register", "revocation_endpoint": origin + "/oauth/mcp/revoke", "response_types_supported": []string{"code"}, "grant_types_supported": []string{"authorization_code"}, "code_challenge_methods_supported": []string{"S256"}, "token_endpoint_auth_methods_supported": []string{"none"}, "scopes_supported": []string{"orchestration:read", "orchestration:operate"}, "authorization_response_iss_parameter_supported": true})
}

// TokenExchangeForm constructs the standard bootstrap form for CLI integrations.
func TokenExchangeForm(credential string) url.Values {
	return url.Values{"grant_type": {TokenExchangeGrantType}, "subject_token": {credential}, "subject_token_type": {BootstrapTokenType}, "requested_token_type": {AccessTokenType}}
}
