// Package connview keeps anonymous, process-local records of live connections.
package connview

import (
	"crypto/rand"
	"encoding/hex"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

var live = struct {
	sync.Mutex
	entries map[*Entry]struct{}
}{entries: make(map[*Entry]struct{})}

type Entry struct {
	id, transport string
	started       time.Time
	sample        func() string
	path          atomic.Value
	read, written atomic.Uint64
}

// Track registers a connection until Close. sample, if provided, runs only on
// query and must be safe to call concurrently with connection shutdown.
func Track(transport string, sample func() string) *Entry {
	switch transport {
	case "ws", "tailcat_ws", "tailcat_bridge", "rtc_rpc_8890", "rtc_assets_8888":
	default:
		transport = "unknown"
	}
	var id [6]byte
	rand.Read(id[:])
	e := &Entry{id: hex.EncodeToString(id[:]), transport: transport, started: time.Now().UTC(), sample: sample}
	e.SetPath("unknown")
	live.Lock()
	live.entries[e] = struct{}{}
	live.Unlock()
	return e
}

func (e *Entry) Close() {
	live.Lock()
	delete(live.entries, e)
	live.Unlock()
}
func (e *Entry) AddRead(n int) {
	if n > 0 {
		e.read.Add(uint64(n))
	}
}
func (e *Entry) AddWritten(n int) {
	if n > 0 {
		e.written.Add(uint64(n))
	}
}
func (e *Entry) SetPath(path string) { e.path.Store(cleanPath(path)) }
func cleanPath(path string) string {
	switch path {
	case "unknown", "direct", "peer_relay", "paused", "negotiating", "disconnected":
		return path
	default:
		return "unknown"
	}
}

type Connection struct {
	ID           string    `json:"id"`
	Transport    string    `json:"transport"`
	Path         string    `json:"path"`
	ReadBytes    uint64    `json:"readBytes"`
	WrittenBytes uint64    `json:"writtenBytes"`
	StartedAt    time.Time `json:"startedAt"`
}

func snapshot() []Connection {
	live.Lock()
	entries := make([]*Entry, 0, len(live.entries))
	for e := range live.entries {
		entries = append(entries, e)
	}
	live.Unlock()
	rows := make([]Connection, 0, len(entries))
	for _, e := range entries {
		path := e.path.Load().(string)
		if e.sample != nil {
			path = cleanPath(e.sample())
		}
		rows = append(rows, Connection{e.id, e.transport, path, e.read.Load(), e.written.Load(), e.started})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].StartedAt.Before(rows[j].StartedAt) })
	return rows
}
