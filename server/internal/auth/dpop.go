package auth

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type proof struct {
	Thumbprint string
	JTI        string
	IAT        int64
}

func dpopError(reason string) *Error {
	e := invalid(false)
	e.DpopFailureReason = reason
	e.Challenge = "DPoP"
	return e
}
func (s *Service) requestOrigin(r *http.Request) string {
	if s.cfg.BaseURL != "" {
		return s.cfg.BaseURL
	}
	return transportOrigin(r)
}
func transportOrigin(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	// Forwarding headers do not establish the client-facing authority.
	return scheme + "://" + r.Host
}
func (s *Service) proofURL(r *http.Request) string {
	return s.requestOrigin(r) + r.URL.EscapedPath()
}
func (s *Service) checkProof(r *http.Request, raw, expectedJKT, token string) (*proof, error) {
	if raw == "" || len(raw) > 16384 {
		return nil, dpopError("invalid_proof")
	}
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return nil, dpopError("invalid_proof")
	}
	var header struct {
		Typ string `json:"typ"`
		Alg string `json:"alg"`
		JWK struct {
			Kty string          `json:"kty"`
			Crv string          `json:"crv"`
			X   string          `json:"x"`
			Y   string          `json:"y"`
			D   json.RawMessage `json:"d"`
		} `json:"jwk"`
	}
	var payload struct {
		HTM string `json:"htm"`
		HTU string `json:"htu"`
		JTI string `json:"jti"`
		IAT *int64 `json:"iat"`
		ATH string `json:"ath"`
	}
	hb, e := base64.RawURLEncoding.DecodeString(parts[0])
	if e != nil || json.Unmarshal(hb, &header) != nil {
		return nil, dpopError("invalid_proof")
	}
	pb, e := base64.RawURLEncoding.DecodeString(parts[1])
	if e != nil || json.Unmarshal(pb, &payload) != nil {
		return nil, dpopError("invalid_proof")
	}
	if header.Typ != "dpop+jwt" || header.Alg != "ES256" || header.JWK.Kty != "EC" || header.JWK.Crv != "P-256" || header.JWK.D != nil || payload.JTI == "" || payload.IAT == nil {
		return nil, dpopError("invalid_proof")
	}
	x, e := base64.RawURLEncoding.DecodeString(header.JWK.X)
	if e != nil || len(x) != 32 {
		return nil, dpopError("invalid_proof")
	}
	y, e := base64.RawURLEncoding.DecodeString(header.JWK.Y)
	if e != nil || len(y) != 32 {
		return nil, dpopError("invalid_proof")
	}
	key := ecdsa.PublicKey{Curve: elliptic.P256(), X: new(big.Int).SetBytes(x), Y: new(big.Int).SetBytes(y)}
	if !key.Curve.IsOnCurve(key.X, key.Y) {
		return nil, dpopError("invalid_proof")
	}
	thumbInput := `{"crv":"P-256","kty":"EC","x":` + jsonString(header.JWK.X) + `,"y":` + jsonString(header.JWK.Y) + `}`
	hash := sha256.Sum256([]byte(thumbInput))
	jkt := base64.RawURLEncoding.EncodeToString(hash[:])
	if expectedJKT != "" && jkt != expectedJKT {
		return nil, dpopError("key_mismatch")
	}
	if !strings.EqualFold(payload.HTM, r.Method) || !s.proofMatchesRequest(r, payload.HTU) {
		return nil, dpopError("request_mismatch")
	}
	if token != "" {
		h := sha256.Sum256([]byte(token))
		if payload.ATH != base64.RawURLEncoding.EncodeToString(h[:]) {
			return nil, dpopError("token_mismatch")
		}
	}
	signature, e := base64.RawURLEncoding.DecodeString(parts[2])
	if e != nil || len(signature) != 64 {
		return nil, dpopError("invalid_proof")
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if !ecdsa.Verify(&key, digest[:], new(big.Int).SetBytes(signature[:32]), new(big.Int).SetBytes(signature[32:])) {
		return nil, dpopError("invalid_proof")
	}
	now := time.Now().Unix()
	if *payload.IAT < now-300 || *payload.IAT > now+300 {
		return nil, dpopError("time_window")
	}
	return &proof{Thumbprint: jkt, JTI: payload.JTI, IAT: *payload.IAT}, nil
}
func (s *Service) consumeProof(p *proof) error {
	h := sha256.Sum256([]byte(p.Thumbprint + ":" + p.JTI))
	name := "dpop-proof-" + base64.RawURLEncoding.EncodeToString(h[:]) + ".bin"
	err := publishFile(filepath.Join(s.secretsDir, name), []byte("consumedAt="+timestamp(time.Now())))
	if errors.Is(err, os.ErrExist) {
		return dpopError("replay")
	}
	return err
}
func (s *Service) SameOrigin(r *http.Request) bool {
	origins := r.Header.Values("Origin")
	if len(origins) != 1 || origins[0] == "" {
		return false
	}
	origin, err := CanonicalOrigin(origins[0])
	return err == nil && origin == origins[0] && (origin == transportOrigin(r) || origin == s.cfg.BaseURL)
}
func (s *Service) browserOriginAllowed(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	if origin == transportOrigin(r) || origin == s.cfg.BaseURL || contains(s.cfg.TrustedOrigins, origin) {
		return true
	}
	return false
}
func (s *Service) Authenticate(r *http.Request) (*Session, error) {
	// Context values are a rendering convenience; always recheck persistent revocation.
	auth := r.Header.Get("Authorization")
	token := ""
	scheme := ""
	cookie := false
	if auth != "" {
		parts := strings.Fields(auth)
		if len(parts) != 2 || (!strings.EqualFold(parts[0], "Bearer") && !strings.EqualFold(parts[0], "DPoP")) {
			return nil, invalid(false)
		}
		scheme = parts[0]
		token = parts[1]
	} else {
		c, e := r.Cookie(s.cookieName)
		if e != nil && s.policy == "remote-reachable" {
			c, e = r.Cookie("t3_session")
		}
		if e == nil {
			token = c.Value
			cookie = true
		}
	}
	if token == "" {
		return nil, invalid(true)
	}
	if cookie && !s.browserOriginAllowed(r) {
		return nil, invalid(false)
	}
	session, _, err := s.verifySession(token, false)
	if err != nil {
		if strings.EqualFold(scheme, "DPoP") {
			if e, ok := err.(*Error); ok {
				e.Challenge = "DPoP"
			}
		}
		return nil, err
	}
	if session.Subject == "mcp-client" {
		return nil, invalid(false)
	}
	if cookie && session.Method != "browser-session-cookie" {
		return nil, invalid(false)
	}
	if session.ProofKeyThumbprint != "" {
		if !strings.EqualFold(scheme, "DPoP") {
			return nil, dpopError("invalid_proof")
		}
		p, e := s.checkProof(r, r.Header.Get("DPoP"), session.ProofKeyThumbprint, token)
		if e != nil {
			return nil, e
		}
		if e = s.consumeProof(p); e != nil {
			return nil, e
		}
	} else if strings.EqualFold(scheme, "DPoP") {
		return nil, dpopError("invalid_proof")
	}
	return session, nil
}
func (s *Service) IssueWebSocketTicket(session *Session, use string) (*Ticket, error) {
	if use != "" && use != "rpc" && use != "media" {
		return nil, invalidRequest("invalid_command")
	}
	if session == nil {
		return nil, invalid(true)
	}
	live, err := s.lookupSession(session.SessionID)
	if err != nil {
		return nil, err
	}
	if live.Subject == "mcp-client" {
		return nil, invalid(false)
	}
	now := time.Now().UTC()
	expires := now.Add(5 * time.Minute)
	if live.ExpiresAt.Before(expires) {
		expires = live.ExpiresAt
	}
	for _, scope := range session.Scopes {
		if !live.HasScope(scope) {
			return nil, invalid(false)
		}
	}
	c := claims{Version: 1, Kind: "websocket", SessionID: live.SessionID, Scopes: append([]string{}, session.Scopes...), JKT: live.ProofKeyThumbprint, Audience: use, Nonce: uuid(), IssuedAt: now.UnixMilli(), ExpiresAt: expires.UnixMilli()}
	return &Ticket{Ticket: s.sign(c), ExpiresAt: expires}, nil
}
func (s *Service) verifyTicket(ticket, use string) (*Session, *claims, error) {
	c, err := s.decode(ticket, "websocket")
	if err != nil {
		return nil, nil, err
	}
	if c.ExpiresAt <= time.Now().UnixMilli() || c.Audience != "" && c.Audience != use {
		return nil, nil, invalid(false)
	}
	session, err := s.lookupSession(c.SessionID)
	if err != nil {
		return nil, nil, err
	}
	if session.Subject == "mcp-client" || session.ProofKeyThumbprint != c.JKT {
		return nil, nil, invalid(false)
	}
	if c.Scopes != nil {
		for _, scope := range c.Scopes {
			if !session.HasScope(scope) {
				return nil, nil, invalid(false)
			}
		}
		session.Scopes = append([]string{}, c.Scopes...)
	}
	return session, c, nil
}
func (s *Service) consumeTicket(ticket string) error {
	digest := sha256.Sum256([]byte(ticket))
	err := publishFile(filepath.Join(s.secretsDir, "websocket-ticket-"+base64.RawURLEncoding.EncodeToString(digest[:])+".bin"), []byte(timestamp(time.Now())))
	if errors.Is(err, os.ErrExist) {
		return invalid(false)
	}
	return err
}

