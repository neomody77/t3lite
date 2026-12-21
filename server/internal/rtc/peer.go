package rtc

import (
	"context"
	"crypto/subtle"
	"encoding/binary"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/webrtc/v4"
	"t3lite.local/server/internal/auth"
)

const (
	chunk      = 16 << 10
	window     = 256 << 10
	maxStreams = 4
)

// Bind requests at arrival, not when a queued frame eventually gets handled.
// A message received on a relay must not become valid on a later direct path.
type assetMessage struct {
	webrtc.DataChannelMessage
	direct context.Context
}

type peer struct {
	ctx            context.Context
	cancel         context.CancelFunc
	service        *Service
	session        *auth.Session
	pc             *webrtc.PeerConnection
	pacer          *bulkPacer
	writeFrame     func(context.Context, []byte, bool) bool
	dc             atomic.Pointer[webrtc.DataChannel]
	messages       chan assetMessage
	streams        map[uint32]*stream
	seen           map[uint32]bool
	finished       chan uint32
	wg             sync.WaitGroup
	sent, received atomic.Int64
}

func newAssetPeer(ctx context.Context, cancel context.CancelFunc, s *Service, session *auth.Session) *peer {
	return &peer{ctx: ctx, cancel: cancel, service: s, session: session, messages: make(chan assetMessage, 128), streams: make(map[uint32]*stream), seen: make(map[uint32]bool), finished: make(chan uint32, maxStreams)}
}

func newPeer(ctx context.Context, cancel context.CancelFunc, s *Service, session *auth.Session, pc *webrtc.PeerConnection) *peer {
	p := newAssetPeer(ctx, cancel, s, session)
	p.pc = pc
	pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		switch state {
		case webrtc.PeerConnectionStateDisconnected, webrtc.PeerConnectionStateFailed, webrtc.PeerConnectionStateClosed:
			cancel()
		}
	})
	pc.OnDataChannel(func(dc *webrtc.DataChannel) {
		if dc.Label() != label || !dc.Ordered() || dc.Negotiated() || dc.MaxPacketLifeTime() != nil || dc.MaxRetransmits() != nil || !p.dc.CompareAndSwap(nil, dc) {
			cancel()
			return
		}
		dc.OnClose(cancel)
		dc.OnError(func(error) { cancel() })
		dc.OnMessage(func(msg webrtc.DataChannelMessage) {
			select {
			case p.messages <- assetMessage{msg, ctx}:
			default:
				cancel()
			}
		})
	})
	return p
}
func direct(pair *webrtc.ICECandidatePair) bool {
	return pair != nil && pair.Local != nil && pair.Remote != nil && pair.Local.Typ != webrtc.ICECandidateTypeRelay && pair.Remote.Typ != webrtc.ICECandidateTypeRelay
}
func (p *peer) run(token string) {
	defer p.cancel()
	select {
	case <-p.ctx.Done():
		return
	case <-time.After(15 * time.Second):
		return
	case msg := <-p.messages:
		var a struct {
			Type        string `json:"type"`
			Version     int    `json:"version"`
			Token       string `json:"token"`
			Environment string `json:"environmentId"`
		}
		if !msg.IsString || len(msg.Data) > 4096 || json.Unmarshal(msg.Data, &a, json.RejectUnknownMembers(true)) != nil || a.Type != "auth" || a.Version != 1 || a.Environment != p.service.env || subtle.ConstantTimeCompare([]byte(a.Token), []byte(token)) != 1 {
			return
		}
	}
	token = ""
	transport := p.pc.SCTP().Transport().ICETransport()
	transport.OnSelectedCandidatePairChange(func(pair *webrtc.ICECandidatePair) {
		if !direct(pair) {
			p.cancel()
		}
	})
	pair, err := transport.GetSelectedCandidatePair()
	if err != nil || !direct(pair) || p.service.auth.CheckSession(p.session, readScope) != nil {
		return
	}
	if !p.control(map[string]any{"type": "ready", "version": 1, "environmentId": p.service.env}) {
		return
	}
	defer func() {
		p.cancel()
		p.wg.Wait()
		slog.Info("rtc direct assets", "localType", pair.Local.Typ.String(), "remoteType", pair.Remote.Typ.String(), "sentBytes", p.sent.Load(), "receivedBytes", p.received.Load())
	}()
	p.serveMessages()
}

