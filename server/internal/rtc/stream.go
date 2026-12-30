package rtc

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

var singleRange = regexp.MustCompile(`^bytes=([0-9]{1,19}-[0-9]{0,19}|-[0-9]{1,19})$`)
var signedPath = regexp.MustCompile(`^/api/(assets/[a-zA-Z0-9_-]+\.[a-zA-Z0-9_-]+/[^/\\\x00-\x1f]+|attachments/upload/[a-zA-Z0-9_-]+\.[a-zA-Z0-9_-]+)$`)

// RegisterSnapshots must run before serving. Never dispatch peer input to the host mux.
func (s *Service) RegisterSnapshots(shell, thread http.HandlerFunc) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/orchestration/shell", shell)
	mux.HandleFunc("GET /api/orchestration/threads/{threadId}", thread)
	mux.HandleFunc("GET /api/orchestration/threads/{threadId}/{view}", thread)
	s.snapshots = mux
}

var snapshotPath = regexp.MustCompile(`^/api/orchestration/(shell|threads/[a-zA-Z0-9_-]+(/(bounded|history|transcript))?)$`)

// stream is the request body and response writer for a single approved operation.
type stream struct {
	peer           *peer
	pacer          *bulkPacer
	id             uint32
	ctx            context.Context
	cancel         context.CancelFunc
	req            *http.Request
	header         http.Header
	responded      bool
	checked        int64
	mu             sync.Mutex
	wake           chan struct{}
	input          bytes.Buffer
	started, ended bool
	received       int64
	uncredited     int
	outstanding    int
}

