//go:build tailcatrtc

package rtc

import (
	"context"
	"crypto/rand"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"
	"t3lite.local/server/internal/assets"
	"t3lite.local/server/internal/auth"
	"t3lite.local/server/internal/rtcpath"
	"tailscale.com/tailcfg"
)

const webRoute = "/api/rtc/tailcat"
const maxServers = 4

type webConfig struct {
	Enabled           *bool                `json:"enabled"`
	Host              string               `json:"derpHost"`
	Port              int                  `json:"derpPort"`
	RegionID          tailcfg.DERPRegionID `json:"regionId"`
	Stun              *string              `json:"stun"`
	SharedBytesPerSec int                  `json:"sharedBytesPerSec"`
}

func validHost(host string) bool {
	if strings.ContainsAny(host, ":/[]") || strings.HasSuffix(host, ".") {
		return false
	}
	_, err := auth.CanonicalOrigin("https://" + host)
	return err == nil
}

func (c webConfig) region() (*tailcfg.DERPRegion, error) {
	invalid := errors.New("invalid rtc-web.json: expected explicit DERP, STUN or empty string, and shared budget")
	if !validHost(c.Host) || c.Port < 1 || c.Port > 65535 || !c.RegionID.IsValid() || c.Stun == nil ||
		c.SharedBytesPerSec < maxServers*8192 || c.SharedBytesPerSec > 1<<30 {
		return nil, invalid
	}
	if !rtcpath.ValidSTUN(*c.Stun) {
		return nil, invalid
	}
	node := &tailcfg.DERPNode{Name: "rtc1", RegionID: c.RegionID, HostName: c.Host, DERPPort: c.Port, STUNPort: -1}
	if fixtureNode(node) {
		if *c.Stun != "" && !strings.HasPrefix(*c.Stun, "stun:127.0.0.1:") {
			return nil, invalid
		}
	} else if c.Port != 443 {
		return nil, invalid
	}
	return &tailcfg.DERPRegion{RegionID: c.RegionID, RegionCode: "rtc", RegionName: "RTC", Nodes: []*tailcfg.DERPNode{node}}, nil
}

// RegisterWeb never consults the app's Tailcat identity or the legacy Pion switch.
func RegisterWeb(parent context.Context, mux *http.ServeMux, base string, a *auth.Service, files *assets.Service, env string, drain *sync.RWMutex, rpc RPCHandler) (*Service, error) {
	f, err := os.Open(filepath.Join(base, "rtc-web.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 8193))
	var cfg webConfig
	if err != nil || len(data) > 8192 || json.Unmarshal(data, &cfg, json.RejectUnknownMembers(true)) != nil || cfg.Enabled == nil {
		return nil, errors.New("invalid rtc-web.json")
	}
	if !*cfg.Enabled {
		return nil, nil
	}
	region, err := cfg.region()
	if err != nil {
		return nil, err
	}
	s, err := New(parent, a, files, env, "", drain)
	if err != nil {
		return nil, err
	}
	files.EnableBrowserRelayBudget(cfg.SharedBytesPerSec)
	web := &webHandler{Service: s, rpc: rpc, region: region, stun: *cfg.Stun, perServer: cfg.SharedBytesPerSec / maxServers, leases: make(map[string]*lease), starts: rate.NewLimiter(rate.Every(time.Second), maxServers)}
	mux.Handle("POST "+webRoute, web)
	return s, nil
}

type webHandler struct {
	*Service
	rpc       RPCHandler
	region    *tailcfg.DERPRegion
	stun      string
	perServer int
	leases    map[string]*lease // protected by Service.mu, including shutdown admission
	starts    *rate.Limiter
}

type lease struct {
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
}

// A reload supersedes the old page, but never runs two identities for one cookie.
func (h *webHandler) reserve(req context.Context, session *auth.Session) (*lease, int) {
	id := session.SessionID
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ctx.Err() != nil {
		return nil, 503
	}
	old := h.leases[id]
	if (old == nil && len(h.leases) >= maxServers) || !h.starts.Allow() {
		return nil, 429
	}
	if old != nil {
		old.cancel()
		h.mu.Unlock()
		select {
		case <-old.done:
		case <-req.Done():
		case <-time.After(3 * time.Second):
		}
		h.mu.Lock()
		if h.ctx.Err() != nil {
			return nil, 503
		}
		if req.Err() != nil || h.leases[id] != nil || len(h.leases) >= maxServers {
			return nil, 429
		}
	}
	deadline := time.Now().Add(lifetime)
	if session.ExpiresAt.Before(deadline) {
		deadline = session.ExpiresAt
	}
	ctx, cancel := context.WithDeadline(h.ctx, deadline)
	l := &lease{ctx: ctx, cancel: cancel, done: make(chan struct{})}
	h.leases[id] = l
	h.wg.Add(1)
	return l, 0
}
func (h *webHandler) release(id string, l *lease) {
	l.cancel()
	h.mu.Lock()
	delete(h.leases, id)
	close(l.done)
	h.mu.Unlock()
	h.wg.Done()
}

// Match PrimaryAssetSession; read-only and delegated browser sessions cannot mint a tunnel.
func (h *webHandler) owner(session *auth.Session) bool {
	return WebOwner(h.auth, session)
}

func (h *webHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if len(r.Header.Values("Authorization")) != 0 || len(r.Header.Values("DPoP")) != 0 {
		w.WriteHeader(403)
		return
	}
	var in struct {
		Version     int    `json:"version"`
		Environment string `json:"environmentId"`
	}
	session := h.signal(w, r, webRoute, &in)
	if session == nil {
		return
	}
	if !h.owner(session) {
		w.WriteHeader(403)
		return
	}
	if in.Version != 1 || in.Environment != h.env {
		w.WriteHeader(400)
		return
	}
	l, status := h.reserve(r.Context(), session)
	if status != 0 {
		if status == 429 {
			w.Header().Set("Retry-After", "2")
		}
		w.WriteHeader(status)
		return
	}
	handedOff := false
	defer func() {
		if !handedOff {
			h.release(session.SessionID, l)
		}
	}()
	stop := context.AfterFunc(r.Context(), l.cancel)
	defer stop()
	start, cancel := context.WithTimeout(l.ctx, 15*time.Second)
	defer cancel()
	srv, err := h.start(start)
	if err != nil {
		w.WriteHeader(503)
		return
	}
	defer func() {
		if !handedOff {
			srv.Close()
		}
	}()
	if !stop() || l.ctx.Err() != nil || !h.owner(session) {
		w.WriteHeader(403)
		return
	}
	token := rand.Text()
	reply := map[string]any{"version": 1, "environmentId": h.env, "addr": string(srv.TailcatAddr()), "token": token, "stun": h.stun}
	reply["bulkProbeVersion"] = 1
	if h.snapshots != nil {
		reply["snapshotVersion"] = 1
		reply["snapshotCompression"] = []string{"gzip"}
	}
	if srv.rpc != nil {
		reply["rpcVersion"] = 1
		reply["rpcCompression"] = []string{"gzip"}
	}
	body, err := json.Marshal(reply)
	if err != nil {
		w.WriteHeader(500)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if _, err = w.Write(body); err != nil {
		return
	}
	// Legacy browsers only accept zero retransmits; keep their wire format unchanged.
	limitedRetries := r.Header.Get("X-T3lite-RTC-Max-Retransmits") == "2"
	handedOff = true
	go func() {
		defer h.release(session.SessionID, l)
		defer srv.Close()
		h.serve(l, session, srv, token, limitedRetries)
	}()
}
