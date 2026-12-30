//go:build tailcatrtc

package rtc

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"t3lite.local/server/internal/auth"
)

func TestWebRPCGeneration(t *testing.T) {
	f := setup(t)
	_, session := browser(t, f)
	lease, cancel := context.WithCancel(t.Context())
	defer cancel()
	gate := &directGate{parent: lease, pacer: newBulkPacer()}
	gate.change(true)
	h := &webHandler{Service: f.s, rpc: func(ctx context.Context, got *auth.Session, c RPCStream) {
		if got != session {
			t.Error("session changed")
			return
		}
		if err := c.Ready(); err != nil {
			return
		}
		for {
			data, err := c.ReadMessage(ctx)
			if err != nil {
				return
			}
			if c.WriteMessage(ctx, data) != nil {
				return
			}
		}
	}}
	const hello = `{"type":"auth","version":1,"environmentId":"test","role":"rpc","token":"secret","orchestrationProtocol":2}`
	dial := func(body string) net.Conn {
		t.Helper()
		a, b := net.Pipe()
		t.Cleanup(func() { b.Close() })
		must(t, b.SetDeadline(time.Now().Add(3*time.Second)))
		go h.runRPC(gate.snapshot(), session, a, "secret", gate)
		must(t, writeFrame(b, []byte(body), true))
		return b
	}
	closed := func(c net.Conn) {
		t.Helper()
		if _, err := c.Read(make([]byte, 1)); err != io.EOF {
			t.Fatalf("expected EOF, got %v", err)
		}
	}
	for _, bad := range []string{
		strings.Replace(hello, "secret", "bad", 1),
		strings.Replace(hello, "test", "wrong", 1),
		strings.Replace(hello, "rpc", "business", 1),
		strings.Replace(hello, ":2", ":1", 1),
		strings.Replace(hello, `,"orchestrationProtocol":2`, "", 1),
		strings.Replace(hello, "{", `{"wsTicket":"x",`, 1),
		strings.Replace(hello, "{", `{"sessionId":"x",`, 1),
		strings.Replace(hello, "{", `{"dpop":"x",`, 1),
		strings.Replace(hello, "{", `{"role":"rpc",`, 1),
	} {
		closed(dial(bad))
	}
	open := func() net.Conn {
		t.Helper()
		c := dial(hello)
		if ready := recvJSON(t, c, "ready"); ready["environmentId"] != "test" || ready["version"] != float64(1) {
			t.Fatal("wrong ready")
		}
		return c
	}
	c := open()
	data := []byte(`{"_tag":"Ping","padding":"` + strings.Repeat("a", maxFrame) + `"}`)
	must(t, writeLimitedFrame(c, data, true, MaxRPCMessage+1))
	m, err := readFrame(c, MaxRPCMessage+1)
	must(t, err)
	if !m.IsString || !bytes.Equal(m.Data, data) {
		t.Fatal("large frame changed")
	}
	gate.change(false)
	gate.change(true)
	closed(c)
	c = open()
	must(t, writeFrame(c, []byte("{}"), false))
	closed(c)
	c = open()
	var header [4]byte
	binary.BigEndian.PutUint32(header[:], MaxRPCMessage+2)
	_, err = c.Write(header[:])
	must(t, err)
	closed(c)
	c = open()
	cancel()
	closed(c)
	_, err = f.s.auth.Revoke(session.SessionID)
	must(t, err)
	gate = &directGate{parent: t.Context()}
	gate.change(true)
	closed(dial(hello))
}

func TestConnectionPathFollowsOnlyItsOwnGeneration(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	gate := &directGate{parent: ctx, pacer: newBulkPacer()}
	if gate.path(nil) != "negotiating" {
		t.Fatal("reported direct before promotion")
	}
	gate.change(true)
	rpc := &rpcStream{gate: gate, direct: gate.snapshot()}
	if rpc.ConnectionPath() != "direct" {
		t.Fatal("expected direct after promotion")
	}
	gate.pause(true)
	if rpc.ConnectionPath() != "paused" || gate.path(nil) != "paused" {
		t.Fatal("short disconnect not visible")
	}
	gate.pause(false)
	if rpc.ConnectionPath() != "direct" {
		t.Fatal("expected same-generation recovery")
	}
	gate.pause(true)
	gate.change(false)
	gate.pause(false)
	if gate.path(nil) != "disconnected" {
		t.Fatal("stale recovery")
	}
	gate.change(true)
	if gate.path(nil) != "direct" || rpc.ConnectionPath() != "disconnected" {
		t.Fatal("old RPC inherited new generation")
	}
	cancel()
	if gate.path(nil) != "disconnected" {
		t.Fatal("stale lease")
	}
}