func (p *peer) newStream(in request) (*stream, bool) {
	return p.newStreamContext(p.ctx, in)
}
func (p *peer) newStreamContext(parent context.Context, in request) (*stream, bool) {
	u, err := url.ParseRequestURI(in.Path)
	if err != nil || u.IsAbs() || u.Host != "" || u.Opaque != "" || strings.ContainsAny(in.Path, "# \t\r\n\\") || strings.Contains(strings.ToLower(u.EscapedPath()), "%2f") || strings.HasSuffix(u.Path, "/.") || strings.HasSuffix(u.Path, "/..") {
		return nil, false
	}
	h := make(http.Header)
	size := *in.Size
	path := &url.URL{Path: u.Path}
	snapshot := snapshotPath.MatchString(u.Path)
	if snapshot {
		if p.service == nil || p.service.snapshots == nil || in.Method != "GET" || size != 0 || len(in.Path) > 4096 || u.EscapedPath() != u.Path || len(in.Headers) < 1 || len(in.Headers) > 2 || in.Headers["x-t3-orchestration-protocol"] != "2" {
			return nil, false
		}
		for k, v := range in.Headers {
			switch k {
			case "x-t3-orchestration-protocol":
				if v != "2" {
					return nil, false
				}
			case "accept-encoding":
				if v != "gzip" {
					return nil, false
				}
				h.Set("Accept-Encoding", "gzip")
			default:
				return nil, false
			}
		}
		path.RawQuery = u.RawQuery
		h.Set("X-T3-Orchestration-Protocol", "2")
	} else if !signedPath.MatchString(u.Path) {
		return nil, false
	} else {
		switch in.Method {
		case "GET":
			if size != 0 || !strings.HasPrefix(u.Path, "/api/assets/") {
				return nil, false
			}
			for k, v := range in.Headers {
				if k != "range" || !singleRange.MatchString(v) {
					return nil, false
				}
				h.Set("Range", v)
			}
		case "POST":
			if size < 1 || size > 50<<20 || !strings.HasPrefix(u.Path, "/api/attachments/upload/") {
				return nil, false
			}
			for k, v := range in.Headers {
				if k != "content-type" || len(v) > 256 || strings.ContainsAny(v, "\r\n\x00") {
					return nil, false
				}
			}
		default:
			return nil, false
		}
	}
	// Only snapshot queries are forwarded. Signed metadata is authoritative for assets.
	ctx, cancel := context.WithTimeout(parent, 10*time.Minute)
	st := &stream{peer: p, id: in.ID, ctx: ctx, cancel: cancel, wake: make(chan struct{}, 1), header: make(http.Header)}
	req := &http.Request{Method: in.Method, URL: path, Header: h, ContentLength: size, Body: http.NoBody}
	if size > 0 {
		req.Body = io.NopCloser(st)
	}
	if !snapshot && in.Method == http.MethodGet {
		st.pacer = p.pacer
	}
	st.req = req.WithContext(ctx)
	return st, true
}
func (s *stream) check(scope string) error {
	if err := s.ctx.Err(); err != nil {
		return err
	}
	return s.peer.service.auth.CheckSession(s.peer.session, readScope, scope)
}
func (s *stream) serve() {
	gate := s.peer.service.drain
	if !gate.TryRLock() {
		s.peer.reject(s.id, "busy")
		return
	}
	scope := readScope
	if s.req.Method == "POST" {
		defer gate.RUnlock()
		scope = writeScope
	} else {
		gate.RUnlock()
	}
	if s.check(scope) != nil {
		s.peer.reject(s.id, "forbidden")
		return
	}
	if snapshotPath.MatchString(s.req.URL.Path) {
		s.peer.service.snapshots.ServeHTTP(s, s.req)
	} else {
		s.peer.service.assets.ServeDirect(s, s.req, s.check)
	}
	if errors.Is(s.ctx.Err(), context.DeadlineExceeded) {
		s.peer.reject(s.id, "timeout")
		return
	}
	if s.ctx.Err() != nil {
		return
	}
	if !s.responded {
		s.WriteHeader(200)
	}
	s.peer.control(map[string]any{"type": "end", "id": s.id})
}
func (s *stream) notify() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}
func (s *stream) wait() error {
	select {
	case <-s.ctx.Done():
		return s.ctx.Err()
	case <-s.wake:
		return nil
	case <-time.After(30 * time.Second):
		s.cancel()
		s.peer.reject(s.id, "timeout")
		return context.DeadlineExceeded
	}
}
func (s *stream) receive(data []byte) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx.Err() != nil {
		return true
	}
	if !s.started || s.ended || s.uncredited+len(data) > window || s.received+int64(len(data)) > s.req.ContentLength {
		return false
	}
	if data == nil {
		s.ended = true
	} else {
		s.uncredited += len(data)
		s.input.Write(data)
		s.received += int64(len(data))
	}
	s.notify()
	return true
}
func (s *stream) Read(b []byte) (int, error) {
	if !s.started {
		s.mu.Lock()
		s.started = true
		ok := s.peer.control(map[string]any{"type": "continue", "id": s.id})
		s.mu.Unlock()
		if !ok {
			return 0, context.Canceled
		}
	}
	for {
		if err := s.ctx.Err(); err != nil {
			return 0, err
		}
		s.mu.Lock()
		n, _ := s.input.Read(b)
		ended := s.ended
		s.mu.Unlock()
		if n > 0 {
			s.checked += int64(n)
			if s.checked >= window {
				if err := s.check(writeScope); err != nil {
					s.peer.cancel()
					return 0, err
				}
				s.checked = 0
			}
			s.peer.received.Add(int64(n))
			s.mu.Lock()
			ok := s.peer.control(map[string]any{"type": "ack", "id": s.id, "bytes": n})
			s.uncredited -= n
			s.mu.Unlock()
			if !ok {
				return 0, context.Canceled
			}
			return n, nil
		}
		if ended {
			return 0, io.EOF
		}
		if err := s.wait(); err != nil {
			return 0, err
		}
	}
}
func (s *stream) ack(n int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if n > s.outstanding {
		return false
	}
	s.outstanding -= n
	s.notify()
	return true
}
func (s *stream) Header() http.Header { return s.header }
func (s *stream) WriteHeader(status int) {
	if s.responded || s.ctx.Err() != nil {
		return
	}
	s.responded = true
	headers := map[string]string{}
	for _, k := range []string{"content-type", "content-encoding", "content-length", "content-range", "accept-ranges", "content-disposition", "content-security-policy", "x-content-type-options", "cache-control", "last-modified", "x-t3lite-revision"} {
		if v := s.header.Get(k); v != "" {
			headers[k] = v
		}
	}
	s.peer.control(map[string]any{"type": "response", "id": s.id, "status": status, "headers": headers})
}
func (s *stream) Write(b []byte) (int, error) {
	if !s.responded {
		s.WriteHeader(200)
	}
	written := 0
	for len(b) > 0 {
		if err := s.ctx.Err(); err != nil {
			return written, err
		}
		s.mu.Lock()
		// Mirror the upload credit limit. An ACK releases the writer without
		// waiting for the next transport buffer sample.
		limit := window
		if s.pacer != nil && s.pacer.interactiveNow() {
			limit = 3 * chunk
		}
		n := min(chunk, len(b), max(0, limit-s.outstanding))
		s.mu.Unlock()
		if n == 0 {
			if err := s.wait(); err != nil {
				return written, err
			}
			continue
		}
		if s.pacer != nil {
			if err := s.pacer.wait(s.ctx); err != nil {
				return written, err
			}
		}
		// Only this writer consumes credit. ACKs can only free more while we wait.
		s.mu.Lock()
		s.outstanding += n
		s.mu.Unlock()
		frame := make([]byte, n+4)
		binary.BigEndian.PutUint32(frame, s.id)
		copy(frame[4:], b[:n])
		if !s.peer.send(s.ctx, frame, false) {
			return written, context.Canceled
		}
		s.peer.sent.Add(int64(n))
		written += n
		b = b[n:]
	}
	return written, nil
}
