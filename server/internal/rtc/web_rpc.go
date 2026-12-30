//go:build tailcatrtc

package rtc

import (
	"bufio"
	"context"
	"net"
	"sync"
	"time"

	"golang.org/x/time/rate"
	"t3lite.local/server/internal/auth"
	"tailscale.com/types/key"
)

// Bound incomplete handshakes and active streams together. Never queue a socket
// waiting for direct connectivity or migrate a socket to a later generation.
func (h *webHandler) acceptRPC(ctx context.Context, session *auth.Session, srv *webServer, peer key.NodePublic, token string, gate *directGate) {
	var wg sync.WaitGroup
	defer wg.Wait()
	slots := make(chan struct{}, 4)
	starts := rate.NewLimiter(2, 8)
	for {
		c, err := srv.rpc.AcceptContext(ctx)
		if err != nil {
			return
		}
		direct := gate.snapshot()
		other, ok := srv.PeerKey(c.RemoteAddr())
		if direct == nil || direct.Err() != nil || !ok || other != peer || !starts.Allow() {
			c.Close()
			continue
		}
		select {
		case slots <- struct{}{}:
			wg.Go(func() {
				defer func() { <-slots }()
				h.runRPC(direct, session, c, token, gate)
			})
		default:
			c.Close()
		}
	}
}

func (h *webHandler) runRPC(direct context.Context, session *auth.Session, c net.Conn, token string, gate *directGate) {
	defer c.Close()
	stop := context.AfterFunc(direct, func() { c.Close() })
	defer stop()
	ok, compression := h.verifyRPCAuth(c, session, token, time.Now().Add(5*time.Second))
	if !ok || direct.Err() != nil {
		return
	}
	h.rpc(direct, session, &rpcStream{Conn: c, reader: bufio.NewReader(c), direct: direct, handler: h, gate: gate, compressGzip: compression == "gzip"})
}

type rpcStream struct {
	gate         *directGate
	net.Conn
	reader       *bufio.Reader
	direct       context.Context
	handler      *webHandler
	compressGzip bool
}

func (c *rpcStream) ConnectionPath() string { return c.gate.path(c.direct) }

func (c *rpcStream) Ready() error {
	if err := c.direct.Err(); err != nil {
		return err
	}
	comp := ""
	if c.compressGzip {
		comp = "gzip"
	}
	return c.handler.readyWithCompression(c.Conn, comp)
}
func (c *rpcStream) CloseNow() error { return c.Close() }
func (c *rpcStream) ReadMessage(ctx context.Context) ([]byte, error) {
	// Allow idle subscriptions, but bound the time to finish a started frame.
	if _, err := c.reader.Peek(1); err != nil {
		return nil, err
	}
	if err := c.SetReadDeadline(time.Now().Add(30 * time.Second)); err != nil {
		return nil, err
	}
	data, err := readRPCFrame(c.reader, c.compressGzip, MaxRPCMessage+1)
	if err != nil {
		return nil, err
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	c.gate.pacer.interactive()
	return data, c.SetReadDeadline(time.Time{})
}
func (c *rpcStream) WriteMessage(ctx context.Context, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	deadline, _ := ctx.Deadline()
	err := c.SetWriteDeadline(deadline)
	if err == nil {
		c.gate.pacer.interactive()
		err = writeRPCFrame(c.Conn, data, c.compressGzip, MaxRPCMessage+1)
	}
	if err != nil {
		c.Close()
	}
	return err
}
