package auth

import (
	"encoding/json"
	"net/http"
)

// MarshalJSON preserves both the legacy grant projection and exact permissions.
func (s Session) MarshalJSON() ([]byte, error) {
	type sessionFields Session
	return json.Marshal(struct {
		sessionFields
		Scopes      []string `json:"scopes"`
		Permissions []string `json:"permissions"`
	}{sessionFields: sessionFields(s), Scopes: legacyScopes(s.Scopes), Permissions: append([]string{}, s.Scopes...)})
}
func (s *Service) AccessSnapshot(currentID string) (map[string]any, error) {
	links, err := s.ListPairings()
	if err != nil {
		return nil, err
	}
	sessions, err := s.List()
	if err != nil {
		return nil, err
	}
	for i := range sessions {
		sessions[i].Current = sessions[i].SessionID == currentID
	}
	devices, err := s.ListConnectDevices()
	if err != nil {
		return nil, err
	}
	return map[string]any{"pairingLinks": links, "clientSessions": sessions, "connectDevices": devices}, nil
}

// CheckSession rechecks revocation and scopes on every RPC. It does not consume
// a DPoP proof again: the HTTP request or upgrade already established possession.
func (s *Service) CheckSession(session *Session, scopes ...string) error {
	if session == nil {
		return invalid(true)
	}
	live, err := s.lookupSession(session.SessionID)
	if err != nil {
		return err
	}
	if live.Subject == "mcp-client" {
		return invalid(false)
	}
	if live.Subject != session.Subject || live.Method != session.Method || live.ProofKeyThumbprint != session.ProofKeyThumbprint {
		return invalid(false)
	}
	for _, scope := range session.Scopes {
		if !live.HasScope(scope) {
			return invalid(false)
		}
	}
	return RequireScopes(session, scopes...)
}
func (s *Service) Require(scopes ...string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return s.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := s.CheckSession(CurrentSession(r.Context()), scopes...); err != nil {
				WriteError(w, err)
				return
			}
			next.ServeHTTP(w, r)
		}))
	}
}
