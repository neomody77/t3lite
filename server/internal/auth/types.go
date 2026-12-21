// Package auth implements the environment's scoped sessions and local pairing protocol.
package auth

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"time"
)

const (
	TokenExchangeGrantType = "urn:ietf:params:oauth:grant-type:token-exchange"
	AccessTokenType        = "urn:ietf:params:oauth:token-type:access_token"
	BootstrapTokenType     = "urn:t3:params:oauth:token-type:environment-bootstrap"
)

var standardScopes = []string{"orchestration:read", "orchestration:operate", "settings:write", "providers:manage", "environment:maintain", "preview:operate", "diagnostics:read", "terminal:read", "terminal:operate", "source-control:write", "filesystem:read", "filesystem:write", "relay:read", "access:read", "access:write", "relay:write"}

func StandardScopes() []string       { return append([]string{}, standardScopes...) }
func AdministrativeScopes() []string { return append(StandardScopes(), "relay:configure") }

// BaseDir is the installation root; state lives in BaseDir/userdata. DB, when
// supplied, must point at that installation's statev2.sqlite and is caller-owned.
type Config struct {
	BaseDir       string
	EnvironmentID string
	// BaseURL is the primary client-facing DPoP target and a configured browser origin.
	// When empty, actual HTTP/TLS request authority is used; forwarding headers are ignored.
	BaseURL string
	// DirectHTTPOrigin is the exact HTTP authority selected from the bound local
	// listener by the host. It is not inferred from arbitrary request headers.
	DirectHTTPOrigin string
	DB               *sql.DB
	Host             string
	Port             int
	CookieName       string
	// TrustedOrigins permits browser cookie callers; it does not add DPoP origins.
	TrustedOrigins []string
	Guest          GuestBackend
}

type Client struct {
	Label      string `json:"label,omitempty"`
	IPAddress  string `json:"ipAddress,omitempty"`
	UserAgent  string `json:"userAgent,omitempty"`
	DeviceType string `json:"deviceType"`
	OS         string `json:"os,omitempty"`
	Browser    string `json:"browser,omitempty"`
}

type Session struct {
	SessionID          string     `json:"sessionId"`
	Subject            string     `json:"subject"`
	Scopes             []string   `json:"scopes"`
	Method             string     `json:"method"`
	Client             Client     `json:"client"`
	IssuedAt           time.Time  `json:"issuedAt"`
	ExpiresAt          time.Time  `json:"expiresAt"`
	LastConnectedAt    *time.Time `json:"lastConnectedAt"`
	Connected          bool       `json:"connected"`
	Current            bool       `json:"current"`
	ProofKeyThumbprint string     `json:"-"`
	RuntimeModeCeiling string     `json:"-"`
	PeerLink           bool       `json:"-"`
}

func (s *Session) HasScope(scope string) bool { return contains(s.Scopes, scope) }

type PairingInput struct {
	Label                   string        `json:"label,omitempty"`
	Scopes                  []string      `json:"scopes,omitempty"`
	Access                  string        `json:"access,omitempty"`
	Purpose                 string        `json:"purpose,omitempty"`
	TTL                     time.Duration `json:"-"`
	Subject                 string        `json:"-"`
	ProofKeyThumbprint      string        `json:"-"`
	RequiresConnectApproval bool          `json:"-"`
}
type PairingCredential struct {
	ID         string    `json:"id"`
	Credential string    `json:"credential"`
	Label      string    `json:"label,omitempty"`
	ExpiresAt  time.Time `json:"expiresAt"`
	Access     string    `json:"access,omitempty"`
	Purpose    string    `json:"purpose,omitempty"`
}
type PairingLink struct {
	ID                   string                `json:"id"`
	Subject              string                `json:"subject"`
	Scopes               []string              `json:"scopes"`
	Permissions          []string              `json:"permissions"`
	Label                string                `json:"label,omitempty"`
	CreatedAt            time.Time             `json:"createdAt"`
	ExpiresAt            time.Time             `json:"expiresAt"`
	ConnectDeviceRequest *ConnectDeviceRequest `json:"connectDeviceRequest,omitempty"`
}
type IssueInput struct {
	Subject string
	Label   string
	Scopes  []string
	TTL     time.Duration
}
type IssuedSession struct {
	SessionID string    `json:"sessionId"`
	Token     string    `json:"token"`
	Method    string    `json:"method"`
	Scopes    []string  `json:"scopes"`
	Subject   string    `json:"subject"`
	Client    Client    `json:"client"`
	ExpiresAt time.Time `json:"expiresAt"`
}
type Ticket struct {
	Ticket    string    `json:"ticket"`
	ExpiresAt time.Time `json:"expiresAt"`
}

