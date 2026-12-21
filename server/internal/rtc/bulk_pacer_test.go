package rtc

import (
	"context"
	"net/http"
	"testing"
	"testing/synctest"
	"time"
)

func TestBulkPacer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newBulkPacer()
		check := func(ms int) {
			t.Helper()
			if got := p.spacing(time.Now()); got != time.Duration(ms)*time.Millisecond {
				t.Fatalf("spacing %v, want %dms", got, ms)
			}
		}
		p.sample(0)
		check(0)
		p.interactive()
		check(32)
		p.sample(256 << 10)
		time.Sleep(time.Second)
		p.sample(128 << 10)
		time.Sleep(time.Second)
		check(64)
		p.sample(64 << 10)
		time.Sleep(250 * time.Millisecond)
		check(32)
		time.Sleep(time.Second)
		check(0)
		p.sample(256 << 10)
		time.Sleep(3 * time.Second)
		check(0)
	})
}

func TestBulkPacerStream(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &peer{ctx: t.Context(), pacer: newBulkPacer(), service: &Service{snapshots: http.NewServeMux()}}
		p.writeFrame = func(context.Context, []byte, bool) bool { return true }
		makeStream := func(path string, headers map[string]string) *stream {
			s, ok := p.newStream(request{ID: 1, Method: "GET", Path: path, Size: new(int64), Headers: headers})
			if !ok {
				t.Fatal("invalid stream")
			}
			s.responded = true
			return s
		}
		p.pacer.pause(true)
		snapshot := makeStream("/api/orchestration/shell", map[string]string{"x-t3-orchestration-protocol": "2"})
		defer snapshot.cancel()
		if _, err := snapshot.Write([]byte("{}")); err != nil {
			t.Fatal(err)
		}
		asset := makeStream("/api/assets/a.b/file", nil)
		defer asset.cancel()
		result := make(chan error, 1)
		go func() { _, err := asset.Write(make([]byte, 2*chunk)); result <- err }()
		synctest.Wait()
		creditUsed := func() int {
			asset.mu.Lock()
			defer asset.mu.Unlock()
			return asset.outstanding
		}
		if creditUsed() != 0 {
			t.Fatal("paused download consumed credit")
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
		defer cancel()
		if err := p.pacer.wait(ctx); err != context.DeadlineExceeded {
			t.Fatal(err)
		}
		p.pacer.interactive()
		p.pacer.pause(false)
		for range 6 {
			time.Sleep(10 * time.Millisecond)
			p.pacer.interactive()
		}
		synctest.Wait()
		if outstanding := creditUsed(); outstanding != chunk {
			t.Fatalf("got %d bytes, want one chunk", outstanding)
		}
		if err := <-result; err != nil || asset.outstanding != 2*chunk {
			t.Fatalf("download did not finish: %v", err)
		}
		p.pacer.pause(true)
		go func() { _, err := asset.Write([]byte("x")); result <- err }()
		synctest.Wait()
		asset.cancel()
		if err := <-result; err != context.Canceled {
			t.Fatal(err)
		}
	})
}

func TestInteractiveDownloadCredit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &peer{ctx: t.Context(), pacer: newBulkPacer()}
		p.writeFrame = func(context.Context, []byte, bool) bool { return true }
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		s := &stream{ctx: ctx, peer: p, pacer: p.pacer, responded: true, wake: make(chan struct{}, 1)}
		done := make(chan error, 1)
		check := func(want int) {
			t.Helper()
			synctest.Wait()
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.outstanding != want {
				t.Fatalf("outstanding %d, want %d", s.outstanding, want)
			}
		}
		p.pacer.interactive()
		go func() { _, err := s.Write(make([]byte, 20*chunk)); done <- err }()
		time.Sleep(180 * time.Millisecond)
		check(3 * chunk)
		p.pacer.interactive()
		s.ack(chunk)
		time.Sleep(150 * time.Millisecond)
		check(3 * chunk)
		time.Sleep(1600 * time.Millisecond)
		s.ack(chunk)
		check(window)
		p.pacer.interactive()
		s.ack(chunk)
		time.Sleep(100 * time.Millisecond)
		check(window - chunk)
		cancel()
		if err := <-done; err != context.Canceled {
			t.Fatal(err)
		}
	})
}
