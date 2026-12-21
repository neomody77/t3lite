// Package clientlogs holds opt-in diagnostic samples for one running host.
package clientlogs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"sync"
	"time"
)

const Method = "server.clientDiagnostics"
const lifetime = 15 * time.Minute
const responseWindow = 30 * time.Second
const maxClients = 64

type Event struct {
	AtMS  int    `json:"atMs"`
	Event string `json:"event"`
	Route string `json:"route"`
}

type Result struct {
	Status string `json:"status"`
	Code   string `json:"code,omitempty"`
}

// Only these typed fields may cross the boundary into the retained report.
func parse(p map[string]any) (string, []Event) {
	action, _ := p["action"].(string)
	if action == "wait" && len(p) == 1 {
		return action, nil
	}
	raw, ok := p["events"].([]any)
	if (action != "upload" && action != "respond") || len(p) != 2 || !ok || len(raw) > 100 {
		return "", nil
	}
	events := make([]Event, len(raw))
	for i, item := range raw {
		m, _ := item.(map[string]any)
		at, ok := m["atMs"].(float64)
		if len(m) != 3 || !ok || at < 0 || at > 900000 || float64(int(at)) != at {
			return "", nil
		}
		event, _ := m["event"].(string)
		switch event {
		case "connected", "message", "steer", "promote", "stop", "sync", "error", "disconnected":
		default:
			return "", nil
		}
		route, _ := m["route"].(string)
		switch route {
		case "ws", "wss", "tailcat", "rtc", "unknown":
		default:
			return "", nil
		}
		events[i] = Event{int(at), event, route}
	}
	return action, events
}

func code() string {
	var b [10]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

type Hub struct {
	mu      sync.Mutex
	clients map[*Client]*grant
	reports map[string]report
	now     func() time.Time
	reset   time.Time
	count   int
	done    chan struct{}
	stop    func()
}

type Client struct {
	ctx        context.Context
	valid      func() bool
	nextUpload time.Time
	window     time.Time
	requests   int
}

func Bind(ctx context.Context, valid func() bool) *Client { return &Client{ctx: ctx, valid: valid} }

type grant struct {
	wait      context.Context
	code      string
	requested chan struct{}
	expires   time.Time
	pending   string
}

type report struct {
	owner   *Client
	expires time.Time
	events  []Event
	timer   *time.Timer
}

func newHub() *Hub {
	return &Hub{clients: make(map[*Client]*grant), reports: make(map[string]report), now: time.Now, done: make(chan struct{})}
}

func (h *Hub) Drop(c *Client) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.clients, c)
	for id, r := range h.reports {
		if r.owner == c {
			r.timer.Stop()
			delete(h.reports, id)
		}
	}
}

func (h *Hub) prune(now time.Time) {
	for c, g := range h.clients {
		if c.ctx.Err() != nil || !now.Before(g.expires) || (g.wait != nil && g.wait.Err() != nil) {
			delete(h.clients, c)
		}
	}
	for id, r := range h.reports {
		if r.owner.ctx.Err() != nil || !now.Before(r.expires) {
			r.timer.Stop()
			delete(h.reports, id)
		}
	}
}

func (h *Hub) Handle(ctx context.Context, c *Client, p map[string]any) Result {
	denied := Result{Status: "denied"}
	if h == nil || c == nil {
		return denied
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.now()
	if !now.Before(h.reset) {
		h.reset = now.Add(time.Minute)
		h.count = 0
	}
	if !now.Before(c.window) {
		c.window = now.Add(time.Minute)
		c.requests = 0
	}
	if h.clients == nil || h.count >= 240 || c.requests >= 24 || ctx.Err() != nil || c.ctx.Err() != nil {
		return denied
	}
	h.count++
	c.requests++
	action, events := parse(p)
	h.prune(now)
	g := h.clients[c]
	switch action {
	case "wait":
		// A new poll supersedes an unanswered pull from an earlier consent cycle.
		if g != nil && g.wait == nil {
			delete(h.clients, c)
			g = nil
		}
		if g != nil || len(h.clients) >= maxClients {
			return denied
		}

		g = &grant{wait: ctx, code: code(), requested: make(chan struct{}), expires: now.Add(lifetime)}
		h.clients[c] = g
		h.mu.Unlock()
		timer := time.NewTimer(lifetime)
		select {
		case <-h.done:
		case <-ctx.Done():
		case <-c.ctx.Done():
		case <-timer.C:
		case <-g.requested:
		}
		timer.Stop()
		h.mu.Lock()
		if h.clients[c] == g {
			if ctx.Err() == nil && c.ctx.Err() == nil && g.pending != "" && h.now().Before(g.expires) && c.valid() {
				// The unary context ends when this result is sent. The response remains
				// bound to the socket context until consumed or expired.
				g.wait = nil
				return Result{Status: "requested"}
			}
			delete(h.clients, c)
		}
		return Result{Status: "expired"}
	case "upload", "respond":
		var id string
		if action == "respond" {
			if g == nil || g.pending == "" || g.wait != nil {
				return denied
			}
			id = g.pending
			delete(h.clients, c)
		} else {
			if now.Before(c.nextUpload) {
				return denied
			}
			c.nextUpload = now.Add(5 * time.Second)
			id = code()
		}
		if len(h.reports) >= 128 || !c.valid() || ctx.Err() != nil || c.ctx.Err() != nil {
			return denied
		}
		expiry := now.Add(lifetime)
		timer := time.AfterFunc(lifetime, func() {
			h.mu.Lock()
			defer h.mu.Unlock()
			if r, ok := h.reports[id]; ok && r.expires == expiry {
				delete(h.reports, id)
			}
		})
		h.reports[id] = report{c, expiry, events, timer}
		return Result{Status: "stored", Code: id}
	}
	return denied
}
