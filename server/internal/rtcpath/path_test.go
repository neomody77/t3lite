//go:build tailcatrtc

package rtcpath

import (
	"bytes"
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/pion/stun/v4"
	"github.com/pion/webrtc/v4"
	"github.com/tailscale/tailcat"
	"tailscale.com/types/key"
)

func TestSTUN(t *testing.T) {
	for _, url := range []string{"", "stun:localhost:3478", "stun:[::1]:65535", "stun:127.0.0.1:1"} {
		if !ValidSTUN(url) {
			t.Errorf("rejected %q", url)
		}
	}
	for _, url := range []string{"turn:localhost:3478", "stun:localhost", "stun:localhost:0", "stun:localhost:65536", "stun:user@localhost:1", "stun:localhost:1?transport=tcp", "stun:[::1%en0]:1", "stun:localhost:1\n"} {
		if ValidSTUN(url) {
			t.Errorf("accepted %q", url)
		}
	}
}

func TestGatherOffer(t *testing.T) {
	for _, mode := range []string{"silent", "binding"} {
		t.Run(mode, func(t *testing.T) {
			udp, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
			if err != nil {
				t.Fatal(err)
			}
			defer udp.Close()
			a, b := net.Pipe()
			defer b.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			done := make(chan error, 1)
			go func() {
				done <- Run(ctx, &tailcat.Server{}, key.NewNode().Public(), a, Options{STUN: "stun:" + udp.LocalAddr().String()})
			}()
			defer func() {
				cancel()
				if err := <-done; !errors.Is(err, context.Canceled) {
					t.Errorf("unexpected exit: %v", err)
				}
			}()
			deadline, _ := ctx.Deadline()
			udp.SetReadDeadline(deadline)
			buf := make([]byte, 2048)
			n, src, err := udp.ReadFromUDP(buf)
			if err != nil {
				t.Fatal(err)
			}
			req := &stun.Message{Raw: buf[:n]}
			if req.Decode() != nil || req.Type != stun.BindingRequest {
				t.Fatal("expected Binding request")
			}
			if mode == "binding" {
				res := stun.MustBuild(stun.NewTransactionIDSetter(req.TransactionID), stun.BindingSuccess, &stun.XORMappedAddress{IP: src.IP, Port: src.Port})
				if _, err := udp.WriteToUDP(res.Raw, src); err != nil {
					t.Fatal(err)
				}
			}
			offer, err := readFrame(b)
			if err != nil || offer.sdp == "" {
				t.Fatalf("missing offer before deadline: %v", err)
			}
			if strings.Contains(offer.sdp, " typ srflx") != (mode == "binding") {
				t.Fatal("unexpected server-reflexive candidate state")
			}
		})
	}
}

func TestWire(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	done := make(chan error, 1)
	go func() { done <- writeFrame(a, 7, "v=0") }()
	raw := make([]byte, 12)
	for i := range raw {
		if _, err := b.Read(raw[i : i+1]); err != nil {
			t.Fatal(err)
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, []byte{0, 0, 0, 8, 1, 0, 0, 0, 7, 'v', '=', '0'}) {
		t.Fatal("wire format")
	}
	f, err := readFrame(bytes.NewReader(raw))
	if err != nil || f != (frame{7, "v=0"}) {
		t.Fatal(f, err)
	}
	for _, bad := range [][]byte{raw[:11], {0, 0, 0, 4, 1, 0, 0, 0, 1}, {0, 2, 0, 6, 1, 0, 0, 0, 1}, {0, 0, 0, 5, 2, 0, 0, 0, 1}, {0, 0, 0, 5, 1, 0, 0, 0, 0}} {
		if _, err := readFrame(bytes.NewReader(bad)); err == nil {
			t.Fatal("accepted invalid frame")
		}
	}
}
func TestUnorderedChannelPolicy(t *testing.T) {
	for limited, want := range map[bool]uint16{false: 0, true: 2} {
		init := (Options{LimitedRetries: limited}).channelInit()
		if init.Ordered == nil || *init.Ordered || init.MaxPacketLifeTime != nil || init.MaxRetransmits == nil || *init.MaxRetransmits != want {
			t.Fatalf("unexpected channel policy for limited=%t", limited)
		}
	}
}

func TestHealth(t *testing.T) {
	if allowed(webrtc.ICECandidateTypeRelay) || allowed(webrtc.ICECandidateTypeUnknown) || !allowed(webrtc.ICECandidateTypeHost) || !allowed(webrtc.ICECandidateTypeSrflx) || !allowed(webrtc.ICECandidateTypePrflx) {
		t.Fatal("ICE policy")
	}
	now := time.Now()
	h := health{seq: 8}
	for _, n := range []byte{0, 1, 3, 9} {
		h.observe([]byte{pong, 0, 0, 0, n}, now)
	}
	if !h.lastAck.IsZero() {
		t.Fatal("stale or future pong")
	}
	h.observe([]byte{pong, 0, 0, 0, 8}, now)
	h.observe([]byte{pong, 0, 0, 0, 8}, now.Add(stale))
	if h.lastAck != now || !h.remoteReady.IsZero() || h.confirmed(now) {
		t.Fatal("duplicate pong or false readiness")
	}
	h.observe([]byte{ready, 0, 0, 0, 9}, now)
	if h.remoteReady != now || !h.confirmed(now) || h.confirmed(now.Add(stale)) {
		t.Fatal("missing or expired readiness")
	}
}
func TestCancelOwnsControl(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := Run(ctx, &tailcat.Server{}, key.NewNode().Public(), a, Options{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := b.Read(make([]byte, 1)); err == nil {
		t.Fatal("control still open")
	}
}
