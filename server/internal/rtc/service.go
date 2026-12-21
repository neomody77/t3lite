// Package rtc serves the signed asset protocol over a single ordered WebRTC stream.
package rtc

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/logging"
	"github.com/pion/webrtc/v4"
	"t3lite.local/server/internal/assets"
	"t3lite.local/server/internal/auth"
)

const (
	label      = "t3lite-assets-v1"
	readScope  = "orchestration:read"
	writeScope = "orchestration:operate"
	lifetime   = 30 * time.Minute
)

type Service struct {
	ctx       context.Context
	cancel    context.CancelFunc
	auth      *auth.Service
	assets    *assets.Service
	snapshots http.Handler
	env       string
	config    webrtc.Configuration
	mu        sync.Mutex
	wg        sync.WaitGroup
	sessions  map[string]int
	offers    map[[32]byte]time.Time
	active    int
	drain     *sync.RWMutex
}

func New(parent context.Context, a *auth.Service, files *assets.Service, env, stun string, drain *sync.RWMutex) (*Service, error) {
	s := &Service{drain: drain, auth: a, assets: files, env: env, sessions: make(map[string]int), offers: make(map[[32]byte]time.Time)}
	if stun != "" {
		addr := strings.TrimPrefix(stun, "stun:")
		host, port, err := net.SplitHostPort(addr)
		n, parseErr := strconv.ParseUint(port, 10, 16)
		_, hostErr := auth.CanonicalOrigin("http://" + addr)
		if err != nil || hostErr != nil || parseErr != nil || host == "" || n == 0 || strings.ContainsAny(addr, "/@?#%") {
			return nil, errors.New("T3LITE_RTC_STUN requires a STUN host:port")
		}
		s.config.ICEServers = []webrtc.ICEServer{{URLs: []string{"stun:" + addr}}}
	}
	s.ctx, s.cancel = context.WithCancel(parent)
	return s, nil
}
func (s *Service) Close() {
	s.mu.Lock()
	s.cancel()
	s.mu.Unlock()
	s.wg.Wait()
}
func (s *Service) acquire(id string, key [32]byte) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx.Err() != nil {
		return 503
	}
	now := time.Now()
	for k, until := range s.offers {
		if now.After(until) {
			delete(s.offers, k)
		}
	}
	if _, ok := s.offers[key]; ok {
		return 409
	}
	if s.active >= 16 || s.sessions[id] >= 3 || len(s.offers) >= 4096 {
		return 429
	}
	s.offers[key] = now.Add(lifetime)
	s.sessions[id]++
	s.active++
	s.wg.Add(1)
	return 0
}
func (s *Service) release(id string) {
	s.mu.Lock()
	s.sessions[id]--
	if s.sessions[id] == 0 {
		delete(s.sessions, id)
	}
	s.active--
	s.mu.Unlock()
	s.wg.Done()
}

// Key replay protection on the ICE credentials, independent of candidate order.
func offerKey(offer *webrtc.SessionDescription) ([32]byte, bool) {
	var zero [32]byte
	desc, err := offer.Unmarshal()
	if err != nil || len(desc.MediaDescriptions) != 1 {
		return zero, false
	}
	m := desc.MediaDescriptions[0]
	if m.MediaName.Media != "application" || strings.Join(m.MediaName.Protos, "/") != "UDP/DTLS/SCTP" || strings.Join(m.MediaName.Formats, " ") != "webrtc-datachannel" {
		return zero, false
	}
	var user, pwd string
	count := 0
	for _, a := range append(desc.Attributes, m.Attributes...) {
		switch a.Key {
		case "ice-ufrag":
			if user != "" && user != a.Value {
				return zero, false
			}
			user = a.Value
		case "ice-pwd":
			if pwd != "" && pwd != a.Value {
				return zero, false
			}
			pwd = a.Value
		case "candidate":
			count++
			candidate, err := ice.UnmarshalCandidate(a.Value)
			if count > 64 || err != nil || (candidate.Type() != ice.CandidateTypeHost && candidate.Type() != ice.CandidateTypeServerReflexive && candidate.Type() != ice.CandidateTypePeerReflexive) {
				return zero, false
			}
		}
	}
	return sha256.Sum256([]byte(user + "\x00" + pwd)), user != "" && pwd != "" && count > 0
}

