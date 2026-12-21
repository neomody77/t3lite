package host

import (
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
)

func TestPersistentIdentityConcurrentPublication(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	states := make(chan *State, 8)
	errs := make(chan error, 8)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			state, err := LoadState(dir)
			if err != nil {
				errs <- err
			} else {
				states <- state
			}
		})
	}
	wg.Wait()
	close(states)
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	var first *State
	for state := range states {
		if first == nil {
			first = state
		}
		if !first.Key.Equal(state.Key) || !first.PresharedKey.Equal(state.PresharedKey) {
			t.Fatal("racing starts generated different identities")
		}
	}
	again, err := LoadState(dir)
	if err != nil || !first.Key.Equal(again.Key) || !first.PresharedKey.Equal(again.PresharedKey) {
		t.Fatal("identity was not retained", err)
	}
	if runtime.GOOS != "windows" {
		for path, mode := range map[string]os.FileMode{dir: 0700, filepath.Join(dir, "identity.json"): 0600} {
			info, err := os.Stat(path)
			if err != nil || info.Mode().Perm() != mode {
				t.Fatal("state permissions are not private", err)
			}
		}
	}
	for _, target := range []string{"localhost:1234", "0.0.0.0:1234", "192.0.2.1:1234", "[::]:1234", "127.0.0.1:0", "127.0.0.1:99999"} {
		if ValidateTarget(target) == nil {
			t.Fatalf("accepted non-loopback target %q", target)
		}
	}
	for _, target := range []string{"127.0.0.1:3773", "[::1]:3773", "[::ffff:127.0.0.1]:3773"} {
		if err := ValidateTarget(target); err != nil {
			t.Fatal(err)
		}
	}
	if err = os.WriteFile(filepath.Join(dir, "identity.json"), []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = LoadState(dir); err == nil {
		t.Fatal("corrupt identity was silently regenerated")
	}
}
