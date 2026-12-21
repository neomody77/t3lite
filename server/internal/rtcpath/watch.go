//go:build tailcatrtc

package rtcpath

import (
	"context"
	"encoding/binary"
	"sync/atomic"
	"time"
)

const sampleInterval = 100 * time.Millisecond

func (opts Options) grace() time.Duration {
	if opts.DisconnectGrace == nil {
		return 1500 * time.Millisecond
	}
	return min(3*time.Second, max(0, *opts.DisconnectGrace))
}

type observation struct {
	data [5]byte
	at   time.Time
}

// Coalesce notifications but retain the first outage even when connected
// follows disconnected before the monitor gets to run.
type pathSignals struct {
	wake                    chan struct{}
	loss                    atomic.Pointer[time.Time]
	active, paused, retired atomic.Bool
}

func newSignals() *pathSignals { return &pathSignals{wake: make(chan struct{}, 1)} }
func (s *pathSignals) notify() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}
func (s *pathSignals) interrupt() {
	if s.active.Load() {
		now := time.Now()
		s.loss.CompareAndSwap(nil, &now)
	}
	s.notify()
}
func (s *pathSignals) forward(b []byte, send func([]byte) bool, current func() selection) bool {
	if !s.active.Load() || !wgData(b) {
		return false
	}
	protected := s.paused.Load() || s.loss.Load() != nil
	if send(b) {
		return true
	}
	// A failed send can beat Pion's asynchronous state callback. During a
	// pause consume the packet locally so inner TCP, not DERP, retries it.
	if protected || s.paused.Load() || s.loss.Load() != nil {
		return true
	}
	if current() == missing {
		s.interrupt()
		return true
	}
	return false
}

func (s *pathSignals) watch(ctx context.Context, opts Options, id uint32, answers <-chan frame, closed <-chan struct{}, probes <-chan observation, current func() selection, send func([]byte) bool, buffered func() uint64) (stable bool) {
	start := time.Now()
	grace := opts.grace()
	var promoted, deadline, probing, nextProbe time.Time
	var timer *time.Timer
	var expiry <-chan time.Time
	samples := time.NewTicker(sampleInterval)
	defer samples.Stop()
	setPaused := func(v bool) {
		if s.paused.Swap(v) != v && opts.OnPause != nil {
			opts.OnPause(v)
		}
	}
	defer func() {
		if timer != nil {
			timer.Stop()
		}
		if s.active.Load() {
			stable = time.Since(promoted) >= 30*time.Second
			opts.OnDirect(false)
			s.active.Store(false)
			setPaused(false)
		}
	}()
	var h health
	var remoteSeq uint32
	s.notify() // Probe immediately on open.
	for {
		var event observation
		var sample bool
		select {
		case <-ctx.Done():
			return false
		case <-closed:
			return false
		case <-expiry:
			return false
		case f := <-answers:
			if f.id >= id {
				return false
			}
			continue
		case event = <-probes:
		case <-s.wake:
		case <-samples.C:
			sample = true
		}
		state := current()
		now := time.Now()
		if state == rejected || ctx.Err() != nil {
			return false
		}
		if sample && s.active.Load() && opts.OnBuffered != nil {
			opts.OnBuffered(buffered())
		}
		if s.active.Load() {
			if state == missing && !s.paused.Load() {
				s.interrupt()
			}
			if lost := s.loss.Load(); lost != nil {
				if deadline.IsZero() {
					deadline = lost.Add(grace)
					if !now.Before(deadline) {
						return false
					}
					timer = time.NewTimer(time.Until(deadline))
					expiry = timer.C
					setPaused(true)
				}
				s.loss.CompareAndSwap(lost, nil)
				probing = time.Time{}
			}
			if !deadline.IsZero() && !now.Before(deadline) {
				return false
			}
		}
		fresh := true
		if event.data[0] == ping || event.data[0] == ready {
			n := binary.BigEndian.Uint32(event.data[1:])
			fresh = n > remoteSeq
			remoteSeq = max(n, remoteSeq)
			reply := event.data
			reply[0] = pong
			send(reply[:])
		}
		if s.paused.Load() {
			if state != direct {
				probing = time.Time{}
				continue
			}
			if probing.IsZero() {
				// Keep sequence numbers monotonic across interruptions. No old pong
				// or queued ready can validate the newly selected pair.
				probing = now
				h = health{seq: h.seq, ack: h.seq}
				nextProbe = now
			}
		}
		firstAck := h.lastAck.IsZero()
		if fresh && !event.at.IsZero() && !event.at.Before(probing) {
			h.observe(event.data[:], event.at)
		}
		if state == direct && h.confirmed(now) {
			if !s.active.Load() {
				promoted = now
				s.active.Store(true)
				opts.OnDirect(true)
				nextProbe = now
			} else if s.paused.Load() && s.loss.Load() == nil {
				timer.Stop()
				timer = nil
				expiry = nil
				deadline = time.Time{}
				probing = time.Time{}
				setPaused(false)
				nextProbe = now
			}
		} else if s.active.Load() && !s.paused.Load() {
			return false
		} else if !s.active.Load() && now.Sub(start) >= setup {
			return false
		}
		if s.paused.Load() && firstAck && !h.lastAck.IsZero() {
			nextProbe = now
		}
		if !now.Before(nextProbe) {
			b := [5]byte{ping}
			// During recovery advertise readiness after our own round trip,
			// without waiting for the other side's ready.
			if s.active.Load() && (!s.paused.Load() || !h.lastAck.IsZero()) {
				b[0] = ready
			}
			h.seq++
			binary.BigEndian.PutUint32(b[1:], h.seq)
			send(b[:])
			nextProbe = now.Add(tick)
			if s.paused.Load() {
				nextProbe = now.Add(sampleInterval)
			}
		}
	}
}

// Pion dispatches incoming messages serially on the channel read loop.
// Bulk replies have their own limiter and never enter the health queue.
type bulkResponder struct{ next time.Time }

func (r *bulkResponder) respond(b []byte, now time.Time, send func([]byte) bool) {
	if len(b) != 1200 || b[0] != 0x71 || now.Before(r.next) {
		return
	}
	for _, v := range b[5:] {
		if v != 0 {
			return
		}
	}
	r.next = now.Add(100 * time.Millisecond)
	reply := [1200]byte{0x72}
	copy(reply[1:5], b[1:5])
	send(reply[:])
}
