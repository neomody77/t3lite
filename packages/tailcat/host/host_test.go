package host

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	internalhost "github.com/t3tools/t3-tailcat/internal/host"
	"github.com/tailscale/tailcat"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tailcfg"
	"tailscale.com/types/key"
)

type memoryListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newMemoryListener() *memoryListener {
	return &memoryListener{conns: make(chan net.Conn), closed: make(chan struct{})}
}
func (l *memoryListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}
func (l *memoryListener) Addr() net.Addr { return &net.TCPAddr{IP: net.ParseIP("fd00::1"), Port: 3773} }
func (l *memoryListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}
func (l *memoryListener) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	server, client := net.Pipe()
	select {
	case l.conns <- server:
		return client, nil
	case <-ctx.Done():
		server.Close()
		client.Close()
		return nil, ctx.Err()
	case <-l.closed:
		server.Close()
		client.Close()
		return nil, net.ErrClosed
	}
}

type fakeBackend struct {
	listener *memoryListener
	closes   atomic.Int32
	network  string
	address  string
	err      error
}

func (s *fakeBackend) Listen(_ context.Context, network, address string) (net.Listener, error) {
	s.network, s.address = network, address
	return s.listener, s.err
}
func (s *fakeBackend) TailcatAddr() tailcat.Addr { return "tcFixtureAbC_+=/" }
func (s *fakeBackend) Close() error {
	s.closes.Add(1)
	return nil
}

