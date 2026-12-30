//go:build tailcatrtc

package rtc

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/subtle"
	"encoding/binary"
	"encoding/json/v2"
	"errors"
	"io"
	"net"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/pion/webrtc/v4"
	"github.com/tailscale/tailcat"
	"t3lite.local/server/internal/auth"
	"t3lite.local/server/internal/connview"
	"t3lite.local/server/internal/rtcpath"
	"tailscale.com/types/key"
	"tailscale.com/wgengine/filter"
)

const (
	maxFrame         = 65536
	rpcGzipFrameType = byte(3)
	rpcGzipMinBytes  = 1024
)

var rpcGzipPool = sync.Pool{
	New: func() any {
		w, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
		return w
	},
}

var errFrame = errors.New("invalid RTC frame")

type webServer struct {
	*tailcat.Server
	business, control, rpc tailcat.ContextListener
}

// Pin the first PSK-authenticated client, not just the first TCP remote address.
type peerPin struct {
	mu   sync.Mutex
	peer key.NodePublic
}

func (p *peerPin) allow(k key.NodePublic) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if k.IsZero() {
		return false
	}
	if p.peer.IsZero() {
		p.peer = k
	}
	return p.peer == k
}

func (h *webHandler) start(ctx context.Context) (*webServer, error) {
	pin := new(peerPin)
	lastPort := uint16(8889)
	if h.rpc != nil {
		lastPort = 8890
	}
	s := &tailcat.Server{Key: key.NewNode(), PresharedKey: tailcat.NewPresharedKey(), Region: h.region, AllowClient: pin.allow, Logf: func(string, ...any) {}, ServedTCPPorts: []filter.PortRange{{First: 8888, Last: lastPort}}, ServedUDPPorts: []filter.PortRange{}}
	business, err := s.Listen(ctx, "tcp", ":8888")
	if err != nil {
		s.Close()
		return nil, err
	}
	if err = s.SetSharedRelayBudget(h.perServer, 32768); err != nil {
		s.Close()
		return nil, err
	}
	control, err := s.Listen(ctx, "tcp", ":8889")
	if err != nil {
		s.Close()
		return nil, err
	}
	srv := &webServer{Server: s, business: business.(tailcat.ContextListener), control: control.(tailcat.ContextListener)}
	if h.rpc != nil {
		listener, err := s.Listen(ctx, "tcp", ":8890")
		if err != nil {
			s.Close()
			return nil, err
		}
		srv.rpc = listener.(tailcat.ContextListener)
	}
	return srv, nil
}

