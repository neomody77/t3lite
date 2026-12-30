// Package forward owns the lifetime of a TCP forwarding listener and every socket it accepts.
package forward

import (
	"bytes"
	"context"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

const (
	fastStartBytes    = 64 * 1024
	bulkChunkBytes    = 16 * 1024
	interactiveWindow = 180 * time.Millisecond
	bulkYieldDelay    = 24 * time.Millisecond
)

var websocketUpgradeHeader = []byte("upgrade: websocket")

type Dial func(context.Context) (net.Conn, error)

type priorityScheduler struct {
	interactiveUntil atomic.Int64
	bulkTurn         chan struct{}
	mu               sync.Mutex
	lastBulkGrant    time.Time
}

func newPriorityScheduler() *priorityScheduler {
	return &priorityScheduler{bulkTurn: make(chan struct{}, 1)}
}

func (pq *priorityScheduler) noteInteractive() {
	pq.interactiveUntil.Store(time.Now().Add(interactiveWindow).UnixNano())
}

func (pq *priorityScheduler) waitBulkChunk(ctx context.Context) error {
	select {
	case pq.bulkTurn <- struct{}{}:
		defer func() { <-pq.bulkTurn }()
	case <-ctx.Done():
		return ctx.Err()
	}
	now := time.Now()
	pq.mu.Lock()
	last := pq.lastBulkGrant
	pq.mu.Unlock()
	if now.UnixNano() < pq.interactiveUntil.Load() && !last.IsZero() {
		if delay := last.Add(bulkYieldDelay).Sub(now); delay > 0 {
			timer := time.NewTimer(delay)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			}
		}
	}
	pq.mu.Lock()
	pq.lastBulkGrant = time.Now()
	pq.mu.Unlock()
	return nil
}

type Listener struct {
	listener net.Listener
	dial     Dial
	pq       *priorityScheduler
	ctx      context.Context
	cancel   context.CancelFunc
	mu       sync.Mutex
	closed   bool
	sockets  map[net.Conn]struct{}
	wg       sync.WaitGroup
	slots    chan struct{}
	done     chan struct{}
}

func New(ctx context.Context, listener net.Listener, dial Dial) *Listener {
	ctx, cancel := context.WithCancel(ctx)
	f := &Listener{listener: listener, dial: dial, pq: newPriorityScheduler(), ctx: ctx, cancel: cancel, sockets: make(map[net.Conn]struct{}), slots: make(chan struct{}, 128), done: make(chan struct{})}
	f.wg.Add(1)
	go f.accept()
	return f
}

func (f *Listener) Addr() net.Addr { return f.listener.Addr() }

func (f *Listener) track(c net.Conn) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		c.Close()
		return false
	}
	f.sockets[c] = struct{}{}
	return true
}

func (f *Listener) forget(c net.Conn) {
	c.Close()
	f.mu.Lock()
	delete(f.sockets, c)
	f.mu.Unlock()
}

func (f *Listener) accept() {
	defer f.wg.Done()
	for {
		c, err := f.listener.Accept()
		if err != nil {
			return
		}
		select {
		case f.slots <- struct{}{}:
		default:
			c.Close()
			continue
		}
		if !f.track(c) {
			<-f.slots
			return
		}
		f.wg.Add(1)
		go func() {
			defer f.wg.Done()
			defer func() { <-f.slots }()
			defer f.forget(c)
			ctx, cancel := context.WithTimeout(f.ctx, 20*time.Second)
			upstream, err := f.dial(ctx)
			cancel()
			if err != nil {
				return
			}
			if !f.track(upstream) {
				return
			}
			defer f.forget(upstream)
			splice(f.ctx, f.pq, c, upstream)
		}()
	}
}

func bytesContainsFold(haystack, needleLower []byte) bool {
	return bytes.Contains(bytes.ToLower(haystack), needleLower)
}

func writeAll(dst net.Conn, data []byte) error {
	for len(data) > 0 {
		n, err := dst.Write(data)
		if err != nil {
			return err
		}
		if n <= 0 {
			return io.ErrShortWrite
		}
		data = data[n:]
	}
	return nil
}

// A FIN closes just the write half. The peer may still send its response; a
// bounded drain prevents a peer from keeping a half-closed stream alive forever.
func splice(ctx context.Context, pq *priorityScheduler, clientConn, upstreamConn net.Conn) {
	done := make(chan struct{}, 2)
	var isInteractive atomic.Bool
	copyHalf := func(dst, src net.Conn, isClientToUpstream bool) {
		buf := make([]byte, 32*1024)
		var transferred int64
		firstRead := true
		var err error
		for {
			interactive := isInteractive.Load()
			limit := len(buf)
			if !interactive && transferred >= fastStartBytes {
				if waitErr := pq.waitBulkChunk(ctx); waitErr != nil {
					err = waitErr
					break
				}
				if limit > bulkChunkBytes {
					limit = bulkChunkBytes
				}
			}
			var n int
			n, err = src.Read(buf[:limit])
			if n > 0 {
				if firstRead && isClientToUpstream && bytesContainsFold(buf[:n], websocketUpgradeHeader) {
					isInteractive.Store(true)
					interactive = true
				}
				firstRead = false
				if interactive {
					pq.noteInteractive()
				}
				if werr := writeAll(dst, buf[:n]); werr != nil {
					err = werr
					break
				}
				if interactive {
					pq.noteInteractive()
				}
				transferred += int64(n)
			}
			if err != nil {
				break
			}
		}
		if half, ok := dst.(interface{ CloseWrite() error }); ok && err == io.EOF {
			half.CloseWrite()
			src.SetWriteDeadline(time.Now().Add(30 * time.Second))
			dst.SetReadDeadline(time.Now().Add(30 * time.Second))
		} else {
			clientConn.Close()
			upstreamConn.Close()
		}
		done <- struct{}{}
	}
	go copyHalf(upstreamConn, clientConn, true)
	go copyHalf(clientConn, upstreamConn, false)
	<-done
	<-done
}

func (f *Listener) Close() error {
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		<-f.done
		return nil
	}
	f.closed = true
	f.cancel()
	f.listener.Close()
	for c := range f.sockets {
		c.Close()
	}
	f.mu.Unlock()
	f.wg.Wait()
	close(f.done)
	return nil
}