type offerRequest struct {
	Version     int    `json:"version"`
	Environment string `json:"environmentId"`
	SDP         string `json:"sdp"`
}

func (s *Service) signal(w http.ResponseWriter, r *http.Request, path string, in any) *auth.Session {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != "POST" || r.URL.RequestURI() != path || !s.auth.SameOrigin(r) {
		w.WriteHeader(403)
		return nil
	}
	session, err := s.auth.Authenticate(r)
	if err == nil {
		err = s.auth.CheckSession(session, readScope)
	}
	if err != nil {
		auth.WriteError(w, err)
		return nil
	}
	typ, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || len(r.Header.Values("Content-Type")) != 1 || typ != "application/json" || (len(params) > 0 && (len(params) != 1 || !strings.EqualFold(params["charset"], "utf-8"))) || len(r.Header.Values("Content-Encoding")) != 0 {
		w.WriteHeader(415)
		return nil
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		return nil
	}
	if err != nil || json.Unmarshal(body, in, json.RejectUnknownMembers(true)) != nil {
		w.WriteHeader(400)
		return nil
	}
	return session
}

func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var in offerRequest
	session := s.signal(w, r, "/api/rtc/offer", &in)
	if session == nil {
		return
	}
	if in.Version != 1 || in.Environment != s.env {
		w.WriteHeader(400)
		return
	}
	offer := webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: in.SDP}
	key, ok := offerKey(&offer)
	if !ok {
		w.WriteHeader(400)
		return
	}
	if status := s.acquire(session.SessionID, key); status != 0 {
		w.WriteHeader(status)
		return
	}
	settings := webrtc.SettingEngine{LoggerFactory: &logging.DefaultLoggerFactory{Writer: io.Discard}}
	settings.SetSCTPMaxMessageSize(32 << 10)
	settings.SetSCTPMaxReceiveBufferSize(2 << 20)
	settings.SetSTUNGatherTimeout(3 * time.Second)
	settings.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4, webrtc.NetworkTypeUDP6})
	pc, err := webrtc.NewAPI(webrtc.WithSettingEngine(settings)).NewPeerConnection(s.config)
	if err != nil {
		s.release(session.SessionID)
		w.WriteHeader(503)
		return
	}
	deadline := time.Now().Add(lifetime)
	if session.ExpiresAt.Before(deadline) {
		deadline = session.ExpiresAt
	}
	ctx, cancel := context.WithDeadline(s.ctx, deadline)
	unregister := s.auth.TrackConnection(session.SessionID, cancel)
	cleanup := func() { cancel(); _ = pc.Close(); unregister(); s.release(session.SessionID) }
	handedOff := false
	defer func() {
		if !handedOff {
			cleanup()
		}
	}()
	p := newPeer(ctx, cancel, s, session, pc)
	if pc.SetRemoteDescription(offer) != nil {
		w.WriteHeader(400)
		return
	}
	answer, err := pc.CreateAnswer(nil)
	gathered := webrtc.GatheringCompletePromise(pc)
	if err != nil || pc.SetLocalDescription(answer) != nil {
		w.WriteHeader(400)
		return
	}
	select {
	case <-gathered:
	case <-r.Context().Done():
		return
	case <-ctx.Done():
		w.WriteHeader(403)
		return
	case <-time.After(6 * time.Second):
		w.WriteHeader(504)
		return
	}
	if s.auth.CheckSession(session, readScope) != nil || ctx.Err() != nil {
		w.WriteHeader(403)
		return
	}
	local := pc.LocalDescription()
	if local == nil || !strings.Contains(local.SDP, "a=candidate:") {
		w.WriteHeader(503)
		return
	}
	token := rand.Text()
	payload, err := json.Marshal(map[string]any{"version": 1, "environmentId": s.env, "sdp": local.SDP, "token": token})
	if err != nil {
		w.WriteHeader(500)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	handedOff = true
	go func() { defer cleanup(); p.run(token) }()
	if _, err = w.Write(payload); err != nil {
		cancel()
	}
}