func readFrame(r io.Reader, limit uint32) (webrtc.DataChannelMessage, error) {
	var msg webrtc.DataChannelMessage
	var header [5]byte
	if _, err := io.ReadFull(r, header[:4]); err != nil {
		return msg, err
	}
	n := binary.BigEndian.Uint32(header[:4])
	if n < 2 || n > limit {
		return msg, errFrame
	}
	if _, err := io.ReadFull(r, header[4:]); err != nil {
		return msg, err
	}
	if header[4] != 1 && header[4] != 2 {
		return msg, errFrame
	}
	msg.IsString = header[4] == 1
	msg.Data = make([]byte, n-1)
	if _, err := io.ReadFull(r, msg.Data); err != nil {
		return msg, err
	}
	if msg.IsString && !utf8.Valid(msg.Data) {
		return msg, errFrame
	}
	return msg, nil
}
func writeFrame(w io.Writer, data []byte, text bool) error {
	return writeLimitedFrame(w, data, text, maxFrame)
}
func writeLimitedFrame(w io.Writer, data []byte, text bool, limit int) error {
	if len(data) == 0 || len(data) >= limit || text && !utf8.Valid(data) {
		return errFrame
	}
	b := make([]byte, 5+len(data))
	binary.BigEndian.PutUint32(b, uint32(1+len(data)))
	b[4] = 2
	if text {
		b[4] = 1
	}
	copy(b[5:], data)
	n, err := w.Write(b)
	if err == nil && n != len(b) {
		return io.ErrShortWrite
	}
	return err
}
func writeRPCFrame(w io.Writer, data []byte, compressGzip bool, limit int) error {
	if compressGzip && len(data) >= rpcGzipMinBytes && utf8.Valid(data) {
		var buf bytes.Buffer
		gz := rpcGzipPool.Get().(*gzip.Writer)
		gz.Reset(&buf)
		_, wErr := gz.Write(data)
		cErr := gz.Close()
		rpcGzipPool.Put(gz)
		if wErr == nil && cErr == nil && buf.Len() > 0 && buf.Len() < len(data) && buf.Len() < limit {
			compressed := buf.Bytes()
			b := make([]byte, 5+len(compressed))
			binary.BigEndian.PutUint32(b, uint32(1+len(compressed)))
			b[4] = rpcGzipFrameType
			copy(b[5:], compressed)
			n, err := w.Write(b)
			if err == nil && n != len(b) {
				return io.ErrShortWrite
			}
			return err
		}
	}
	return writeLimitedFrame(w, data, true, limit)
}
func readRPCFrame(r io.Reader, allowGzip bool, limit uint32) ([]byte, error) {
	var header [5]byte
	if _, err := io.ReadFull(r, header[:4]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(header[:4])
	if n < 2 || n > limit {
		return nil, errFrame
	}
	if _, err := io.ReadFull(r, header[4:]); err != nil {
		return nil, err
	}
	payload := make([]byte, n-1)
	if _, err := io.ReadFull(r, payload); err != nil {
		return nil, err
	}
	switch header[4] {
	case 1:
		if !utf8.Valid(payload) {
			return nil, errFrame
		}
		return payload, nil
	case rpcGzipFrameType:
		if !allowGzip {
			return nil, errFrame
		}
		gz, err := gzip.NewReader(bytes.NewReader(payload))
		if err != nil {
			return nil, errFrame
		}
		out, readErr := io.ReadAll(io.LimitReader(gz, int64(limit)))
		closeErr := gz.Close()
		if readErr != nil || closeErr != nil || len(out) >= int(limit) || !utf8.Valid(out) {
			return nil, errFrame
		}
		return out, nil
	default:
		return nil, errFrame
	}
}

type webAuth struct {
	Type        string `json:"type"`
	Version     int    `json:"version"`
	Role        string `json:"role"`
	Token       string `json:"token"`
	Environment string `json:"environmentId"`
}

func (h *webHandler) verifyRPCAuth(c net.Conn, session *auth.Session, token string, until time.Time) (bool, string) {
	if c.SetDeadline(until) != nil {
		return false, ""
	}
	m, err := readFrame(c, 4097)
	if err != nil || !m.IsString {
		return false, ""
	}
	var rpc struct {
		webAuth
		Protocol    int    `json:"orchestrationProtocol"`
		Compression string `json:"compression,omitempty"`
	}
	if json.Unmarshal(m.Data, &rpc, json.RejectUnknownMembers(true)) != nil || rpc.Protocol != 2 {
		return false, ""
	}
	if rpc.Compression != "" && rpc.Compression != "gzip" {
		return false, ""
	}
	a := rpc.webAuth
	if !(a.Type == "auth" && a.Version == 1 && a.Role == "rpc" && a.Environment == h.env && subtle.ConstantTimeCompare([]byte(a.Token), []byte(token)) == 1 && h.owner(session)) {
		return false, ""
	}
	return true, rpc.Compression
}

func (h *webHandler) verifyAuth(c net.Conn, session *auth.Session, token, role string, until time.Time) bool {
	if role == "rpc" {
		ok, _ := h.verifyRPCAuth(c, session, token, until)
		return ok
	}
	if c.SetDeadline(until) != nil {
		return false
	}
	m, err := readFrame(c, 4097)
	if err != nil || !m.IsString {
		return false
	}
	var a webAuth
	if json.Unmarshal(m.Data, &a, json.RejectUnknownMembers(true)) != nil {
		return false
	}
	return a.Type == "auth" && a.Version == 1 && a.Role == role && a.Environment == h.env && subtle.ConstantTimeCompare([]byte(a.Token), []byte(token)) == 1 && h.owner(session)
}

func (h *webHandler) authenticate(c net.Conn, session *auth.Session, token, role string, until time.Time) bool {
	return h.verifyAuth(c, session, token, role, until) && h.ready(c) == nil
}

func (h *webHandler) readyWithCompression(c net.Conn, compression string) error {
	payload := map[string]any{"type": "ready", "version": 1, "environmentId": h.env}
	if compression != "" {
		payload["compression"] = compression
	}
	ready, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if err = writeFrame(c, ready, true); err != nil {
		return err
	}
	return c.SetDeadline(time.Time{})
}

func (h *webHandler) ready(c net.Conn) error {
	return h.readyWithCompression(c, "")
}

func (h *webHandler) serve(l *lease, session *auth.Session, srv *webServer, token string, limitedRetries bool) {
	var wg sync.WaitGroup
	defer wg.Wait()
	defer l.cancel()
	handshake, stop := context.WithTimeout(l.ctx, 45*time.Second)
	defer stop()
	deadline, _ := handshake.Deadline()
	// Before the asset loop starts, even a client that never dials must release
	// its server promptly when the paired session is revoked.
	wg.Go(func() {
		tick := time.NewTicker(2 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-handshake.Done():
				return
			case <-tick.C:
				if !h.owner(session) {
					l.cancel()
					return
				}
			}
		}
	})
	business, err := srv.business.AcceptContext(handshake)
	if err != nil {
		return
	}
	defer business.Close()
	srv.business.Close() // one attempt per role, even on authentication failure
	closeBusiness := context.AfterFunc(l.ctx, func() { business.Close() })
	defer closeBusiness()
	peer, ok := srv.PeerKey(business.RemoteAddr())
	if !ok || peer.IsZero() || !h.authenticate(business, session, token, "business", deadline) {
		return
	}
	gate := &directGate{parent: l.ctx, pacer: newBulkPacer()}
	wg.Go(func() { h.runBusiness(l, session, business, gate) })
	if srv.rpc != nil {
		wg.Go(func() { h.acceptRPC(l.ctx, session, srv, peer, token, gate) })
	}
	control, err := srv.control.AcceptContext(handshake)
	if err != nil {
		return
	}
	defer control.Close()
	srv.control.Close()
	closeControl := context.AfterFunc(l.ctx, func() { control.Close() })
	defer closeControl()
	other, ok := srv.PeerKey(control.RemoteAddr())
	if !ok || other != peer || !h.authenticate(control, session, token, "control", deadline) || handshake.Err() != nil {
		return
	}
	stop()
	_ = rtcpath.Run(l.ctx, srv.Server, peer, control, rtcpath.Options{
		STUN: h.stun, OnDirect: gate.change, LimitedRetries: limitedRetries,
		OnPause: gate.pause, OnBuffered: gate.pacer.sample, BulkProbes: true,
	})
}

