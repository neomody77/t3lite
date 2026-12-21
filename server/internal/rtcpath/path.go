//go:build tailcatrtc

// Package rtcpath promotes an admitted tailcat peer to a probed WebRTC path.
package rtcpath

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/logging"
	"github.com/pion/webrtc/v4"
	"github.com/tailscale/tailcat"
	"tailscale.com/types/key"
)

type Options struct {
	// STUN must be empty or a trusted self-hosted stun:host:port.
	STUN string
	// LimitedRetries applies only to SCTP datagrams, never to application requests.
	LimitedRetries bool
	// OnDirect runs synchronously. Pause bulk transfers on false before returning.
	OnDirect func(bool)
	// DisconnectGrace defaults to 1500ms. Non-positive values disable it.
	DisconnectGrace *time.Duration
	// OnPause suspends bulk transfers within an already direct generation.
	// On retirement OnDirect(false) precedes OnPause(false).
	OnPause func(bool)
	// OnBuffered samples DataChannel queued bytes every 100ms while direct.
	OnBuffered func(uint64)
	// BulkProbes enables rate-limited 1200-byte observation replies.
	BulkProbes bool
}

func (opts Options) channelInit() *webrtc.DataChannelInit {
	ordered, retries := false, uint16(0)
	if opts.LimitedRetries {
		retries = 2
	}
	return &webrtc.DataChannelInit{Ordered: &ordered, MaxRetransmits: &retries}
}

const (
	label  = "tailcat-wg-v1"
	maxSDP = 128 << 10
	tick   = time.Second
	stale  = 5 * tick
	setup  = 15 * time.Second
)

var hostName = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)

func ValidSTUN(url string) bool {
	if url == "" {
		return true
	}
	addr, ok := strings.CutPrefix(url, "stun:")
	host, port, err := net.SplitHostPort(addr)
	n, e := strconv.ParseUint(port, 10, 16)
	if !ok || err != nil || e != nil || n == 0 || len(port) > 5 || len(host) > 253 {
		return false
	}
	if strings.HasPrefix(addr, "[") {
		ip, err := netip.ParseAddr(host)
		return err == nil && ip.Is6() && ip.Zone() == ""
	}
	for part := range strings.SplitSeq(host, ".") {
		if !hostName.MatchString(part) {
			return false
		}
	}
	return true
}

// Each direction uses a big-endian length, version byte, uint32 generation,
// and UTF-8 SDP (server offer, client answer). Empty SDP retires a generation.
type frame struct {
	id  uint32
	sdp string
}

var errControl = errors.New("rtcpath: control stream failed")

func readFrame(c io.Reader) (frame, error) {
	var header [9]byte
	if _, err := io.ReadFull(c, header[:]); err != nil {
		return frame{}, errControl
	}
	n, id := binary.BigEndian.Uint32(header[:]), binary.BigEndian.Uint32(header[5:])
	if n < 5 || n > maxSDP+5 || header[4] != 1 || id == 0 {
		return frame{}, errControl
	}
	body := make([]byte, n-5)
	if _, err := io.ReadFull(c, body); err != nil {
		return frame{}, errControl
	}
	return frame{id, string(body)}, nil
}
func writeFrame(c net.Conn, id uint32, sdp string) error {
	if len(sdp) > maxSDP || c.SetWriteDeadline(time.Now().Add(stale)) != nil {
		return errControl
	}
	b := make([]byte, 9+len(sdp))
	binary.BigEndian.PutUint32(b, uint32(len(sdp)+5))
	b[4] = 1
	binary.BigEndian.PutUint32(b[5:], id)
	copy(b[9:], sdp)
	if n, err := c.Write(b); err != nil || n != len(b) {
		return errControl
	}
	return nil
}