func TestWebRPCGzipCompression(t *testing.T) {
	f := setup(t)
	_, session := browser(t, f)
	lease, cancel := context.WithCancel(t.Context())
	defer cancel()
	gate := &directGate{parent: lease, pacer: newBulkPacer()}
	gate.change(true)
	h := &webHandler{Service: f.s, rpc: func(ctx context.Context, got *auth.Session, c RPCStream) {
		if err := c.Ready(); err != nil {
			return
		}
		for {
			data, err := c.ReadMessage(ctx)
			if err != nil {
				return
			}
			if c.WriteMessage(ctx, data) != nil {
				return
			}
		}
	}}
	dial := func(hello string) net.Conn {
		t.Helper()
		a, b := net.Pipe()
		t.Cleanup(func() { b.Close() })
		must(t, b.SetDeadline(time.Now().Add(3*time.Second)))
		go h.runRPC(gate.snapshot(), session, a, "secret", gate)
		must(t, writeFrame(b, []byte(hello), true))
		return b
	}

	const gzipHello = `{"type":"auth","version":1,"environmentId":"test","role":"rpc","token":"secret","orchestrationProtocol":2,"compression":"gzip"}`
	c := dial(gzipHello)
	ready := recvJSON(t, c, "ready")
	if ready["compression"] != "gzip" {
		t.Fatalf("expected ready compression=gzip, got %#v", ready)
	}

	large := []byte(`{"_tag":"Echo","payload":"` + strings.Repeat("hello-gzip-world-", 300) + `"}`)
	must(t, writeRPCFrame(c, large, true, MaxRPCMessage+1))
	var header [5]byte
	_, err := io.ReadFull(c, header[:])
	must(t, err)
	if header[4] != rpcGzipFrameType {
		t.Fatalf("expected gzip frame type %d, got %d", rpcGzipFrameType, header[4])
	}
	wireLen := int(binary.BigEndian.Uint32(header[:4])) - 1
	if wireLen >= len(large) {
		t.Fatalf("expected compressed len < %d, got %d", len(large), wireLen)
	}
	body := make([]byte, wireLen)
	_, err = io.ReadFull(c, body)
	must(t, err)
	got, err := readRPCFrame(bytes.NewReader(append(header[:], body...)), true, MaxRPCMessage+1)
	must(t, err)
	if !bytes.Equal(got, large) {
		t.Fatal("round-tripped gzip payload mismatch")
	}

	small := []byte(`{"_tag":"Ping"}`)
	must(t, writeRPCFrame(c, small, true, MaxRPCMessage+1))
	_, err = io.ReadFull(c, header[:])
	must(t, err)
	if header[4] != 1 {
		t.Fatalf("expected uncompressed frame type 1 for small payload, got %d", header[4])
	}
	smallBody := make([]byte, int(binary.BigEndian.Uint32(header[:4]))-1)
	_, err = io.ReadFull(c, smallBody)
	must(t, err)
	if !bytes.Equal(smallBody, small) {
		t.Fatal("small payload mismatch")
	}

	corrupt := []byte{0, 0, 0, 4, rpcGzipFrameType, 0x1f, 0x8b, 0x00}
	_, err = c.Write(corrupt)
	must(t, err)
	if _, err := c.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("expected EOF on corrupt gzip, got %v", err)
	}

	const plainHello = `{"type":"auth","version":1,"environmentId":"test","role":"rpc","token":"secret","orchestrationProtocol":2}`
	plain := dial(plainHello)
	plainReady := recvJSON(t, plain, "ready")
	if _, has := plainReady["compression"]; has {
		t.Fatalf("unexpected compression on plain ready: %#v", plainReady)
	}
	must(t, writeRPCFrame(plain, large, true, MaxRPCMessage+1))
	if _, err := plain.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("expected EOF when sending gzip to unnegotiated peer, got %v", err)
	}

	const badHello = `{"type":"auth","version":1,"environmentId":"test","role":"rpc","token":"secret","orchestrationProtocol":2,"compression":"brotli"}`
	bad := dial(badHello)
	if _, err := bad.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("expected EOF for invalid compression value, got %v", err)
	}
}
