// Package tailcat adapts the in-process Tailcat listener to the Go server.
package tailcat

import (
	"context"
	"errors"
	"net"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/t3tools/t3-tailcat/host"
)

const DefaultServicePort = host.DefaultServicePort

type Config struct {
	BaseDir     string
	ServicePort int
}

type Access struct {
	listener *host.Listener
}

// Start uses the installation's own BaseDir/tailcat identity. The caller passes
// Listener to http.Server.Serve with the same authenticated handler as its local
// listener; Tailcat transport admission never substitutes for application auth.
func Start(ctx context.Context, cfg Config) (*Access, error) {
	if !filepath.IsAbs(cfg.BaseDir) {
		return nil, errors.New("Tailcat base directory must be absolute")
	}
	ln, err := host.Start(ctx, host.Config{
		StateDir: filepath.Join(cfg.BaseDir, "tailcat"), ServicePort: cfg.ServicePort,
	})
	if err != nil {
		return nil, err
	}
	return &Access{listener: ln}, nil
}

func (a *Access) Listener() net.Listener { return a.listener }
func (a *Access) Address() string        { return a.listener.Address() }
func (a *Access) ServicePort() int       { return a.listener.ServicePort() }
func (a *Access) Done() <-chan struct{}  { return a.listener.Done() }
func (a *Access) Close() error           { return a.listener.Close() }

// PairingLink combines this listener's capability with a pairing code minted
// by the normal auth service. That service remains responsible for expiry.
func (a *Access) PairingLink(environmentID, pairingCode string) (string, error) {
	return BuildPairingLink(a.Address(), a.ServicePort(), environmentID, pairingCode)
}

var capabilityAddress = regexp.MustCompile(`^tc[A-Za-z0-9+/_=.\-]+$`)

// BuildPairingLink preserves the native client's existing version-1 link
// contract. The returned link contains secrets and belongs only in the local
// pairing display, never in structured logs or a public endpoint.
func BuildPairingLink(address string, servicePort int, environmentID, pairingCode string) (string, error) {
	invalidText := func(value string) bool {
		return strings.TrimSpace(value) != value || value == "" || strings.ContainsFunc(value, func(r rune) bool {
			return unicode.IsSpace(r) || unicode.IsControl(r)
		})
	}
	if len(address) > 16384 || !capabilityAddress.MatchString(address) || servicePort < 1 || servicePort > 65535 ||
		invalidText(environmentID) || len(pairingCode) > 4096 || invalidText(pairingCode) {
		return "", errors.New("invalid Tailcat pairing link configuration")
	}
	query := url.Values{}
	query.Set("v", "1")
	query.Set("address", address)
	query.Set("port", strconv.Itoa(servicePort))
	query.Set("environmentId", environmentID)
	query.Set("pairingCode", pairingCode)
	return (&url.URL{Scheme: "t3lite", Host: "tailcat", RawQuery: query.Encode()}).String(), nil
}

// PeerProbe is bound by net/http immediately after Listener.Accept. A nil
// probe still identifies the listener when peer attribution is unavailable.
type PeerProbe func() (host.PeerSample, bool)
type peerContextKey struct{}

func (a *Access) ConnContext(ctx context.Context, conn net.Conn) context.Context {
	return context.WithValue(ctx, peerContextKey{}, PeerProbe(a.listener.BindPeer(conn)))
}
func Probe(ctx context.Context) (PeerProbe, bool) {
	p, native := ctx.Value(peerContextKey{}).(PeerProbe)
	return p, native
}