// Run owns control, which the caller must authenticate and bind to peer.
// One reader observes disconnects even during gathering, probing and backoff.
func Run(ctx context.Context, srv *tailcat.Server, peer key.NodePublic, control net.Conn, opts Options) error {
	if control == nil {
		return errControl
	}
	defer control.Close()
	if srv == nil || peer.IsZero() || !ValidSTUN(opts.STUN) {
		return errors.New("rtcpath: invalid configuration")
	}
	if opts.OnDirect == nil {
		opts.OnDirect = func(bool) {}
	}
	opts.OnDirect(false)
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	stop := context.AfterFunc(ctx, func() { control.Close() })
	defer stop()
	answers := make(chan frame, 4)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			f, err := readFrame(control)
			if err != nil {
				cancel(err)
				return
			}
			select {
			case answers <- f:
			default:
				cancel(errControl)
				return
			}
		}
	}()
	defer func() { control.Close(); <-done }()
	delay := time.Second
	for id := uint32(1); id != 0; id++ {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		stable, err := attempt(ctx, srv, peer, control, opts, id, answers)
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		if err != nil || writeFrame(control, id, "") != nil {
			return errControl
		}
		if stable {
			delay = time.Second
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(delay):
		}
		delay = min(30*time.Second, delay*2)
	}
	return errControl
}

func attempt(ctx context.Context, srv *tailcat.Server, peer key.NodePublic, c net.Conn, opts Options, id uint32, answers <-chan frame) (bool, error) {
	var se webrtc.SettingEngine
	se.LoggerFactory = &logging.DefaultLoggerFactory{Writer: io.Discard}
	se.SetICEMulticastDNSMode(ice.MulticastDNSModeQueryOnly)
	se.SetSCTPMaxMessageSize(65536)
	// Offer and answer gather sequentially. Keep time for the browser's
	// gathering and health probes even when STUN never responds.
	se.SetSTUNGatherTimeout(2 * time.Second)
	cfg := webrtc.Configuration{}
	if opts.STUN != "" {
		cfg.ICEServers = []webrtc.ICEServer{{URLs: []string{opts.STUN}}}
	}
	pc, err := webrtc.NewAPI(webrtc.WithSettingEngine(se)).NewPeerConnection(cfg)
	if err != nil {
		return false, nil
	}
	defer pc.Close()
	dc, err := pc.CreateDataChannel(label, opts.channelInit())
	if err != nil {
		return false, nil
	}
	opened, closed := make(chan struct{}), make(chan struct{})
	finish := sync.OnceFunc(func() { close(closed) })
	signals := newSignals()
	pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		switch state {
		case webrtc.PeerConnectionStateFailed, webrtc.PeerConnectionStateClosed:
			finish()
		case webrtc.PeerConnectionStateDisconnected:
			signals.interrupt()
		default:
			signals.notify()
		}
	})
	transport := pc.SCTP().Transport().ICETransport()
	transport.OnSelectedCandidatePairChange(func(pair *webrtc.ICECandidatePair) {
		switch selected(pc.ConnectionState(), pair) {
		case rejected:
			finish()
		case missing:
			signals.interrupt()
		default:
			signals.notify()
		}
	})
	dc.OnOpen(func() { close(opened) })
	dc.OnClose(finish)
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		return false, nil
	}
	gathered := webrtc.GatheringCompletePromise(pc)
	if pc.SetLocalDescription(offer) != nil {
		return false, nil
	}
	select {
	case <-ctx.Done():
		return false, nil
	case <-time.After(setup):
		return false, nil
	case <-closed:
		return false, nil
	case <-gathered:
	}
	local := pc.LocalDescription()
	if local == nil || local.SDP == "" {
		return false, nil
	}
	if err := writeFrame(c, id, local.SDP); err != nil {
		return false, err
	}
	timeout := time.After(2 * setup)
	answered := false
	for {
		select {
		case <-ctx.Done():
			return false, nil
		case <-timeout:
			return false, nil
		case <-closed:
			return false, nil
		case f := <-answers:
			if f.id < id {
				continue
			}
			if f.id > id {
				return false, errControl
			}
			if answered || f.sdp == "" || pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: f.sdp}) != nil {
				return false, nil
			}
			answered = true
		case <-opened:
			return monitor(ctx, srv, peer, opts, pc, dc, id, answers, closed, signals), nil
		}
	}
}