func startFixture(t *testing.T, ctx context.Context, dir string) (*Listener, *fakeBackend, *internalhost.State) {
	t.Helper()
	backend := &fakeBackend{listener: newMemoryListener()}
	var state *internalhost.State
	ln, err := start(ctx, Config{StateDir: dir}, func(s *internalhost.State, _ Config) transportBackend {
		state = s
		return backend
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	return ln, backend, state
}

func TestHTTPAndWebSocketUseApplicationHandler(t *testing.T) {
	ln, backend, _ := startFixture(t, context.Background(), filepath.Join(t.TempDir(), "tailcat"))
	if backend.network != "tcp" || backend.address != ":3773" || ln.ServicePort() != 3773 {
		t.Fatal("listener did not use the existing TCP service port")
	}
	var calls atomic.Int32
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer fixture-session" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.URL.Path != "/ws" {
			w.Write([]byte("normal handler"))
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		conn.SetReadLimit(1 << 20)
		kind, data, err := conn.Read(r.Context())
		if err == nil {
			conn.Write(r.Context(), kind, data)
		}
	})
	server := &http.Server{Handler: handler}
	done := make(chan error, 1)
	go func() { done <- server.Serve(ln) }()
	t.Cleanup(func() {
		server.Close()
		select {
		case err := <-done:
			if !errors.Is(err, http.ErrServerClosed) {
				t.Errorf("HTTP Serve: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("HTTP Serve did not stop")
		}
	})
	transport := &http.Transport{DialContext: backend.listener.dial, DisableKeepAlives: true}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, authorized := range []bool{false, true} {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://tailcat.test/api/identity", nil)
		if authorized {
			req.Header.Set("Authorization", "Bearer fixture-session")
		}
		response, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if authorized && (response.StatusCode != 200 || string(body) != "normal handler") {
			t.Fatal("authenticated HTTP did not reach the application handler")
		}
		if !authorized && response.StatusCode != http.StatusUnauthorized {
			t.Fatal("transport bypassed application authentication")
		}
	}
	ws, _, err := websocket.Dial(ctx, "ws://tailcat.test/ws", &websocket.DialOptions{
		HTTPClient: client, HTTPHeader: http.Header{"Authorization": {"Bearer fixture-session"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	ws.SetReadLimit(1 << 20)
	payload := bytes.Repeat([]byte{0, 1, 0xff, 0x7f}, 65536)
	if err := ws.Write(ctx, websocket.MessageBinary, payload); err != nil {
		t.Fatal(err)
	}
	kind, got, err := ws.Read(ctx)
	if err != nil || kind != websocket.MessageBinary || !bytes.Equal(got, payload) {
		t.Fatalf("WebSocket binary data did not survive the shared handler: %v", err)
	}
	if calls.Load() != 3 {
		t.Fatalf("handler saw %d requests, want 3", calls.Load())
	}
}

func TestIdentityReuseAndContextClose(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tailcat")
	ctx, cancel := context.WithCancel(context.Background())
	first, backend, state := startFixture(t, ctx, dir)
	accepted := make(chan error, 1)
	go func() { _, err := first.Accept(); accepted <- err }()
	cancel()
	select {
	case <-first.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("context cancellation did not release the transport")
	}
	if err := <-accepted; !errors.Is(err, net.ErrClosed) {
		t.Fatalf("pending Accept did not close: %v", err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if err := first.Close(); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if backend.closes.Load() != 1 {
		t.Fatal("backend was not closed exactly once")
	}
	second, _, again := startFixture(t, context.Background(), dir)
	defer second.Close()
	if !state.Key.Equal(again.Key) || !state.PresharedKey.Equal(again.PresharedKey) || again.Region.RegionID != state.Region.RegionID {
		t.Fatal("public listener changed the persisted host identity")
	}
}

func TestStartupFailureAndCorruptStateFailClosed(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tailcat")
	backend := &fakeBackend{err: errors.New("private startup details")}
	create := func(*internalhost.State, Config) transportBackend { return backend }
	if _, err := start(context.Background(), Config{StateDir: dir}, create); err == nil || err.Error() != "Tailcat listener could not start" {
		t.Fatal("listener failure leaked details or succeeded")
	}
	if backend.closes.Load() != 1 {
		t.Fatal("failed startup did not close its backend")
	}
	if err := os.WriteFile(filepath.Join(dir, "identity.json"), []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	called := false
	_, err := start(context.Background(), Config{StateDir: dir}, func(*internalhost.State, Config) transportBackend {
		called = true
		return backend
	})
	if err == nil || called {
		t.Fatal("corrupt state was replaced or a backend was started")
	}
}

func TestInvalidConfigDoesNotCreateBackend(t *testing.T) {
	for _, cfg := range []Config{
		{StateDir: "relative"},
		{StateDir: filepath.Join(t.TempDir(), "tailcat"), ServicePort: -1},
		{StateDir: filepath.Join(t.TempDir(), "tailcat"), ServicePort: 65536},
		{StateDir: filepath.Join(t.TempDir(), "tailcat"), Region: &tailcfg.DERPRegion{RegionID: 999, Nodes: []*tailcfg.DERPNode{nil}}},
	} {
		called := false
		_, err := start(context.Background(), cfg, func(*internalhost.State, Config) transportBackend {
			called = true
			return &fakeBackend{}
		})
		if err == nil || called {
			t.Fatal("invalid configuration reached transport startup")
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	called := false
	_, err := start(ctx, Config{StateDir: filepath.Join(t.TempDir(), "tailcat")}, func(*internalhost.State, Config) transportBackend {
		called = true
		return &fakeBackend{}
	})
	if !errors.Is(err, context.Canceled) || called {
		t.Fatal("cancelled acquisition reached transport startup")
	}
}

func TestBackendRestrictsPortsAndUsesPersistedRegion(t *testing.T) {
	state, err := internalhost.LoadState(filepath.Join(t.TempDir(), "tailcat"))
	if err != nil {
		t.Fatal(err)
	}
	allowed := key.NewNode().Public()
	cfg := Config{AllowClient: func(k key.NodePublic) bool { return k == allowed }}
	s := newBackend(state, cfg).(*tailcat.Server)
	if !s.Key.Equal(state.Key) || !s.PresharedKey.Equal(state.PresharedKey) || s.Region != state.Region || s.RegionID != 0 || s.DERPMapURL != "" {
		t.Fatal("backend discarded the complete persisted identity or region")
	}
	if s.ServedTCPPorts == nil || len(s.ServedTCPPorts) != 0 || s.ServedUDPPorts == nil || len(s.ServedUDPPorts) != 0 || s.OnTCPForward != nil || s.OnUDPForward != nil {
		t.Fatal("backend exposed ports or forwarding beyond its explicit listener")
	}
	if s.AllowClient == nil || !s.AllowClient(allowed) || s.AllowClient(key.NewNode().Public()) {
		t.Fatal("backend ignored the configured transport admission hook")
	}
	region := &tailcfg.DERPRegion{RegionID: 999, Nodes: []*tailcfg.DERPNode{{HostName: "relay.invalid"}}}
	cfg.Region = region
	if newBackend(state, cfg).(*tailcat.Server).Region != region {
		t.Fatal("complete DERP region override was ignored")
	}
}

type statusBackend struct {
	*fakeBackend
	peer   key.NodePublic
	status *ipnstate.Status
}

func (b *statusBackend) PeerKey(net.Addr) (key.NodePublic, bool) { return b.peer, !b.peer.IsZero() }
func (b *statusBackend) Status() *ipnstate.Status                { return b.status }

func TestBindPeerKeepsAcceptedIdentity(t *testing.T) {
	conn, remote := net.Pipe()
	defer conn.Close()
	defer remote.Close()
	first, other := key.NewNode().Public(), key.NewNode().Public()
	backend := &statusBackend{peer: first, status: &ipnstate.Status{Peer: map[key.NodePublic]*ipnstate.PeerStatus{
		first: {CurAddr: "secret.address", Relay: "secret.region", RxBytes: 20, TxBytes: 30},
		other: {PeerRelay: "secret.peer", RxBytes: 999},
	}}}
	l := &Listener{backend: backend, closed: make(chan struct{})}
	probe := l.BindPeer(conn)
	backend.peer = other
	if got, ok := probe(); !ok || got != (PeerSample{Direct: true, RelayAvailable: true, Rx: 20, Tx: 30}) {
		t.Fatal("incorrect peer attribution")
	}
	delete(backend.status.Peer, first)
	if _, ok := probe(); ok {
		t.Fatal("fell back to unrelated peer")
	}
	otherProbe := l.BindPeer(conn)
	if got, ok := otherProbe(); !ok || !got.PeerRelay || got.Direct {
		t.Fatal("missing peer relay")
	}
	close(l.closed)
	if _, ok := otherProbe(); ok {
		t.Fatal("sampled closed backend")
	}
}