func (p *peer) serveMessages() {
	tick := time.NewTicker(3 * time.Second)
	defer tick.Stop()
	idle := time.NewTimer(2 * time.Minute)
	defer idle.Stop()
	for {
		select {
		case <-p.ctx.Done():
			return
		case <-idle.C:
			return
		case <-tick.C:
			if p.service.auth.CheckSession(p.session, readScope) != nil {
				return
			}
		case id := <-p.finished:
			delete(p.streams, id)
		case msg := <-p.messages:
			idle.Reset(2 * time.Minute)
			if !p.message(msg) {
				return
			}
		}
	}
}

// Pion queues SCTP writes. Per-stream credit bounds data, and this cap also
// covers control traffic from a peer that stops reading or forges credit.
func (p *peer) send(ctx context.Context, data []byte, text bool) bool {
	if p.writeFrame != nil {
		return p.writeFrame(ctx, data, text)
	}
	dc := p.dc.Load()
	if ctx.Err() != nil || dc == nil {
		return false
	}
	if dc.BufferedAmount() > 2<<20 {
		p.cancel()
		return false
	}
	var err error
	if text {
		err = dc.SendText(string(data))
	} else {
		err = dc.Send(data)
	}
	if err != nil {
		p.cancel()
		return false
	}
	return true
}
func (p *peer) control(frame map[string]any) bool {
	data, err := json.Marshal(frame)
	if err != nil {
		p.cancel()
		return false
	}
	return p.send(p.ctx, data, true)
}
func (p *peer) reject(id uint32, code string) bool {
	return p.control(map[string]any{"type": "error", "id": id, "code": code})
}

type request struct {
	Type    string            `json:"type"`
	ID      uint32            `json:"id"`
	Method  string            `json:"method"`
	Path    string            `json:"path"`
	Headers map[string]string `json:"headers"`
	Size    *int64            `json:"size"`
}

func (p *peer) message(msg assetMessage) bool {
	if !msg.IsString {
		if len(msg.Data) <= 4 || len(msg.Data) > chunk+4 {
			return false
		}
		id := binary.BigEndian.Uint32(msg.Data)
		st := p.streams[id]
		if st == nil {
			return p.seen[id]
		}
		return st.receive(msg.Data[4:])
	}
	var fields map[string]jsontext.Value
	var typ string
	var id uint32
	if len(msg.Data) > chunk || json.Unmarshal(msg.Data, &fields) != nil || json.Unmarshal(fields["type"], &typ) != nil || json.Unmarshal(fields["id"], &id) != nil || id == 0 {
		return false
	}
	if typ == "request" {
		var req request
		if json.Unmarshal(msg.Data, &req, json.RejectUnknownMembers(true)) != nil || req.Size == nil || req.Headers == nil || p.seen[id] || len(p.seen) >= 8192 {
			return false
		}
		p.seen[id] = true
		if len(p.streams) >= maxStreams {
			return p.reject(id, "busy")
		}
		parent := msg.direct
		if parent == nil || parent.Err() != nil {
			return p.reject(id, "not_direct")
		}
		st, ok := p.newStreamContext(parent, req)
		if !ok {
			return p.reject(id, "invalid_request")
		}
		p.streams[id] = st
		p.wg.Go(func() {
			st.serve()
			if parent.Err() != nil && p.ctx.Err() == nil {
				p.reject(id, "not_direct")
			}
			st.cancel()
			p.finished <- id
		})
		return true
	}
	if !p.seen[id] {
		return false
	}
	st := p.streams[id]
	switch typ {
	case "cancel", "error":
		if typ == "error" {
			var code string
			if len(fields) != 3 || json.Unmarshal(fields["code"], &code) != nil || code == "" || len(code) > 64 {
				return false
			}
		} else if len(fields) != 2 {
			return false
		}
		if st != nil {
			st.cancel()
		}
		return true
	case "end":
		return len(fields) == 2 && (st == nil || st.receive(nil))
	case "ack":
		var n int
		if len(fields) != 3 || json.Unmarshal(fields["bytes"], &n) != nil || n < 1 || n > window {
			return false
		}
		return st == nil || st.ack(n)
	}
	return false
}
