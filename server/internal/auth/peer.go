package auth

import (
	"net/http"
	"strings"
	"time"
)

// IssuePeerSession is an issuer API for trusted local code, not an HTTP endpoint.
// A peer's signed audience and mode ceiling never grant ordinary API access.
func (s *Service) IssuePeerSession(access, label string) (*IssuedSession, error) {
	scopes, err := accessScopes(access)
	if err != nil {
		return nil, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	v, c, _, err := s.issueTx(tx, "mcp-client", scopes, "bearer-access-token", Client{Label: label, DeviceType: "bot"}, "", 30*24*time.Hour, false)
	if err != nil {
		return nil, err
	}
	c.PeerLink = 1
	if access != "read-only" {
		c.RTC = access
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	s.notifyChanges()
	return &IssuedSession{SessionID: v.SessionID, Token: s.sign(*c), Method: v.Method, Scopes: append([]string{}, v.Scopes...), Subject: v.Subject, Client: v.Client, ExpiresAt: v.ExpiresAt}, nil
}
func PeerAccess(session *Session) string {
	if session == nil || !session.HasScope("orchestration:operate") {
		return "read-only"
	}
	if session.RuntimeModeCeiling == "" {
		return "approval-required"
	}
	return session.RuntimeModeCeiling
}
func (s *Service) CheckPeerSession(session *Session) error {
	if session == nil || !session.PeerLink || session.Subject != "mcp-client" || session.Method != "bearer-access-token" {
		return invalid(false)
	}
	live, err := s.lookupSession(session.SessionID)
	if err != nil {
		return err
	}
	if live.Subject != session.Subject || live.Method != session.Method {
		return invalid(false)
	}
	for _, scope := range session.Scopes {
		if !live.HasScope(scope) {
			return invalid(false)
		}
	}
	return RequireScopes(session, "orchestration:read")
}

// AuthenticatePeer accepts only a link's own bearer, with a row-held deadline.
// Its token is not reissued on renewal, and a revoked/expired row cannot renew.
func (s *Service) AuthenticatePeer(r *http.Request) (*Session, error) {
	if _, present := r.Header["Origin"]; present {
		return nil, &Error{Status: 403, Tag: "EnvironmentHttpForbiddenError", Code: "forbidden", Reason: "origin_not_allowed", TraceID: "unavailable"}
	}
	parts := strings.Fields(r.Header.Get("Authorization"))
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return nil, invalid(true)
	}
	session, c, err := s.verifySession(parts[1], true)
	if err != nil {
		return nil, err
	}
	if c.Subject != "mcp-client" || c.Method != "bearer-access-token" {
		return nil, invalid(false)
	}
	if c.PeerLink != 1 {
		return nil, &Error{Status: 403, Tag: "EnvironmentHttpForbiddenError", Code: "forbidden", Reason: "not_a_link_session", TraceID: "unavailable"}
	}
	if err = s.CheckPeerSession(session); err != nil {
		return nil, err
	}
	now := time.Now()
	deadline := now.Add(30 * 24 * time.Hour)
	result, err := s.db.Exec(`UPDATE auth_sessions SET expires_at=? WHERE session_id=? AND revoked_at IS NULL AND expires_at>? AND expires_at<=?`, timestamp(deadline), session.SessionID, timestamp(now), timestamp(deadline.Add(-24*time.Hour)))
	if err != nil {
		return nil, err
	}
	if n, e := result.RowsAffected(); e != nil {
		return nil, e
	} else if n > 0 {
		s.notifyChanges()
	}
	live, err := s.lookupSession(session.SessionID)
	if err != nil {
		return nil, err
	}
	session.ExpiresAt = live.ExpiresAt
	return session, nil
}