// ConsumeWebSocketTicket handles unbound RPC tickets. DPoP tickets need the
// complete upgrade request and must use AuthenticateWebSocket instead.
func (s *Service) ConsumeWebSocketTicket(ticket string) (*Session, error) {
	session, c, err := s.verifyTicket(ticket, "rpc")
	if err != nil {
		return nil, err
	}
	if c.JKT != "" {
		return nil, dpopError("invalid_proof")
	}
	if err = s.consumeTicket(ticket); err != nil {
		return nil, err
	}
	return session, nil
}
func (s *Service) AuthenticateWebSocket(r *http.Request) (*Session, error) {
	if r.URL.Query().Get("orchestrationProtocol") != "2" {
		return nil, invalidRequest("invalid_command")
	}
	return s.AuthenticateTicketRequest(r, "rpc")
}

// AuthenticateTicketRequest is shared by RPC upgrades and authenticated media.
// Media tickets can be reused until expiry, while RPC tickets are single-use.
func (s *Service) AuthenticateTicketRequest(r *http.Request, use string) (*Session, error) {
	if use != "rpc" && use != "media" {
		return nil, invalidRequest("invalid_command")
	}
	ticket := r.URL.Query().Get("wsTicket")
	if ticket == "" {
		return s.Authenticate(r)
	}
	session, c, err := s.verifyTicket(ticket, use)
	if err != nil {
		return nil, err
	}
	if c.JKT != "" {
		raw := r.Header.Get("DPoP")
		if raw == "" {
			raw = r.URL.Query().Get("dpop")
		}
		p, e := s.checkProof(r, raw, c.JKT, ticket)
		if e != nil {
			return nil, e
		}
		if e = s.consumeProof(p); e != nil {
			return nil, e
		}
	}
	if use == "rpc" {
		if err = s.consumeTicket(ticket); err != nil {
			return nil, err
		}
	}
	return session, nil
}