type Error struct {
	Status             int    `json:"-"`
	Tag                string `json:"_tag"`
	Code               string `json:"code"`
	Reason             string `json:"reason,omitempty"`
	RequiredScope      string `json:"requiredScope,omitempty"`
	RequiredPermission string `json:"requiredPermission,omitempty"`
	DpopFailureReason  string `json:"dpopFailureReason,omitempty"`
	TraceID            string `json:"traceId"`
	Challenge          string `json:"-"`
}

func (e *Error) Error() string {
	return fmt.Sprintf("%s: %s%s", e.Code, e.Reason, e.RequiredPermission)
}
func invalid(missing bool) *Error {
	reason := "invalid_credential"
	if missing {
		reason = "missing_credential"
	}
	return &Error{Status: 401, Tag: "EnvironmentAuthInvalidError", Code: "auth_invalid", Reason: reason, TraceID: "unavailable"}
}
func invalidRequest(reason string) *Error {
	return &Error{Status: 400, Tag: "EnvironmentRequestInvalidError", Code: "invalid_request", Reason: reason, TraceID: "unavailable"}
}
func insufficient(scope string) *Error {
	parent := map[string]string{"filesystem:read": "orchestration:read", "diagnostics:read": "orchestration:read", "settings:write": "orchestration:operate", "providers:manage": "orchestration:operate", "environment:maintain": "orchestration:operate", "preview:operate": "orchestration:operate", "source-control:write": "orchestration:operate", "filesystem:write": "orchestration:operate", "terminal:read": "terminal:operate", "relay:configure": "relay:write"}[scope]
	if parent == "" {
		parent = scope
	}
	return &Error{Status: 403, Tag: "EnvironmentScopeRequiredError", Code: "insufficient_scope", RequiredScope: parent, RequiredPermission: scope, TraceID: "unavailable"}
}
func internalError() *Error {
	return &Error{Status: 500, Tag: "EnvironmentInternalError", Code: "internal_error", Reason: "internal_error", TraceID: "unavailable"}
}
func contains(xs []string, x string) bool {
	for _, s := range xs {
		if s == x {
			return true
		}
	}
	return false
}
func legacyScopes(xs []string) []string {
	out := []string{}
	for _, x := range xs {
		if contains([]string{"orchestration:read", "orchestration:operate", "terminal:operate", "review:write", "access:read", "access:write", "relay:read", "relay:write"}, x) {
			out = append(out, x)
		}
	}
	return out
}
func validateScopes(xs []string) error {
	if len(xs) == 0 {
		return invalidRequest("invalid_scope")
	}
	seen := map[string]bool{}
	for _, x := range xs {
		if !contains(AdministrativeScopes(), x) || seen[x] {
			return invalidRequest("invalid_scope")
		}
		seen[x] = true
	}
	return nil
}
func accessScopes(access string) ([]string, error) {
	switch access {
	case "read-only":
		return []string{"orchestration:read"}, nil
	case "approval-required", "auto-accept-edits", "auto":
		return []string{"orchestration:read", "orchestration:operate"}, nil
	case "full-access":
		return []string{"orchestration:read", "orchestration:operate", "settings:write", "source-control:write"}, nil
	default:
		return nil, invalidRequest("invalid_scope")
	}
}

type sessionContextKey struct{}

func CurrentSession(ctx context.Context) *Session {
	s, _ := ctx.Value(sessionContextKey{}).(*Session)
	return s
}
func WithSession(ctx context.Context, session *Session) context.Context {
	return context.WithValue(ctx, sessionContextKey{}, session)
}
func (s *Service) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		session, err := s.Authenticate(r)
		if err != nil {
			WriteError(w, err)
			return
		}
		next.ServeHTTP(w, r.WithContext(WithSession(r.Context(), session)))
	})
}
func (s *Service) Authorize(r *http.Request, scopes ...string) error {
	session := CurrentSession(r.Context())
	if session != nil {
		return s.CheckSession(session, scopes...)
	}
	var err error
	session, err = s.Authenticate(r)
	if err != nil {
		return err
	}
	return RequireScopes(session, scopes...)
}
func RequireScopes(session *Session, scopes ...string) error {
	if session == nil {
		return invalid(true)
	}
	for _, scope := range scopes {
		if !session.HasScope(scope) {
			return insufficient(scope)
		}
	}
	return nil
}
