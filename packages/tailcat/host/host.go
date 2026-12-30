// Package host exposes an in-process Tailcat TCP listener for an application's
// existing HTTP and WebSocket handler. Transport admission does not authenticate
// application requests; the handler must enforce the environment's normal auth.
package host

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/t3tools/t3-tailcat/internal/directproxy"
	internalhost "github.com/t3tools/t3-tailcat/internal/host"
	"github.com/t3tools/t3-tailcat/internal/mssclamp"
	"github.com/tailscale/tailcat"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tailcfg"
	"tailscale.com/types/key"
	"tailscale.com/wgengine/filter"
)

func init() { directproxy.Install() }

const DefaultServicePort = 3773

type Config struct {
	// StateDir must be absolute. The identity.json format and private permissions
	// are shared with the existing Tailcat host implementation.
	StateDir string
	// ServicePort defaults to DefaultServicePort. This is a port in the userspace
	// network, not an operating-system TCP listener.
	ServicePort int
	// Region optionally overrides the persisted region for this run. It is the
	// complete DERP region, so no DERP-map lookup is needed.
	Region *tailcfg.DERPRegion
	// AllowClient optionally restricts transport admission by device public key.
	// It does not replace HTTP authentication. Nil preserves capability-address
	// admission, including initial pairing through the normal HTTP auth routes.
	AllowClient func(key.NodePublic) bool
}

// Listener owns both the TCP listener and the userspace WireGuard engine.
// Closing it also releases Tailcat's DERP connections. It is safe to close more
// than once, including when http.Server.Serve closes its listener.
type Listener struct {
	listener net.Listener
	backend  transportBackend
	address  string
	port     int
	stop     func() bool
	closed   chan struct{}
	once     sync.Once
	closeErr error
	statusMu sync.Mutex
}

type transportBackend interface {
	Listen(context.Context, string, string) (net.Listener, error)
	TailcatAddr() tailcat.Addr
	Close() error
}

var _ net.Listener = (*Listener)(nil)

func newBackend(state *internalhost.State, cfg Config) transportBackend {
	region := state.Region
	if cfg.Region != nil {
		region = cfg.Region
	}
	if region != nil {
		directproxy.RegisterDERPNodes([]*tailcfg.DERPRegion{region})
	}
	return &tailcat.Server{
		Key: state.Key, PresharedKey: state.PresharedKey, Region: region,
		Logf: func(string, ...any) {}, AllowClient: cfg.AllowClient,
		ServedTCPPorts: []filter.PortRange{}, ServedUDPPorts: []filter.PortRange{},
	}
}

// Start restores the existing host identity and opens a TCP listener directly
// from Tailcat. No subprocess, loopback listener or forwarding proxy is used.
// The listener closes when ctx is cancelled, or when Close is called.
func Start(ctx context.Context, cfg Config) (*Listener, error) {
	return start(ctx, cfg, newBackend)
}

func start(ctx context.Context, cfg Config, create func(*internalhost.State, Config) transportBackend) (*Listener, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if cfg.ServicePort == 0 {
		cfg.ServicePort = DefaultServicePort
	}
	if cfg.ServicePort < 1 || cfg.ServicePort > 65535 {
		return nil, errors.New("invalid Tailcat service port")
	}
	if cfg.Region != nil {
		if cfg.Region.RegionID <= 0 || len(cfg.Region.Nodes) == 0 {
			return nil, errors.New("invalid Tailcat DERP region")
		}
		for _, node := range cfg.Region.Nodes {
			if node == nil {
				return nil, errors.New("invalid Tailcat DERP region")
			}
		}
	}
	state, err := internalhost.LoadState(cfg.StateDir)
	if err != nil {
		// State parsing errors can contain private key text; keep the public error static.
		return nil, errors.New("Tailcat identity unavailable")
	}
	s := create(state, cfg)
	startCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	ln, err := s.Listen(startCtx, "tcp", fmt.Sprintf(":%d", cfg.ServicePort))
	if err != nil {
		s.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("Tailcat listener could not start")
	}
	mssclamp.Install(s, mssclamp.SafeOverlayTCPMSS)
	l := &Listener{listener: ln, backend: s, address: string(s.TailcatAddr()), port: cfg.ServicePort, closed: make(chan struct{})}
	// The callback only uses closeResources, so cancellation before stop is
	// assigned cannot race with reading the stop function in Close.
	l.stop = context.AfterFunc(ctx, func() { l.closeResources() })
	if err := ctx.Err(); err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}

func (l *Listener) Accept() (net.Conn, error) { return l.listener.Accept() }
func (l *Listener) Addr() net.Addr            { return l.listener.Addr() }

// Address is a secret capability containing the WireGuard preshared key. Return
// it only to an authorized client or a local pairing flow; never log it.
func (l *Listener) Address() string       { return l.address }
func (l *Listener) ServicePort() int      { return l.port }
func (l *Listener) Done() <-chan struct{} { return l.closed }

func (l *Listener) closeResources() error {
	l.once.Do(func() {
		err := l.listener.Close()
		if errors.Is(err, net.ErrClosed) {
			err = nil
		}
		l.statusMu.Lock()
		defer l.statusMu.Unlock()
		l.closeErr = errors.Join(err, l.backend.Close())
		close(l.closed)
	})
	return l.closeErr
}

func (l *Listener) Close() error {
	l.stop()
	return l.closeResources()
}

// PeerSample contains only transport evidence, never addresses or peer identity.
type PeerSample struct {
	Direct, PeerRelay, RelayAvailable bool
	Rx, Tx                            int64
}

type peerBackend interface {
	PeerKey(net.Addr) (key.NodePublic, bool)
	Status() *ipnstate.Status
}

var _ peerBackend = (*tailcat.Server)(nil)

// BindPeer captures the accepted connection's identity once, before HTTP
// handling. Never resolve the address again after it may have been reused.
func (l *Listener) BindPeer(conn net.Conn) func() (PeerSample, bool) {
	l.statusMu.Lock()
	defer l.statusMu.Unlock()
	backend, ok := l.backend.(peerBackend)
	if !ok {
		return nil
	}
	select {
	case <-l.closed:
		return nil
	default:
	}
	peer, ok := backend.PeerKey(conn.RemoteAddr())
	if !ok || peer.IsZero() {
		return nil
	}
	return func() (PeerSample, bool) {
		l.statusMu.Lock()
		defer l.statusMu.Unlock()
		select {
		case <-l.closed:
			return PeerSample{}, false
		default:
		}
		status := backend.Status()
		if status == nil || status.Peer[peer] == nil {
			return PeerSample{}, false
		}
		p := status.Peer[peer]
		return PeerSample{Direct: p.CurAddr != "", PeerRelay: p.PeerRelay != "", RelayAvailable: p.Relay != "", Rx: p.RxBytes, Tx: p.TxBytes}, true
	}
}
