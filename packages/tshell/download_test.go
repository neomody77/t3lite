package tshell

import (
	"bytes"
	"context"
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestDownloadManagerRangeChunkingRetryAndDeduplication(t *testing.T) {
	payload := bytes.Repeat([]byte("t3lite-video-chunk-"), (3*1024*1024)/len("t3lite-video-chunk-"))
	wantHash := sha256.Sum256(payload)
	var rangeReqs atomic.Int32
	var injectedFail atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rng := r.Header.Get("Range")
		if rng != "" {
			rangeReqs.Add(1)
			if strings.HasPrefix(rng, "bytes=524288-") && injectedFail.CompareAndSwap(false, true) {
				http.Error(w, "transient error", http.StatusBadGateway)
				return
			}
		}
		w.Header().Set("Content-Disposition", `attachment; filename="demo.mp4"`)
		http.ServeContent(w, r, "demo.mp4", time.Unix(1700000000, 0), bytes.NewReader(payload))
	}))
	defer srv.Close()

	dir := t.TempDir()
	var mu sync.Mutex
	var notified []string
	dm := NewDownloadManager(dir, nil, func(p string) {
		mu.Lock()
		notified = append(notified, p)
		mu.Unlock()
	})
	defer dm.Close()

	first, err := dm.StartDownload(t.Context(), DownloadOptions{URL: srv.URL + "/video"})
	if err != nil {
		t.Fatalf("first StartDownload: %v", err)
	}
	if first.Queued || first.Filename != "demo.mp4" {
		t.Fatalf("unexpected first result: %+v", first)
	}
	got, err := os.ReadFile(first.Path)
	if err != nil {
		t.Fatal(err)
	}
	if sha256.Sum256(got) != wantHash {
		t.Fatalf("downloaded bytes mismatch: len=%d want=%d", len(got), len(payload))
	}
	if !injectedFail.Load() {
		t.Fatal("expected injected transient range failure to be hit")
	}
	if rangeReqs.Load() < 7 {
		t.Fatalf("expected chunked range requests + retry, got %d", rangeReqs.Load())
	}

	second, err := dm.StartDownload(t.Context(), DownloadOptions{URL: srv.URL + "/video", Filename: "demo.mp4"})
	if err != nil {
		t.Fatalf("second StartDownload: %v", err)
	}
	if second.Filename != "demo (1).mp4" {
		t.Fatalf("expected deduplicated filename demo (1).mp4, got %q", second.Filename)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tshell.part") {
			t.Fatalf("leftover temp file: %s", e.Name())
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(notified) != 2 || notified[0] != filepath.Join(dir, "demo.mp4") || notified[1] != filepath.Join(dir, "demo (1).mp4") {
		t.Fatalf("unexpected finished notifications: %v", notified)
	}
}

func TestDownloadManagerFastLaneBypassesSlowBulkQueue(t *testing.T) {
	smallPayload := bytes.Repeat([]byte("fast-"), 13000) // ~65 KB
	largePayload := bytes.Repeat([]byte("slow-"), 600000) // ~3 MB

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/small":
			http.ServeContent(w, r, "small.txt", time.Unix(1700000000, 0), bytes.NewReader(smallPayload))
		case "/large":
			http.ServeContent(w, r, "large.mp4", time.Unix(1700000000, 0), bytes.NewReader(largePayload))
		}
	}))
	defer srv.Close()

	dm := NewDownloadManager(t.TempDir(), nil, func(string) {})
	defer dm.Close()

	// Occupy the single-slot bulk lane.
	dm.bulkSem <- struct{}{}
	bulkReleased := false
	defer func() {
		if !bulkReleased {
			<-dm.bulkSem
		}
	}()

	bulkDone := make(chan error, 1)
	go func() {
		_, err := dm.StartDownload(t.Context(), DownloadOptions{URL: srv.URL + "/large"})
		bulkDone <- err
	}()

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	smallRes, err := dm.StartDownload(ctx, DownloadOptions{URL: srv.URL + "/small"})
	if err != nil {
		t.Fatalf("small fast-lane download blocked by bulk queue: %v", err)
	}
	if smallRes.TotalBytes != int64(len(smallPayload)) {
		t.Fatalf("small bytes = %d, want %d", smallRes.TotalBytes, len(smallPayload))
	}

	<-dm.bulkSem
	bulkReleased = true
	if err := <-bulkDone; err != nil {
		t.Fatalf("bulk download after release: %v", err)
	}
}