// A new direct path gets a new cancellation tree. No request, body or credit
// from the retired generation is resubmitted after recovery.
type directGate struct {
	pacer   *bulkPacer
	parent  context.Context
	mu      sync.Mutex
	paused  bool
	retired bool
	current context.Context
	cancel  context.CancelFunc
}

func (g *directGate) change(on bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if on && g.current == nil {
		g.current, g.cancel = context.WithCancel(g.parent)
	}
	if !on && g.current != nil {
		g.cancel()
		g.retired = true
		g.paused = false
		g.current = nil
		g.cancel = nil
	}
}
func (g *directGate) pause(paused bool) {
	g.mu.Lock()
	g.paused = paused && g.current != nil
	g.mu.Unlock()
	g.pacer.pause(paused)
}

// Report the selected path, not a claim that every packet took it. A retired
// RPC must not inherit the state of a later generation on this lease.
func (g *directGate) path(generation context.Context) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	switch {
	case g.parent.Err() != nil || (generation != nil && generation != g.current):
		return "disconnected"
	case g.current == nil && g.retired:
		return "disconnected"
	case g.current == nil:
		return "negotiating"
	case g.paused:
		return "paused"
	default:
		return "direct"
	}
}

func (g *directGate) snapshot() context.Context { g.mu.Lock(); defer g.mu.Unlock(); return g.current }

func (h *webHandler) runBusiness(l *lease, session *auth.Session, c net.Conn, gate *directGate) {
	entry := connview.Track("rtc_assets_8888", func() string { return gate.path(nil) })
	defer entry.Close()
	p := newAssetPeer(l.ctx, l.cancel, h.Service, session)
	p.pacer = gate.pacer
	var writer sync.Mutex
	p.writeFrame = func(ctx context.Context, b []byte, text bool) bool {
		writer.Lock()
		defer writer.Unlock()
		if ctx.Err() != nil {
			return false
		}
		// A partially written frame cannot be rolled back. Retire the sockets if
		// a cancellation interrupts a binary write, never resume its bytes.
		if !text {
			stop := context.AfterFunc(ctx, l.cancel)
			defer stop()
		}
		if c.SetWriteDeadline(time.Now().Add(10*time.Second)) != nil || writeFrame(c, b, text) != nil {
			l.cancel()
			return false
		}
		entry.AddWritten(len(b))
		return true
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer l.cancel()
		for {
			m, err := readFrame(c, chunk+5)
			if err != nil {
				return
			}
			entry.AddRead(len(m.Data))
			select {
			case p.messages <- assetMessage{m, gate.snapshot()}:
			case <-l.ctx.Done():
				return
			}
		}
	}()
	p.serveMessages()
	l.cancel()
	c.Close()
	<-done
	p.wg.Wait()
}
