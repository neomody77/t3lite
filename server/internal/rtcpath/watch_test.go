//go:build tailcatrtc

package rtcpath

import (
	"bytes"
	"context"
	"encoding/binary"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pion/webrtc/v4"
)

func TestSelection(t *testing.T) {
	host := &webrtc.ICECandidate{Typ: webrtc.ICECandidateTypeHost}
	relay := &webrtc.ICECandidate{Typ: webrtc.ICECandidateTypeRelay}
	pair := &webrtc.ICECandidatePair{Local: host, Remote: host}
	for _, tt := range []struct {
		state webrtc.PeerConnectionState
		pair  *webrtc.ICECandidatePair
		want  selection
	}{
		{webrtc.PeerConnectionStateConnected, pair, direct},
		{webrtc.PeerConnectionStateDisconnected, pair, missing},
		{webrtc.PeerConnectionStateConnected, nil, missing},
		{webrtc.PeerConnectionStateConnected, &webrtc.ICECandidatePair{Local: host}, missing},
		{webrtc.PeerConnectionStateDisconnected, &webrtc.ICECandidatePair{Local: relay}, rejected},
		{webrtc.PeerConnectionStateConnected, &webrtc.ICECandidatePair{Local: host, Remote: relay}, rejected},
		{webrtc.PeerConnectionStateFailed, nil, rejected},
		{webrtc.PeerConnectionStateClosed, pair, rejected},
	} {
		if got := selected(tt.state, tt.pair); got != tt.want {
			t.Errorf("%v: got %v want %v", tt.state, got, tt.want)
		}
	}
}

func TestBulkResponder(t *testing.T) {
	var r bulkResponder
	now := time.Now()
	req := make([]byte, 1200)
	req[0] = 0x71
	binary.BigEndian.PutUint32(req[1:], 0xf9123456)
	want := bytes.Clone(req)
	want[0] = 0x72
	calls := 0
	send := func(b []byte) bool {
		calls++
		if !bytes.Equal(b, want) {
			t.Fatal("wrong bulk reply")
		}
		return true
	}
	bad := bytes.Clone(req)
	bad[1199] = 1
	for _, b := range [][]byte{nil, req[:1199], append(bytes.Clone(req), 0), want, bad} {
		r.respond(b, now, send)
	}
	if calls != 0 {
		t.Fatal("answered malformed probe")
	}
	r.respond(req, now, send)
	r.respond(req, now.Add(99*time.Millisecond), send)
	if calls != 1 {
		t.Fatal("rate limit", calls)
	}
	r.respond(req, now.Add(100*time.Millisecond), send)
	if calls != 2 {
		t.Fatal("no refill")
	}
}

type watchFixture struct {
	*pathSignals
	state   atomic.Uint32
	input   chan observation
	answers chan frame
	closed  chan struct{}
	events  []string
	changes chan string
	sent    [5]byte
	buffer  uint64
	cancel  context.CancelFunc
}

