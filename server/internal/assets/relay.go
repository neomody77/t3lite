package assets

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"

	"golang.org/x/time/rate"
)

// One budget per service, shared across sessions, directions and Range requests.
type relayBudget struct {
	enabled                                bool
	limit                                  *rate.Limiter
	chunk                                  int
	maxActive                              int64
	active, rejected, uploaded, downloaded atomic.Int64
}

func newRelayBudget() *relayBudget {
	bps, err := strconv.Atoi(os.Getenv("T3LITE_RTC_RELAY_BYTES_PER_SEC"))
	if err != nil || bps < 0 {
		bps = 524288
	}
	return makeRelayBudget(bps, os.Getenv("T3LITE_RTC_ASSETS") == "1")
}

// EnableBrowserRelayBudget configures the shared browser fallback before serving.
// The Tailcat bootstrap does not require enabling the separate Pion offer route.
func (s *Service) EnableBrowserRelayBudget(bytesPerSecond int) {
	if bytesPerSecond <= 0 {
		bytesPerSecond = 524288
	}
	s.relay = makeRelayBudget(bytesPerSecond, true)
}

func makeRelayBudget(bps int, enabled bool) *relayBudget {
	concurrency, err := strconv.Atoi(os.Getenv("T3LITE_RTC_RELAY_CONCURRENCY"))
	if err != nil || concurrency < 1 {
		concurrency = 2
	}
	b := &relayBudget{enabled: enabled, maxActive: int64(concurrency), chunk: 32 << 10}
	if bps > 0 {
		b.chunk = min(b.chunk, max(1, bps/10))
		b.limit = rate.NewLimiter(rate.Limit(bps), b.chunk)
	}
	return b
}

// RelayStats counts payload bytes read from uploads and written to responses.
func (s *Service) RelayStats() (active, rejected, uploaded, downloaded int64) {
	b := s.relay
	return b.active.Load(), b.rejected.Load(), b.uploaded.Load(), b.downloaded.Load()
}

// These are routing hints only. Signed URLs remain mandatory. Reverse proxies
// may connect over loopback, so RemoteAddr cannot identify local development.
func (b *relayBudget) browserRelay(r *http.Request) bool {
	if !b.enabled {
		return false
	}
	if r.Header.Get("X-T3lite-Relay") == "1" {
		return true
	}
	for _, c := range r.Cookies() {
		if strings.HasPrefix(c.Name, "t3_session_") && c.Value != "" {
			return relayOrigin(r)
		}
	}
	return false
}

func relayOrigin(r *http.Request) bool {
	if !localHost((&url.URL{Host: r.Host}).Hostname()) || r.Header.Get("X-Forwarded-Proto") == "https" {
		return true
	}
	// Some proxies rewrite Host without forwarding the original authority.
	if !localHost((&url.URL{Host: r.Header.Get("X-Forwarded-Host")}).Hostname()) {
		return true
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		origin = r.Referer()
	}
	u, err := url.Parse(origin)
	return err == nil && u.Scheme == "https" && !localHost(u.Hostname())
}

func localHost(host string) bool {
	ip := net.ParseIP(host)
	return host == "" || strings.EqualFold(host, "localhost") || ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified()
}

func (b *relayBudget) acquire(w http.ResponseWriter) bool {
	for {
		n := b.active.Load()
		if n >= b.maxActive {
			b.rejected.Add(1)
			w.Header().Set("Retry-After", "1")
			http.Error(w, "Relay busy", http.StatusTooManyRequests)
			return false
		}
		if b.active.CompareAndSwap(n, n+1) {
			return true
		}
	}
}

func (b *relayBudget) wait(ctx context.Context, n int) error {
	if b.limit == nil || n == 0 {
		return ctx.Err()
	}
	return b.limit.WaitN(ctx, n)
}

type relayReader struct {
	src    io.Reader
	ctx    context.Context
	budget *relayBudget
}

func (r relayReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	// Charge actual bytes, including short reads, before passing them to disk.
	n, err := r.src.Read(p[:min(len(p), r.budget.chunk)])
	r.budget.uploaded.Add(int64(n))
	if waitErr := r.budget.wait(r.ctx, n); waitErr != nil {
		return 0, waitErr
	}
	return n, err
}

// Expose only ResponseWriter, hiding ReaderFrom so ServeContent's io.Copy
// cannot send a file around Write. This also covers multipart ranges.
type relayWriter struct {
	http.ResponseWriter
	ctx    context.Context
	budget *relayBudget
}

func (w relayWriter) Write(p []byte) (int, error) {
	written := 0
	for len(p) > 0 {
		size := min(len(p), w.budget.chunk)
		if err := w.budget.wait(w.ctx, size); err != nil {
			return written, err
		}
		n, err := w.ResponseWriter.Write(p[:size])
		w.budget.downloaded.Add(int64(n))
		written += n
		if err != nil {
			return written, err
		}
		if n != size {
			return written, io.ErrShortWrite
		}
		p = p[n:]
	}
	return written, nil
}
