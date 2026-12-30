package runtimeipc

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const maxUnixSocketPathBytes = 96

func ShortHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
}

func SocketDir(baseDir string) (string, error) {
	abs, err := filepath.Abs(baseDir)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(abs, "rt")
	probe := filepath.Join(dir, "t", "0123456789abcdef.sock")
	if len(probe) > maxUnixSocketPathBytes {
		dir = filepath.Join(os.TempDir(), "t3l-"+ShortHash(abs))
		probe = filepath.Join(dir, "t", "0123456789abcdef.sock")
	}
	if len(probe) > maxUnixSocketPathBytes {
		dir = filepath.Join("/tmp", "t3l-"+strconv.Itoa(os.Getuid())+"-"+ShortHash(abs))
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	_ = os.Chmod(dir, 0o700)
	return dir, nil
}

func InternalHTTPSocket(baseDir string) (string, error) {
	dir, err := SocketDir(baseDir)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "internal-http.sock"), nil
}

func RunSocketDir(baseDir string) (string, error) {
	dir, err := SocketDir(baseDir)
	if err != nil {
		return "", err
	}
	sub := filepath.Join(dir, "r")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		return "", err
	}
	_ = os.Chmod(sub, 0o700)
	return sub, nil
}

func RunSocket(baseDir, runID string) (string, error) {
	dir, err := RunSocketDir(baseDir)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, ShortHash(runID)+".sock"), nil
}

func TerminalSocketDir(baseDir string) (string, error) {
	dir, err := SocketDir(baseDir)
	if err != nil {
		return "", err
	}
	sub := filepath.Join(dir, "t")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		return "", err
	}
	_ = os.Chmod(sub, 0o700)
	return sub, nil
}

func TerminalSocket(baseDir, threadID, terminalID string) (string, error) {
	dir, err := TerminalSocketDir(baseDir)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, ShortHash(threadID+"\x00"+terminalID)+".sock"), nil
}

func ListenUnix(sockPath string) (net.Listener, error) {
	parent := filepath.Dir(sockPath)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return nil, err
	}
	_ = os.Chmod(parent, 0o700)
	if err := os.Remove(sockPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(sockPath, 0o600); err != nil {
		_ = ln.Close()
		_ = os.Remove(sockPath)
		return nil, err
	}
	return ln, nil
}

func NewUnixHTTPClient(sockPath string, timeout time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: 2 * time.Second}
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			DisableKeepAlives: true,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, "unix", sockPath)
			},
		},
	}
}

func isTransientUnixError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ENOENT) ||
		errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.ENOTCONN) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "connection refused") ||
		strings.Contains(msg, "no such file or directory") ||
		strings.Contains(msg, "broken pipe") ||
		strings.Contains(msg, "connection reset by peer") ||
		strings.Contains(msg, "eof")
}

type cancelOnCloseBody struct {
	io.ReadCloser
	once   sync.Once
	cancel context.CancelFunc
}

func (b *cancelOnCloseBody) Close() error {
	err := b.ReadCloser.Close()
	b.once.Do(b.cancel)
	return err
}

func PostUnixWithRetry(ctx context.Context, sockPath, httpPath, bearerToken string, extraHeaders map[string]string, payload []byte, totalTimeout time.Duration) (*http.Response, error) {
	if totalTimeout <= 0 {
		totalTimeout = 6 * time.Second
	}
	retryCtx, cancel := context.WithTimeout(ctx, totalTimeout)
	client := NewUnixHTTPClient(sockPath, totalTimeout)
	targetURL := "http://unix" + httpPath
	for {
		req, err := http.NewRequestWithContext(retryCtx, http.MethodPost, targetURL, bytes.NewReader(payload))
		if err != nil {
			cancel()
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		if bearerToken != "" {
			req.Header.Set("Authorization", "Bearer "+bearerToken)
		}
		for k, v := range extraHeaders {
			if v != "" {
				req.Header.Set(k, v)
			}
		}
		resp, err := client.Do(req)
		if err == nil {
			resp.Body = &cancelOnCloseBody{ReadCloser: resp.Body, cancel: cancel}
			return resp, nil
		}
		if ctx.Err() != nil || retryCtx.Err() != nil || !isTransientUnixError(err) {
			cancel()
			return nil, err
		}
		timer := time.NewTimer(50 * time.Millisecond)
		select {
		case <-retryCtx.Done():
			timer.Stop()
			cancel()
			return nil, err
		case <-timer.C:
		}
	}
}