func allowed(t webrtc.ICECandidateType) bool {
	return t == webrtc.ICECandidateTypeHost || t == webrtc.ICECandidateTypeSrflx || t == webrtc.ICECandidateTypePrflx
}

type selection uint8

const (
	missing selection = iota
	direct
	rejected
)

func selected(state webrtc.PeerConnectionState, pair *webrtc.ICECandidatePair) selection {
	if state == webrtc.PeerConnectionStateFailed || state == webrtc.PeerConnectionStateClosed {
		return rejected
	}
	if pair != nil {
		for _, c := range []*webrtc.ICECandidate{pair.Local, pair.Remote} {
			if c != nil && !allowed(c.Typ) {
				return rejected
			}
		}
		if state == webrtc.PeerConnectionStateConnected && pair.Local != nil && pair.Remote != nil {
			return direct
		}
	}
	return missing
}
func wgData(b []byte) bool {
	return len(b) >= 32 && len(b) <= 65535 && binary.LittleEndian.Uint32(b) == 4
}

// Five-byte probes cannot overlap WireGuard packets. Ready pings advertise
// that this side has a selected non-relay pair and a recent round trip.
const (
	ping  byte = 1
	pong  byte = 2
	ready byte = 3
)

type health struct {
	seq, ack             uint32
	lastAck, remoteReady time.Time
}

func (h *health) confirmed(now time.Time) bool {
	return !h.lastAck.IsZero() && !h.remoteReady.IsZero() && now.Sub(h.lastAck) < stale && now.Sub(h.remoteReady) < stale
}

func (h *health) observe(b []byte, now time.Time) {
	n := binary.BigEndian.Uint32(b[1:])
	switch b[0] {
	case pong:
		if n > h.ack && n <= h.seq && h.seq-n < 5 {
			h.ack = n
			h.lastAck = now
		}
	case ready:
		h.remoteReady = now
	}
}
func monitor(ctx context.Context, srv *tailcat.Server, peer key.NodePublic, opts Options, pc *webrtc.PeerConnection, dc *webrtc.DataChannel, id uint32, answers <-chan frame, closed <-chan struct{}, signals *pathSignals) bool {
	current := func() selection {
		if dc.ReadyState() != webrtc.DataChannelStateOpen {
			return rejected
		}
		pair, err := pc.SCTP().Transport().ICETransport().GetSelectedCandidatePair()
		if err != nil {
			pair = nil
		}
		return selected(pc.ConnectionState(), pair)
	}
	send := func(b []byte) bool {
		return !signals.retired.Load() && dc.ReadyState() == webrtc.DataChannelStateOpen && dc.BufferedAmount() < 1<<20 && dc.Send(b) == nil
	}
	path, err := srv.OpenPacketPath(peer, func(b []byte) bool {
		return signals.forward(b, send, current)
	})
	if err != nil {
		return false
	}
	defer path.Close()
	defer signals.retired.Store(true)
	if path.SetRelayBudget(524288, 32768) != nil {
		return false
	}
	probes := make(chan observation, 16)
	var bulk bulkResponder
	dc.OnMessage(func(m webrtc.DataChannelMessage) {
		if signals.retired.Load() || m.IsString {
			return
		}
		if len(m.Data) == 5 {
			select {
			case probes <- observation{[5]byte(m.Data), time.Now()}:
			default:
			}
		} else if wgData(m.Data) {
			path.Receive(m.Data)
		} else if opts.BulkProbes && signals.active.Load() {
			bulk.respond(m.Data, time.Now(), send)
		}
	})
	return signals.watch(ctx, opts, id, answers, closed, probes, current, send, dc.BufferedAmount)
}
