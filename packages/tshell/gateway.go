package tshell

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
)

const DefaultGatewayDomain = "tshell.localhost"

type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (bc *bufferedConn) Read(p []byte) (int, error) {
	return bc.r.Read(p)
}

type chanListener struct {
	addr   net.Addr
	ch     chan net.Conn
	done   chan struct{}
	once   sync.Once
	mu     sync.RWMutex
	closed bool
}

func newChanListener(addr net.Addr) *chanListener {
	return &chanListener{
		addr: addr,
		ch:   make(chan net.Conn, 128),
		done: make(chan struct{}),
	}
}

func (l *chanListener) enqueue(conn net.Conn) bool {
	l.mu.RLock()
	defer l.mu.RUnlock()
	if l.closed {
		return false
	}
	select {
	case l.ch <- conn:
		return true
	case <-l.done:
		return false
	}
}

func (l *chanListener) Accept() (net.Conn, error) {
	select {
	case conn, ok := <-l.ch:
		if !ok {
			return nil, net.ErrClosed
		}
		return conn, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *chanListener) Close() error {
	l.once.Do(func() {
		close(l.done)
	})
	l.mu.Lock()
	if !l.closed {
		l.closed = true
		close(l.ch)
		for conn := range l.ch {
			_ = conn.Close()
		}
	}
	l.mu.Unlock()
	return nil
}

func (l *chanListener) Addr() net.Addr {
	return l.addr
}

type HostGateway struct {
	domain string

	mu       sync.RWMutex
	routes   map[string]http.Handler
	listener net.Listener
	innerLn  *chanListener
	outerSrv *http.Server
	innerSrv *http.Server
	port     int
}

func NewHostGateway(domain string) *HostGateway {
	d := strings.Trim(strings.ToLower(strings.TrimSpace(domain)), ".")
	if d == "" {
		d = DefaultGatewayDomain
	}
	return &HostGateway{
		domain: d,
		routes: make(map[string]http.Handler),
	}
}

func (g *HostGateway) Domain() string {
	return g.domain
}

func (g *HostGateway) Port() int {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.port
}

func (g *HostGateway) HostFor(label string) string {
	clean := strings.Trim(strings.ToLower(strings.TrimSpace(label)), ".")
	return clean + "." + g.domain
}

func (g *HostGateway) OriginFor(label string) string {
	return "http://" + g.HostFor(label)
}

func (g *HostGateway) Register(host string, handler http.Handler) {
	key := stripHostPort(host)
	if key == "" || handler == nil {
		return
	}
	g.mu.Lock()
	g.routes[key] = handler
	g.mu.Unlock()
}

func (g *HostGateway) Unregister(host string) {
	key := stripHostPort(host)
	if key == "" {
		return
	}
	g.mu.Lock()
	delete(g.routes, key)
	g.mu.Unlock()
}

func (g *HostGateway) Start(port int) error {
	ln, err := listenLoopback(port)
	if err != nil {
		return err
	}
	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	boundPort := 0
	if ok {
		boundPort = tcpAddr.Port
	}
	innerLn := newChanListener(ln.Addr())
	outerSrv := &http.Server{Handler: http.HandlerFunc(g.serveOuter)}
	innerSrv := &http.Server{Handler: http.HandlerFunc(g.dispatchHost)}

	g.mu.Lock()
	g.listener = ln
	g.innerLn = innerLn
	g.outerSrv = outerSrv
	g.innerSrv = innerSrv
	g.port = boundPort
	g.mu.Unlock()

	go func() {
		_ = innerSrv.Serve(innerLn)
	}()
	go func() {
		_ = outerSrv.Serve(ln)
	}()
	return nil
}

func (g *HostGateway) isAllowedConnectHost(host string) bool {
	if host == "" {
		return false
	}
	if strings.HasSuffix(host, "."+g.domain) {
		return true
	}
	g.mu.RLock()
	_, ok := g.routes[host]
	g.mu.RUnlock()
	return ok
}

func (g *HostGateway) serveOuter(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		target := strings.TrimSpace(r.Host)
		if target == "" {
			target = strings.TrimSpace(r.URL.Host)
		}
		host, port := splitHostPortDefault(target, "80")
		if port != "80" || !g.isAllowedConnectHost(host) {
			http.Error(w, "forbidden connect target", http.StatusForbidden)
			return
		}
		rc := http.NewResponseController(w)
		conn, rw, err := rc.Hijack()
		if err != nil {
			http.Error(w, "hijack unavailable", http.StatusInternalServerError)
			return
		}
		if _, err := io.WriteString(rw.Writer, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
			_ = conn.Close()
			return
		}
		if err := rw.Writer.Flush(); err != nil {
			_ = conn.Close()
			return
		}
		g.mu.RLock()
		innerLn := g.innerLn
		g.mu.RUnlock()
		if innerLn == nil {
			_ = conn.Close()
			return
		}
		var wrapped net.Conn = conn
		if rw.Reader != nil && rw.Reader.Buffered() > 0 {
			wrapped = &bufferedConn{Conn: conn, r: rw.Reader}
		}
		if !innerLn.enqueue(wrapped) {
			_ = wrapped.Close()
		}
		return
	}

	g.dispatchHost(w, r)
}

func (g *HostGateway) dispatchHost(w http.ResponseWriter, r *http.Request) {
	host := stripHostPort(r.Host)
	if host == "" && r.URL != nil {
		host = stripHostPort(r.URL.Host)
	}
	if r.URL != nil && r.URL.IsAbs() {
		u := *r.URL
		u.Scheme = ""
		u.Host = ""
		if u.Path == "" {
			u.Path = "/"
		}
		r.URL = &u
		r.RequestURI = u.RequestURI()
	}

	g.mu.RLock()
	handler := g.routes[host]
	g.mu.RUnlock()
	if handler == nil {
		http.NotFound(w, r)
		return
	}
	handler.ServeHTTP(w, r)
}

func (g *HostGateway) Shutdown(ctx context.Context) error {
	g.mu.RLock()
	outerSrv := g.outerSrv
	innerSrv := g.innerSrv
	innerLn := g.innerLn
	g.mu.RUnlock()

	var errs []error
	if outerSrv != nil {
		if err := outerSrv.Shutdown(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	if innerSrv != nil {
		if err := innerSrv.Shutdown(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	if innerLn != nil {
		if err := innerLn.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func stripHostPort(raw string) string {
	host, _ := splitHostPortDefault(raw, "")
	return host
}

func splitHostPortDefault(raw, defaultPort string) (host string, port string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", defaultPort
	}
	if h, p, err := net.SplitHostPort(trimmed); err == nil {
		return strings.ToLower(strings.Trim(strings.TrimSpace(h), "[]")), strings.TrimSpace(p)
	}
	if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
		return strings.ToLower(strings.Trim(trimmed, "[]")), defaultPort
	}
	return strings.ToLower(trimmed), defaultPort
}