// CanonicalOrigin validates a single configured HTTP(S) origin without fetching it.
func CanonicalOrigin(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || raw != strings.TrimSpace(raw) || u.Host == "" ||
		(u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.Opaque != "" ||
		(u.Path != "" && u.Path != "/") || u.RawPath != "" || strings.ContainsAny(raw, "?#") {
		return "", invalidRequest("invalid_command")
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || strings.Contains(host, "%") || strings.HasSuffix(u.Host, ":") {
		return "", invalidRequest("invalid_command")
	}
	if strings.Contains(u.Host, "[") || strings.Contains(u.Host, "]") {
		ip := net.ParseIP(host)
		if ip == nil || !strings.Contains(host, ":") {
			return "", invalidRequest("invalid_command")
		}
		host = "[" + ip.String() + "]"
	} else {
		if len(host) > 253 {
			return "", invalidRequest("invalid_command")
		}
		for _, label := range strings.Split(strings.TrimSuffix(host, "."), ".") {
			if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
				return "", invalidRequest("invalid_command")
			}
			for _, character := range label {
				if (character < 'a' || character > 'z') && (character < '0' || character > '9') && character != '-' {
					return "", invalidRequest("invalid_command")
				}
			}
		}
	}
	if port := u.Port(); port != "" {
		n, parseErr := strconv.Atoi(port)
		if parseErr != nil || n < 0 || n > 65535 {
			return "", invalidRequest("invalid_command")
		}
		if !(u.Scheme == "https" && n == 443 || u.Scheme == "http" && n == 80) {
			host += ":" + strconv.Itoa(n)
		}
	}
	return u.Scheme + "://" + host, nil
}
