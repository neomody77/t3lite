package tshell

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	smallDownloadThreshold = 2 * 1024 * 1024
	syncCompleteThreshold  = 4 * 1024 * 1024
	rangeChunkBytes        = 512 * 1024
	streamBufBytes         = 64 * 1024
	maxChunkRetries        = 3
)

type DownloadOptions struct {
	URL      string `json:"url"`
	Filename string `json:"filename,omitempty"`
}

type DownloadResult struct {
	Path       string `json:"path"`
	Filename   string `json:"filename"`
	TotalBytes int64  `json:"totalBytes"`
	Queued     bool   `json:"queued"`
}

type DownloadManager struct {
	downloadsDir string
	client       *http.Client
	onFinished   func(path string)

	fastSem chan struct{}
	bulkSem chan struct{}
	pathMu  sync.Mutex

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

func isGatewayHost(host, domain string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	d := strings.ToLower(strings.TrimSpace(domain))
	return h != "" && d != "" && (h == d || strings.HasSuffix(h, "."+d))
}

func NewDownloadManager(downloadsDir string, gateway *HostGateway, onFinished func(path string)) *DownloadManager {
	transport := newSmartTransport()
	if gateway != nil {
		baseDial := (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext
		transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			if host, _, err := net.SplitHostPort(addr); err == nil && isGatewayHost(host, gateway.Domain()) {
				return baseDial(ctx, "tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(gateway.Port())))
			}
			return baseDial(ctx, network, addr)
		}
	}
	if onFinished == nil {
		onFinished = notifyDownloadFinishedNative
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &DownloadManager{
		downloadsDir: downloadsDir,
		client:       &http.Client{Transport: transport},
		onFinished:   onFinished,
		fastSem:      make(chan struct{}, 2),
		bulkSem:      make(chan struct{}, 1),
		ctx:          ctx,
		cancel:       cancel,
	}
}

func (m *DownloadManager) Close() {
	m.cancel()
	m.wg.Wait()
	if t, ok := m.client.Transport.(*http.Transport); ok {
		t.CloseIdleConnections()
	}
}

func sanitizeDownloadFilename(raw string) string {
	trimmed := strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	base := path.Base(trimmed)
	if base == "" || base == "." || base == "/" {
		base = "download"
	}
	var b strings.Builder
	for _, r := range base {
		if r < 0x20 || r == 0x7f || r == '/' || r == ':' {
			b.WriteByte('_')
			continue
		}
		b.WriteRune(r)
	}
	clean := strings.TrimLeft(strings.TrimSpace(b.String()), ".")
	if clean == "" {
		return "download"
	}
	return clean
}

func filenameFromHeadersOrURL(requested string, resp *http.Response, target *url.URL) string {
	if strings.TrimSpace(requested) != "" {
		return sanitizeDownloadFilename(requested)
	}
	if resp != nil {
		if cd := resp.Header.Get("Content-Disposition"); cd != "" {
			if _, params, err := mime.ParseMediaType(cd); err == nil {
				if fn := strings.TrimSpace(params["filename"]); fn != "" {
					return sanitizeDownloadFilename(fn)
				}
			}
		}
	}
	if target != nil {
		return sanitizeDownloadFilename(target.Path)
	}
	return "download"
}

func (m *DownloadManager) allocateTempDestination(filename string) (destPath, partPath string, file *os.File, err error) {
	m.pathMu.Lock()
	defer m.pathMu.Unlock()
	if err := os.MkdirAll(m.downloadsDir, 0o755); err != nil {
		return "", "", nil, err
	}
	ext := filepath.Ext(filename)
	stem := strings.TrimSuffix(filename, ext)
	if stem == "" {
		stem = "download"
	}
	for i := range 10000 {
		candidate := filename
		if i > 0 {
			candidate = fmt.Sprintf("%s (%d)%s", stem, i, ext)
		}
		dest := filepath.Join(m.downloadsDir, candidate)
		if _, statErr := os.Stat(dest); statErr == nil {
			continue
		}
		part := dest + ".tshell.part"
		f, openErr := os.OpenFile(part, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
		if openErr == nil {
			return dest, part, f, nil
		}
		if errors.Is(openErr, os.ErrExist) {
			continue
		}
		return "", "", nil, openErr
	}
	return "", "", nil, errors.New("could not allocate unique download filename")
}

func parseContentRange(header string) (start, end, total int64, ok bool) {
	unit, spec, found := strings.Cut(strings.TrimSpace(header), " ")
	if !found || !strings.EqualFold(unit, "bytes") {
		return 0, 0, 0, false
	}
	rng, totalStr, found := strings.Cut(strings.TrimSpace(spec), "/")
	if !found {
		return 0, 0, 0, false
	}
	startStr, endStr, found := strings.Cut(rng, "-")
	if !found {
		return 0, 0, 0, false
	}
	s, err := strconv.ParseInt(startStr, 10, 64)
	if err != nil || s < 0 {
		return 0, 0, 0, false
	}
	e, err := strconv.ParseInt(endStr, 10, 64)
	if err != nil || e < s {
		return 0, 0, 0, false
	}
	if totalStr == "*" {
		return s, e, -1, true
	}
	tot, err := strconv.ParseInt(totalStr, 10, 64)
	if err != nil || tot <= e {
		return 0, 0, 0, false
	}
	return s, e, tot, true
}

func acquireLane(ctx context.Context, sem chan struct{}) (func(), error) {
	select {
	case sem <- struct{}{}:
		return func() { <-sem }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (m *DownloadManager) laneForSize(total int64) chan struct{} {
	if total > 0 && total <= smallDownloadThreshold {
		return m.fastSem
	}
	return m.bulkSem
}

func (m *DownloadManager) fetchRangeChunk(ctx context.Context, rawURL string, start, end int64) (data []byte, total int64, eof bool, err error) {
	for attempt := 1; attempt <= maxChunkRetries; attempt++ {
		if ctx.Err() != nil {
			return nil, 0, false, ctx.Err()
		}
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if reqErr != nil {
			return nil, 0, false, reqErr
		}
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
		resp, doErr := m.client.Do(req)
		if doErr != nil {
			err = doErr
		} else {
			if resp.StatusCode == http.StatusRequestedRangeNotSatisfiable {
				_ = resp.Body.Close()
				return nil, 0, true, nil
			}
			if resp.StatusCode != http.StatusPartialContent {
				_ = resp.Body.Close()
				err = fmt.Errorf("unexpected range status %d", resp.StatusCode)
			} else {
				rs, re, rt, ok := parseContentRange(resp.Header.Get("Content-Range"))
				if !ok || rs != start {
					_ = resp.Body.Close()
					err = errors.New("invalid Content-Range response")
				} else {
					expected := re - rs + 1
					var buf bytes.Buffer
					_, rerr := io.Copy(&buf, io.LimitReader(resp.Body, expected+1))
					_ = resp.Body.Close()
					if rerr != nil {
						err = rerr
					} else if int64(buf.Len()) != expected {
						err = io.ErrUnexpectedEOF
					} else {
						return buf.Bytes(), rt, false, nil
					}
				}
			}
		}
		if attempt < maxChunkRetries {
			timer := time.NewTimer(time.Duration(attempt) * 150 * time.Millisecond)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return nil, 0, false, ctx.Err()
			}
		}
	}
	return nil, 0, false, err
}

func (m *DownloadManager) finalizeFile(f *os.File, partPath, destPath string) error {
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(partPath)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(partPath)
		return err
	}
	if err := os.Rename(partPath, destPath); err != nil {
		_ = os.Remove(partPath)
		return err
	}
	if m.onFinished != nil {
		m.onFinished(destPath)
	}
	return nil
}

func (m *DownloadManager) streamBodyToFile(ctx context.Context, body io.Reader, f *os.File) (int64, error) {
	buf := make([]byte, streamBufBytes)
	var total int64
	for {
		if ctx.Err() != nil {
			return total, ctx.Err()
		}
		n, rerr := body.Read(buf)
		if n > 0 {
			written, werr := f.Write(buf[:n])
			total += int64(written)
			if werr != nil {
				return total, werr
			}
		}
		if rerr == io.EOF {
			return total, nil
		}
		if rerr != nil {
			return total, rerr
		}
	}
}

func (m *DownloadManager) fetchRemainingRangeChunks(ctx context.Context, rawURL string, f *os.File, offset, total int64) (int64, error) {
	for total < 0 || offset < total {
		end := offset + rangeChunkBytes - 1
		if total >= 0 && end >= total {
			end = total - 1
		}
		chunk, nextTotal, eof, err := m.fetchRangeChunk(ctx, rawURL, offset, end)
		if err != nil {
			return offset, err
		}
		if eof || len(chunk) == 0 {
			return offset, nil
		}
		if _, err := f.WriteAt(chunk, offset); err != nil {
			return offset, err
		}
		offset += int64(len(chunk))
		if nextTotal > 0 {
			total = nextTotal
		}
	}
	return offset, nil
}

func (m *DownloadManager) StartDownload(ctx context.Context, opts DownloadOptions) (DownloadResult, error) {
	rawURL := strings.TrimSpace(opts.URL)
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Host == "" {
		return DownloadResult{}, errors.New("invalid download URL")
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return DownloadResult{}, errors.New("unsupported download scheme")
	}

	probeReq, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return DownloadResult{}, err
	}
	probeReq.Header.Set("Range", fmt.Sprintf("bytes=0-%d", rangeChunkBytes-1))
	resp, err := m.client.Do(probeReq)
	if err != nil {
		return DownloadResult{}, err
	}
	defer func() {
		if resp != nil {
			_ = resp.Body.Close()
		}
	}()

	isRange := resp.StatusCode == http.StatusPartialContent
	if !isRange && resp.StatusCode != http.StatusOK {
		return DownloadResult{}, fmt.Errorf("download failed with HTTP %d", resp.StatusCode)
	}

	var firstChunk []byte
	var total int64 = -1
	if isRange {
		rs, re, rt, ok := parseContentRange(resp.Header.Get("Content-Range"))
		if !ok || rs != 0 {
			return DownloadResult{}, errors.New("invalid Content-Range response")
		}
		total = rt
		expected := re - rs + 1
		var buf bytes.Buffer
		if _, rerr := io.Copy(&buf, io.LimitReader(resp.Body, expected+1)); rerr != nil {
			return DownloadResult{}, rerr
		}
		if int64(buf.Len()) != expected {
			return DownloadResult{}, io.ErrUnexpectedEOF
		}
		firstChunk = buf.Bytes()
	} else {
		total = resp.ContentLength
	}

	filename := filenameFromHeadersOrURL(opts.Filename, resp, parsed)
	destPath, partPath, f, err := m.allocateTempDestination(filename)
	if err != nil {
		return DownloadResult{}, err
	}
	finalName := filepath.Base(destPath)

	if isRange {
		if _, err := f.WriteAt(firstChunk, 0); err != nil {
			_ = f.Close()
			_ = os.Remove(partPath)
			return DownloadResult{}, err
		}
		written := int64(len(firstChunk))
		if total >= 0 && written >= total {
			if err := m.finalizeFile(f, partPath, destPath); err != nil {
				return DownloadResult{}, err
			}
			return DownloadResult{Path: destPath, Filename: finalName, TotalBytes: written, Queued: false}, nil
		}
		if total < 0 || total > syncCompleteThreshold {
			_ = resp.Body.Close()
			resp = nil
			m.wg.Add(1)
			go func() {
				defer m.wg.Done()
				release, err := acquireLane(m.ctx, m.bulkSem)
				if err != nil {
					_ = f.Close()
					_ = os.Remove(partPath)
					return
				}
				defer release()
				if _, err := m.fetchRemainingRangeChunks(m.ctx, rawURL, f, written, total); err != nil {
					_ = f.Close()
					_ = os.Remove(partPath)
					return
				}
				_ = m.finalizeFile(f, partPath, destPath)
			}()
			return DownloadResult{Path: destPath, Filename: finalName, TotalBytes: total, Queued: true}, nil
		}

		release, err := acquireLane(ctx, m.laneForSize(total))
		if err != nil {
			_ = f.Close()
			_ = os.Remove(partPath)
			return DownloadResult{}, err
		}
		defer release()
		finalBytes, err := m.fetchRemainingRangeChunks(ctx, rawURL, f, written, total)
		if err != nil {
			_ = f.Close()
			_ = os.Remove(partPath)
			return DownloadResult{}, err
		}
		if err := m.finalizeFile(f, partPath, destPath); err != nil {
			return DownloadResult{}, err
		}
		return DownloadResult{Path: destPath, Filename: finalName, TotalBytes: finalBytes, Queued: false}, nil
	}

	// Non-range HTTP 200 response: stream in 64 KiB chunks.
	activeResp := resp
	resp = nil
	if total < 0 || total > syncCompleteThreshold {
		m.wg.Add(1)
		go func() {
			defer m.wg.Done()
			defer activeResp.Body.Close()
			release, err := acquireLane(m.ctx, m.bulkSem)
			if err != nil {
				_ = f.Close()
				_ = os.Remove(partPath)
				return
			}
			defer release()
			if _, err := m.streamBodyToFile(m.ctx, activeResp.Body, f); err != nil {
				_ = f.Close()
				_ = os.Remove(partPath)
				return
			}
			_ = m.finalizeFile(f, partPath, destPath)
		}()
		return DownloadResult{Path: destPath, Filename: finalName, TotalBytes: total, Queued: true}, nil
	}
	defer activeResp.Body.Close()
	release, err := acquireLane(ctx, m.laneForSize(total))
	if err != nil {
		_ = f.Close()
		_ = os.Remove(partPath)
		return DownloadResult{}, err
	}
	defer release()
	written, err := m.streamBodyToFile(ctx, activeResp.Body, f)
	if err != nil {
		_ = f.Close()
		_ = os.Remove(partPath)
		return DownloadResult{}, err
	}
	if err := m.finalizeFile(f, partPath, destPath); err != nil {
		return DownloadResult{}, err
	}
	return DownloadResult{Path: destPath, Filename: finalName, TotalBytes: written, Queued: false}, nil
}