func (f *watchFixture) observe(kind byte, n uint32) {
	b := [5]byte{kind}
	binary.BigEndian.PutUint32(b[1:], n)
	f.input <- observation{b, time.Now()}
	synctest.Wait()
}
func (f *watchFixture) expect(t *testing.T, want ...string) {
	t.Helper()
	synctest.Wait()
	for len(f.changes) > 0 {
		f.events = append(f.events, <-f.changes)
	}
	if !slices.Equal(f.events, want) {
		t.Fatalf("got %v want %v", f.events, want)
	}
}
func startWatch(t *testing.T, grace *time.Duration) *watchFixture {
	ctx, cancel := context.WithCancel(t.Context())
	f := &watchFixture{
		pathSignals: newSignals(), input: make(chan observation),
		answers: make(chan frame), closed: make(chan struct{}), cancel: cancel, changes: make(chan string, 16),
	}
	f.state.Store(uint32(direct))
	opts := Options{
		DisconnectGrace: grace,
		OnDirect: func(v bool) {
			if v {
				f.changes <- "direct"
			} else {
				f.changes <- "retire"
			}
		},
		OnPause: func(v bool) {
			if v {
				f.changes <- "pause"
			} else {
				f.changes <- "unpause"
			}
		},
		OnBuffered: func(v uint64) { f.buffer = v },
	}
	go f.watch(ctx, opts, 1, f.answers, f.closed, f.input,
		func() selection { return selection(f.state.Load()) },
		func(b []byte) bool { f.sent = [5]byte(b); return true },
		func() uint64 { return 499 },
	)
	synctest.Wait()
	f.observe(pong, 1)
	f.observe(ready, 9)
	f.expect(t, "direct")
	return f
}
func TestRecoverDirect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := startWatch(t, nil)
		defer f.cancel()
		f.state.Store(uint32(missing))
		wg := make([]byte, 32)
		wg[0] = 4
		calls := 0
		forward := func(b []byte, ok bool) bool {
			return f.forward(b, func([]byte) bool { calls++; return ok }, func() selection { return selection(f.state.Load()) })
		}
		if !forward(wg, false) {
			t.Fatal("failure before callback leaked to relay")
		}
		f.expect(t, "direct", "pause")
		if !forward(wg, true) || !forward(wg, false) || forward(wg[:31], false) || calls != 3 {
			t.Fatal("paused packet handling", calls)
		}
		time.Sleep(300 * time.Millisecond)
		synctest.Wait()
		if f.buffer != 499 {
			t.Fatal("missing buffer sample")
		}
		f.state.Store(uint32(direct))
		f.notify()
		synctest.Wait()
		if f.sent[0] != ping {
			t.Fatal("did not start fresh probe")
		}
		seq := binary.BigEndian.Uint32(f.sent[1:])
		f.observe(pong, seq-1)
		f.observe(ready, 9)
		f.observe(pong, seq)
		f.expect(t, "direct", "pause")
		if f.sent[0] != ready {
			t.Fatal("waiting for peer before sending ready")
		}
		f.observe(ready, 10)
		f.expect(t, "direct", "pause", "unpause")
		if forward(wg, false) {
			t.Fatal("stale grace")
		}
		time.Sleep(2 * time.Second)
		f.expect(t, "direct", "pause", "unpause")
		f.interrupt()
		f.expect(t, "direct", "pause", "unpause", "pause")
		seq = binary.BigEndian.Uint32(f.sent[1:])
		f.observe(ready, 11)
		f.expect(t, "direct", "pause", "unpause", "pause")
		f.observe(pong, seq)
		f.expect(t, "direct", "pause", "unpause", "pause", "unpause")
	})
}
func TestFixedGrace(t *testing.T) {
	for _, d := range []time.Duration{0, 257 * time.Millisecond, 1500 * time.Millisecond, 5 * time.Second} {
		t.Run(d.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				opt := &d
				if d == 1500*time.Millisecond {
					opt = nil
				}
				f := startWatch(t, opt)
				defer f.cancel()
				f.state.Store(uint32(missing))
				f.interrupt()
				if d == 0 {
					f.expect(t, "direct", "retire")
					return
				}
				f.expect(t, "direct", "pause")
				time.Sleep(125 * time.Millisecond)
				synctest.Wait()
				f.state.Store(uint32(direct))
				f.notify()
				synctest.Wait()
				f.interrupt()
				synctest.Wait()
				time.Sleep(min(d, 3*time.Second) - 125*time.Millisecond - time.Nanosecond)
				f.expect(t, "direct", "pause")
				time.Sleep(time.Nanosecond)
				f.expect(t, "direct", "pause", "retire", "unpause")
			})
		})
	}
}
func TestImmediateRetirement(t *testing.T) {
	for _, cause := range []string{"rejected", "closed", "revoked", "cancel"} {
		t.Run(cause, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := startWatch(t, nil)
				defer f.cancel()
				f.state.Store(uint32(missing))
				f.interrupt()
				f.expect(t, "direct", "pause")
				switch cause {
				case "rejected":
					f.state.Store(uint32(rejected))
					f.notify()
				case "closed":
					close(f.closed)
				case "revoked":
					f.answers <- frame{id: 1}
				case "cancel":
					f.cancel()
				}
				f.expect(t, "direct", "pause", "retire", "unpause")
			})
		})
	}
}

func TestPairMissingWithoutCallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := startWatch(t, nil)
		defer f.cancel()
		f.state.Store(uint32(missing))
		time.Sleep(sampleInterval)
		f.expect(t, "direct", "pause")
		f.observe(ready, 10)
		f.state.Store(uint32(direct))
		time.Sleep(sampleInterval)
		synctest.Wait()
		if f.sent[0] != ping {
			t.Fatal("missing fresh ping")
		}
		f.observe(pong, binary.BigEndian.Uint32(f.sent[1:]))
		f.observe(ready, 10)
		f.expect(t, "direct", "pause")
		f.observe(ready, 11)
		f.expect(t, "direct", "pause", "unpause")
	})
}
