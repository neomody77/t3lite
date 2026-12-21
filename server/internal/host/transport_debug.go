package host

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"sync/atomic"
	"time"

	"t3lite.local/server/internal/rtc"
	"t3lite.local/server/internal/tailcat"
)

// No request, session, error, or raw transport data crosses this boundary.
type transportEvent struct {
	Time       time.Time     `json:"time"`
	Connection string        `json:"connection"`
	Transport  string        `json:"transport"`
	Event      string        `json:"event"`
	Read       int64         `json:"rpc_read_bytes"`
	Written    int64         `json:"rpc_written_bytes"`
	Dispatches int64         `json:"message_dispatches"`
	Receipts   int64         `json:"message_receipts"`
	Path       *pathEvidence `json:"tailcat,omitempty"`
}

type pathEvidence struct {
	MasterAcceptPath string `json:"master_accept_path,omitempty"`
	Selected         string `json:"selected_path"`
	RelayAvailable   bool   `json:"relay_available,omitempty"`
	Rx               int64  `json:"peer_rx_delta"`
	Tx               int64  `json:"peer_tx_delta"`
}

type transportDebug struct {
	read, written, dispatches, receipts atomic.Int64
	notify                              chan struct{}
	output                              io.Writer
	route                               rpcRoute
	// Owned by run between connect and disconnect.
	last      transportEvent
	baseline  bool
	relayOnly bool
	rx, tx    int64
}

type rpcRoute struct {
	transport        string
	probe            tailcat.PeerProbe
	masterAcceptPath string
}

type masterAcceptKey struct{}

// WithMasterAcceptPath records only the private descriptor handoff snapshot.
func WithMasterAcceptPath(ctx context.Context, path string) context.Context {
	if path != "direct" && path != "peer_relay" {
		path = "unknown"
	}
	return context.WithValue(ctx, masterAcceptKey{}, path)
}

// A supervisor worker receives a Unix socket without the original peer.
// Keep listener attribution even when there is no probe. No header or URL
// from an ordinary WS request can set this marker.
type nativeListenerKey struct{}

func nativeDebugHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), nativeListenerKey{}, true)))
	})
}

func webSocketRoute(ctx context.Context) rpcRoute {
	if probe, native := tailcat.Probe(ctx); native {
		return rpcRoute{transport: "tailcat_ws", probe: probe}
	}
	if ctx.Value(nativeListenerKey{}) == true {
		path, _ := ctx.Value(masterAcceptKey{}).(string)
		return rpcRoute{transport: "tailcat_ws", masterAcceptPath: path}
	}
	return rpcRoute{transport: "ws"}
}

// Only live server-side evidence qualifies. The worker's handoff marker
// describes acceptance, not the current path of the master's bridge.
func (r rpcRoute) pathSampler(conn rtc.RPCStream) func() string {
	switch r.transport {
	case "rtc_rpc_8890":
		if source, ok := conn.(interface{ ConnectionPath() string }); ok {
			return source.ConnectionPath
		}
	case "tailcat_ws":
		if r.probe != nil {
			return func() string {
				p, ok := r.probe()
				if !ok || p.Direct == p.PeerRelay {
					return "unknown"
				}
				if p.Direct {
					return "direct"
				}
				return "peer_relay"
			}
		}
	}
	return nil
}

func startTransportDebug(route rpcRoute) *transportDebug {
	if os.Getenv("T3LITE_TRANSPORT_DEBUG") != "1" {
		return nil
	}
	return newTransportDebug(route, os.Stderr)
}

func newTransportDebug(route rpcRoute, output io.Writer) *transportDebug {
	var id [8]byte
	rand.Read(id[:])
	d := &transportDebug{notify: make(chan struct{}, 1), output: output}
	d.last.Connection = hex.EncodeToString(id[:])
	d.last.Transport, d.route = route.transport, route
	d.emit("connect")
	return d
}

func (d *transportDebug) sample(wrote bool) *pathEvidence {
	e := &pathEvidence{Selected: "unknown"}
	if d.route.probe == nil {
		return e
	}
	p, ok := d.route.probe()
	if !ok {
		d.baseline = false
		return e
	}
	e.RelayAvailable = p.RelayAvailable
	if d.baseline && p.Rx >= d.rx && p.Tx >= d.tx {
		e.Rx, e.Tx = p.Rx-d.rx, p.Tx-d.tx
	}
	d.rx, d.tx, d.baseline = p.Rx, p.Tx, true
	// Magicsock reports CurAddr or PeerRelay only for an exclusive
	// selected endpoint. Relay is also present during direct traffic.
	relayOnly := !p.Direct && !p.PeerRelay && p.RelayAvailable
	switch {
	case p.Direct && !p.PeerRelay:
		e.Selected = "direct"
	case p.PeerRelay && !p.Direct:
		e.Selected = "peer_relay"
	case relayOnly && d.relayOnly && wrote && e.Tx > 0:
		e.Selected = "derp_inferred"
	}
	d.relayOnly = relayOnly
	return e
}

func (d *transportDebug) emit(event string) {
	if event == "disconnect" && d.dispatches.Load() != d.last.Dispatches {
		d.emit("message.dispatch")
	}
	if event == "disconnect" && d.receipts.Load() != d.last.Receipts {
		d.emit("message.receipt")
	}
	next := d.last
	next.Time, next.Event = time.Now().UTC(), event
	next.Read, next.Written, next.Dispatches = d.read.Load(), d.written.Load(), d.dispatches.Load()
	if event == "activity" && next.Dispatches != d.last.Dispatches {
		next.Event = "message.dispatch"
	}
	if event == "message.receipt" {
		next.Receipts = d.receipts.Load()
	}
	if next.Transport == "tailcat_ws" {
		next.Path = d.sample(next.Written > d.last.Written)
		if event == "connect" {
			next.Path.MasterAcceptPath = d.route.masterAcceptPath
		}
	}
	_ = json.NewEncoder(d.output).Encode(next)
	d.last = next
}

func (d *transportDebug) dispatch() {
	d.dispatches.Add(1)
	d.wake()
}
func (d *transportDebug) receipt() {
	d.receipts.Add(1)
	d.wake()
}
func (d *transportDebug) wake() {
	select {
	case d.notify <- struct{}{}:
	default:
	}
}

func (d *transportDebug) run(ctx context.Context) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-d.notify:
			if d.dispatches.Load() != d.last.Dispatches {
				d.emit("message.dispatch")
			}
			if d.receipts.Load() != d.last.Receipts {
				d.emit("message.receipt")
			}
		case <-ticker.C:
			if d.read.Load() != d.last.Read || d.written.Load() != d.last.Written {
				d.emit("activity")
			}
		}
	}
}
