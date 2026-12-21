package host

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	tc "github.com/t3tools/t3-tailcat/host"
)

func TestTransportDebugPrivateEvents(t *testing.T) {
	for _, v := range []string{"", "0", "true"} {
		t.Setenv("T3LITE_TRANSPORT_DEBUG", v)
		if startTransportDebug(webSocketRoute(t.Context())) != nil {
			t.Fatal("unexpected diagnostics")
		}
	}
	var out bytes.Buffer
	d := newTransportDebug(webSocketRoute(t.Context()), &out)
	stream := &testRPCStream{out: make(chan []byte, 1)}
	c := socket{ctx: t.Context(), conn: stream, debug: d}
	if err := c.write(Object{"threadId": "secret.thread", "runId": "secret.run", "text": "secret.body", "error": "secret.error", "url": "https://secret.address/?ticket=secret.ticket"}); err != nil {
		t.Fatal(err)
	}
	n := len(<-stream.out)
	d.read.Add(100)
	d.dispatch()
	d.receipt()
	d.emit("disconnect")
	if strings.Contains(out.String(), "secret") {
		t.Fatal("RPC data in diagnostics")
	}
	decoder := json.NewDecoder(&out)
	decoder.DisallowUnknownFields()
	for _, name := range []string{"connect", "message.dispatch", "message.receipt", "disconnect"} {
		var event transportEvent
		if err := decoder.Decode(&event); err != nil {
			t.Fatal(err)
		}
		if event.Event != name || event.Transport != "ws" || event.Path != nil || event.Time.IsZero() || len(event.Connection) != 16 || event.Connection != d.last.Connection {
			t.Fatalf("bad %s metadata", name)
		}
		if (name == "message.receipt" || name == "disconnect") != (event.Receipts == 1) {
			t.Fatal("receipt confused with arrival")
		}
		if name != "connect" && (event.Written != int64(n) || event.Read != 100 || event.Dispatches != 1) {
			t.Fatal("bad counters")
		}
	}
	if decoder.Decode(new(transportEvent)) != io.EOF {
		t.Fatal("unexpected event")
	}
}

func TestTransportDebugPathEvidence(t *testing.T) {
	p := tc.PeerSample{RelayAvailable: true, Tx: 100, Rx: 50}
	valid := true
	d := newTransportDebug(rpcRoute{transport: "tailcat_ws", probe: func() (tc.PeerSample, bool) { return p, valid }}, io.Discard)
	check := func(path string, rx, tx int64) {
		t.Helper()
		e := d.last.Path
		if e.Selected != path || e.Rx != rx || e.Tx != tx {
			t.Fatalf("want %s %d/%d, got %+v", path, rx, tx, e)
		}
	}
	check("unknown", 0, 0)
	p.Tx += 10
	d.emit("activity")
	check("unknown", 0, 10)
	d.written.Add(8)
	p.Tx += 12
	p.Rx += 7
	d.emit("activity")
	check("derp_inferred", 7, 12)
	p.Direct = true
	d.emit("activity")
	check("direct", 0, 0)
	p.Direct = false
	p.Tx += 11
	d.written.Add(2)
	d.emit("activity")
	check("unknown", 0, 11)
	p.PeerRelay = true
	d.emit("activity")
	check("peer_relay", 0, 0)
	valid = false
	d.emit("activity")
	check("unknown", 0, 0)
	valid = true
	p.PeerRelay = false
	p.Tx += 500
	d.written.Add(20)
	d.emit("activity")
	check("unknown", 0, 0)
	p.Tx = 1
	d.written.Add(10)
	d.emit("activity")
	check("unknown", 0, 0)
}

func TestTransportDebugConcurrentDispatch(t *testing.T) {
	d := newTransportDebug(rpcRoute{transport: "rtc_rpc_8890"}, io.Discard)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); d.run(ctx) }()
	for range 500 {
		d.read.Add(10)
		d.dispatch()
		d.written.Add(12)
	}
	cancel()
	<-done
	d.emit("disconnect")
	if d.last.Dispatches != 500 || d.last.Read != 5000 || d.last.Written != 6000 || d.last.Path != nil {
		t.Fatal("bad totals")
	}
}

func TestTransportDebugWorkerFallback(t *testing.T) {
	req := httptest.NewRequest("GET", "http://localhost/?transport=tailcat_ws", nil)
	req.Header.Set("X-Forwarded-For", "127.0.0.1")
	req.Header.Set("X-Master-Accept-Path", "direct")
	if webSocketRoute(req.Context()).transport != "ws" {
		t.Fatal("untrusted listener attribution")
	}
	nativeDebugHandler(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		d := newTransportDebug(webSocketRoute(r.Context()), io.Discard)
		if d.last.Transport != "tailcat_ws" || d.last.Path.Selected != "unknown" || d.last.Path.MasterAcceptPath != "" {
			t.Fatal("expected native listener with unknown path")
		}
	})).ServeHTTP(httptest.NewRecorder(), req)
}

func TestTransportDebugMasterAcceptPath(t *testing.T) {
	for path, want := range map[string]string{"direct": "direct", "peer_relay": "peer_relay", "unknown": "unknown", "untrusted": "unknown"} {
		req := httptest.NewRequest("GET", "http://localhost/", nil)
		req.Header.Set("X-Master-Accept-Path", "direct")
		req = req.WithContext(WithMasterAcceptPath(req.Context(), path))
		nativeDebugHandler(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			d := newTransportDebug(webSocketRoute(r.Context()), io.Discard)
			if d.last.Path.MasterAcceptPath != want || d.last.Path.Selected != "unknown" {
				t.Fatalf("connect: %+v", d.last.Path)
			}
			d.written.Add(12)
			d.emit("activity")
			if d.last.Path.MasterAcceptPath != "" || d.last.Path.Selected != "unknown" {
				t.Fatalf("activity: %+v", d.last.Path)
			}
		})).ServeHTTP(httptest.NewRecorder(), req)
	}
}

func TestLivePathSampler(t *testing.T) {
	t.Setenv("T3LITE_TRANSPORT_DEBUG", "")
	var calls int
	var sample tc.PeerSample
	valid := true
	route := rpcRoute{transport: "tailcat_ws", probe: func() (tc.PeerSample, bool) { calls++; return sample, valid }}
	path := route.pathSampler(nil)
	if calls != 0 {
		t.Fatal("eager sampling")
	}
	for _, tt := range []struct {
		peer tc.PeerSample
		want string
	}{
		{tc.PeerSample{Direct: true, RelayAvailable: true}, "direct"},
		{tc.PeerSample{PeerRelay: true}, "peer_relay"},
		{tc.PeerSample{RelayAvailable: true}, "unknown"},
		{tc.PeerSample{Direct: true, PeerRelay: true}, "unknown"},
	} {
		sample = tt.peer
		if got := path(); got != tt.want {
			t.Fatal(got, tt.want)
		}
	}
	sample, valid = tc.PeerSample{Direct: true}, false
	if path() != "unknown" {
		t.Fatal("invalid sample")
	}
	for _, r := range []rpcRoute{{transport: "tailcat_ws", masterAcceptPath: "direct"}, {transport: "ws"}, {transport: "rtc_rpc_8890"}} {
		if r.pathSampler(nil) != nil {
			t.Fatal("no live evidence", r.transport)
		}
	}
}
