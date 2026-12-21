package auth

import (
	"context"
	"net/http"
	"net/url"
)

// tailcatTransportKey is set by the in-process Tailcat listener, never by HTTP
// headers. A loopback TCP peer is not sufficient to opt into this policy: public
// reverse proxies also connect over loopback.
type tailcatTransportKey struct{}

// TailcatTransportHandler permits a DPoP proof for the actual mobile gateway's
// HTTP loopback authority on this listener. Tailcat's mobile forwarder splices
// TCP bytes, so it preserves the gateway's original Host header. Authentication,
// proof-key/token binding, path, method and replay checks remain mandatory.
// Only the in-process Tailcat HTTP server should wrap its handler with this.
func TailcatTransportHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), tailcatTransportKey{}, true)))
	})
}

func (s *Service) proofMatchesRequest(r *http.Request, htu string) bool {
	if htu == s.proofURL(r) {
		return true
	}
	origin, err := CanonicalOrigin(transportOrigin(r))
	if err != nil || r.TLS != nil {
		return false
	}
	if s.cfg.DirectHTTPOrigin != "" && origin == s.cfg.DirectHTTPOrigin && htu == origin+r.URL.EscapedPath() {
		return true
	}
	if trusted, _ := r.Context().Value(tailcatTransportKey{}).(bool); !trusted {
		return false
	}
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "http" || u.Port() == "0" {
		return false
	}
	// These are the literal loopback authorities exposed by native gateways, not
	// arbitrary hostnames resolving to loopback or a wildcard for all 127.*.
	switch u.Hostname() {
	case "127.0.0.1", "localhost", "::1":
		return htu == origin+r.URL.EscapedPath()
	default:
		return false
	}
}
