package connview

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestRegistry(t *testing.T) {
	var calls atomic.Int32
	e := Track("private-endpoint", func() string {
		// Sampling must not hold the registry lock.
		Track("ws", nil).Close()
		calls.Add(1)
		return "private-path"
	})
	defer e.Close()
	e.AddRead(-1)
	e.AddWritten(0)
	if calls.Load() != 0 {
		t.Fatal("eager sample")
	}
	row := snapshot()[0]
	if calls.Load() != 1 || row.Path != "unknown" || row.Transport != "unknown" || row.ReadBytes != 0 || row.WrittenBytes != 0 || len(row.ID) != 12 {
		t.Fatalf("unexpected row %+v", row)
	}
	e.Close()
	if len(snapshot()) != 0 {
		t.Fatal("closed connection retained")
	}
	for _, name := range []string{"ws", "tailcat_ws", "tailcat_bridge", "rtc_rpc_8890", "rtc_assets_8888"} {
		e := Track(name, nil)
		for _, path := range []string{"unknown", "direct", "peer_relay", "paused", "negotiating", "disconnected", "sensitive"} {
			e.SetPath(path)
			if path == "sensitive" {
				path = "unknown"
			}
			if row := snapshot()[0]; row.Transport != name || row.Path != path {
				t.Fatalf("unexpected row %+v", row)
			}
		}
		e.Close()
	}
}

func TestConcurrentSnapshots(t *testing.T) {
	e := Track("ws", nil)
	defer e.Close()
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 100 {
				e.AddRead(1)
				e.AddWritten(3)
				e.SetPath("direct")
				Track("ws", nil).Close()
				snapshot()
			}
		})
	}
	wg.Wait()
	if row := snapshot()[0]; row.ReadBytes != 400 || row.WrittenBytes != 1200 {
		t.Fatal(row)
	}
}

func TestPrivateSocketsAndWorkerReplacement(t *testing.T) {
	base := filepath.Join(t.TempDir(), strings.Repeat("a", 110))
	if err := os.Mkdir(base, 0700); err != nil {
		t.Fatal(err)
	}
	query := func(n int, missing ...string) {
		t.Helper()
		r, err := Query(base)
		if err != nil || len(r.Processes) != n || !slices.Equal(r.Unavailable, missing) {
			t.Fatalf("report %+v, err %v", r, err)
		}
	}
	query(0, Master, Worker, Standalone)
	old := Start(base, Worker)
	defer old()
	query(1, Master)
	p, err := prefix(base, false)
	if err != nil {
		t.Fatal(err)
	}
	paths, _ := filepath.Glob(p + "*.sock")
	if err := os.Chmod(paths[0], 0666); err != nil {
		t.Fatal(err)
	}
	query(0, Master, Worker, Standalone)
	if err := os.Chmod(paths[0], 0600); err != nil {
		t.Fatal(err)
	}
	stop := Start(base, Master)
	defer stop()
	fresh := Start(base, Worker)
	defer fresh()
	query(3)
	old()
	query(2)
	fresh()
	query(1, Worker)
	stop()
	query(0, Master, Worker, Standalone)
}
