package runtimeipc

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSocketDirStaysWithinUnixLimit(t *testing.T) {
	deep := filepath.Join(t.TempDir(), strings.Repeat("segment-", 14))
	sock, err := TerminalSocket(deep, "thread-1", "term-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(sock) > maxUnixSocketPathBytes {
		t.Fatalf("socket path exceeds %d bytes: %d (%s)", maxUnixSocketPathBytes, len(sock), sock)
	}
	ln, err := ListenUnix(sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	defer os.Remove(sock)
	info, err := os.Stat(sock)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 socket mode, got %o", info.Mode().Perm())
	}
}

func TestPostUnixWithRetrySurvivesRestart(t *testing.T) {
	base := t.TempDir()
	sock, err := InternalHTTPSocket(base)
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(sock)

	started := make(chan struct{})
	go func() {
		time.Sleep(180 * time.Millisecond)
		ln, listenErr := ListenUnix(sock)
		if listenErr != nil {
			return
		}
		mux := http.NewServeMux()
		mux.HandleFunc("POST /internal/mcp/v1/call", func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer tok-123" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"ok":true}`))
		})
		srv := &http.Server{Handler: mux}
		close(started)
		_ = srv.Serve(ln)
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	resp, err := PostUnixWithRetry(ctx, sock, "/internal/mcp/v1/call", "tok-123", nil, []byte(`{}`), 3*time.Second)
	if err != nil {
		t.Fatalf("expected retry across restart to succeed: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 || strings.TrimSpace(string(body)) != `{"ok":true}` {
		t.Fatalf("unexpected response %d: %s", resp.StatusCode, string(body))
	}
	<-started
}

func TestPostUnixWithRetryLargeResponseBody(t *testing.T) {
	base := t.TempDir()
	sock, err := InternalHTTPSocket(base)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := ListenUnix(sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	defer os.Remove(sock)

	payload := strings.Repeat("0123456789abcdef", 16*1024) // 256 KB
	mux := http.NewServeMux()
	mux.HandleFunc("POST /internal/mcp/v1/call", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, payload)
	})
	srv := &http.Server{Handler: mux}
	defer srv.Close()
	go func() { _ = srv.Serve(ln) }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	resp, err := PostUnixWithRetry(ctx, sock, "/internal/mcp/v1/call", "tok-big", nil, []byte(`{}`), 3*time.Second)
	if err != nil {
		t.Fatalf("PostUnixWithRetry failed: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("reading 256KB body failed: %v", err)
	}
	if len(body) != len(payload) {
		t.Fatalf("expected %d bytes, got %d", len(payload), len(body))
	}
}
