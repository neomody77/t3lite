// Package forward owns the lifetime of a TCP forwarding listener and every socket it accepts.
package forward

import (
	"context"
	"io"
	"net"
	"sync"
	"time"
)

type Dial func(context.Context) (net.Conn, error)

type Listener struct {
	listener net.Listener
	dial     Dial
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
	f := &Listener{listener: listener, dial: dial, ctx: ctx, cancel: cancel, sockets: make(map[net.Conn]struct{}), slots: make(chan struct{}, 128), done: make(chan struct{})}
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
			splice(c, upstream)
		}()
	}
}

// A FIN closes just the write half. The peer may still send its response; a
// bounded drain prevents a peer from keeping a half-closed stream alive forever.
func splice(a, b net.Conn) {
	done := make(chan struct{}, 2)
	copyHalf := func(dst, src net.Conn) {
		_, err := io.Copy(dst, src)
		if half, ok := dst.(interface{ CloseWrite() error }); ok && err == nil {
			half.CloseWrite()
			src.SetWriteDeadline(time.Now().Add(30 * time.Second))
			dst.SetReadDeadline(time.Now().Add(30 * time.Second))
		} else {
			a.Close()
			b.Close()
		}
		done <- struct{}{}
	}
	go copyHalf(a, b)
	go copyHalf(b, a)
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
