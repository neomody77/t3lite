//go:build darwin || linux

package supervisor

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func stateOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func stateFixture(t *testing.T) (string, *State, Version) {
	t.Helper()
	base := t.TempDir()
	stateOK(t, os.Mkdir(filepath.Join(base, "userdata"), 0700))
	version := func(name string) Version {
		path := filepath.Join(base, name)
		stateOK(t, os.WriteFile(path, []byte(name), 0700))
		v, err := Inspect(path)
		stateOK(t, err)
		return v
	}
	s, err := OpenState(base, version("old"))
	stateOK(t, err)
	return base, s, version("new")
}

func assertStateFile(t *testing.T, path, want string) {
	t.Helper()
	b, err := os.ReadFile(path)
	stateOK(t, err)
	if string(b) != want {
		t.Fatalf("%s: got %q, want %q", path, b, want)
	}
}

func TestStateRecovery(t *testing.T) {
	for _, phase := range []string{"pending", "trial", "rollback", "committed"} {
		t.Run(phase, func(t *testing.T) {
			base, s, next := stateFixture(t)
			old := s.Active()
			files := []string{"go-state.sqlite", "go-state.sqlite-wal", "go-state.sqlite-shm", "statev2.sqlite", "statev2.sqlite-wal", "statev2.sqlite-shm"}
			write := func(name, text string) { stateOK(t, os.WriteFile(filepath.Join(s.data, name), []byte(text), 0600)) }
			stateOK(t, s.Begin(next))
			if s.Commit() == nil || s.Begin(next) == nil {
				t.Fatal("accepted premature commit or nested update")
			}
			for _, name := range files {
				write(name, "stopped-"+name)
			}
			if phase != "pending" {
				stateOK(t, s.Snapshot())
				for _, name := range files {
					write(name, "trial-"+name)
				}
				write("statev2.sqlite-journal", "trial")
				if s.Snapshot() == nil {
					t.Fatal("overwrote trial snapshot")
				}
			}
			write("attachment", "keep")
			want, prefix := old, "stopped-"
			switch phase {
			case "rollback":
				stateOK(t, s.Rollback())
			case "committed":
				stale := *s
				stateOK(t, s.Commit())
				stateOK(t, s.Rollback())
				if stale.Rollback() == nil {
					t.Fatal("stale handle accepted rollback")
				}
				want, prefix = next, "trial-"
			}
			reopened, err := OpenState(base, old)
			stateOK(t, err)
			if reopened.Active() != want {
				t.Fatalf("unexpected active version %v", reopened.Active())
			}
			for _, name := range files {
				assertStateFile(t, filepath.Join(s.data, name), prefix+name)
			}
			assertStateFile(t, filepath.Join(s.data, "attachment"), "keep")
			if phase != "committed" {
				if _, err := os.Stat(filepath.Join(s.data, "statev2.sqlite-journal")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("unexpected journal: %v", err)
				}
			}
			write(files[0], "after restart")
			_, err = OpenState(base, old)
			stateOK(t, err)
			assertStateFile(t, filepath.Join(s.data, files[0]), "after restart")
		})
	}
}

func TestStateEmptySnapshot(t *testing.T) {
	base, s, next := stateFixture(t)
	stateOK(t, s.Begin(next))
	stateOK(t, s.Snapshot())
	path := filepath.Join(s.data, "go-state.sqlite-wal")
	stateOK(t, os.WriteFile(path, []byte("new"), 0600))
	_, err := OpenState(base, s.Active())
	stateOK(t, err)
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("trial WAL survived: %v", err)
	}
}

func TestStateInterruptedRestore(t *testing.T) {
	base, s, next := stateFixture(t)
	path := filepath.Join(s.data, "statev2.sqlite")
	stateOK(t, os.WriteFile(path, []byte("original"), 0600))
	stateOK(t, s.Begin(next))
	stateOK(t, s.Snapshot())
	stateOK(t, os.WriteFile(path, []byte("trial"), 0600))
	backup := filepath.Join(s.snapshotDir(), "statev2.sqlite")
	stateOK(t, os.WriteFile(backup, []byte("corrupt"), 0600))
	if _, err := OpenState(base, s.Active()); err == nil {
		t.Fatal("accepted corrupt backup")
	}
	assertStateFile(t, path, "trial")
	stateOK(t, os.WriteFile(backup, []byte("original"), 0600))
	_, err := OpenState(base, s.Active())
	stateOK(t, err)
	assertStateFile(t, path, "original")
}

func TestStateExecutableDrift(t *testing.T) {
	base, s, next := stateFixture(t)
	link := filepath.Join(base, "link")
	stateOK(t, os.Symlink(next.Path, link))
	plain := filepath.Join(base, "plain")
	stateOK(t, os.WriteFile(plain, nil, 0600))
	for _, path := range []string{"relative", link, plain, base} {
		if _, err := Inspect(path); err == nil {
			t.Fatalf("accepted %s", path)
		}
	}
	bad := next
	bad.SHA256 = s.Active().SHA256
	if s.Begin(bad) == nil {
		t.Fatal("accepted wrong hash")
	}
	stateOK(t, s.Begin(next))
	stateOK(t, os.WriteFile(next.Path, []byte("changed"), 0700))
	if s.Snapshot() == nil {
		t.Fatal("accepted drift before trial")
	}
	stateOK(t, s.Rollback())
	stateOK(t, os.WriteFile(next.Path, []byte("new"), 0700))
	stateOK(t, s.Begin(next))
	stateOK(t, s.Snapshot())
	stateOK(t, os.WriteFile(next.Path, []byte("changed"), 0700))
	if s.Commit() == nil {
		t.Fatal("committed changed executable")
	}
	stateOK(t, s.Rollback())
	stateOK(t, os.WriteFile(s.Active().Path, []byte("changed"), 0700))
	if _, err := OpenState(base, s.Active()); err == nil {
		t.Fatal("booted changed active executable")
	}
}

func TestStateSpaceBeforeShutdown(t *testing.T) {
	_, s, next := stateFixture(t)
	stateOK(t, s.checkCapacity(1<<20, true))
	path := filepath.Join(s.data, "statev2.sqlite-wal")
	stateOK(t, os.WriteFile(path, []byte("wal"), 0600))
	if s.checkCapacity(1<<20, true) == nil {
		t.Fatal("ignored WAL size")
	}
	stateOK(t, os.Remove(path))
	stateOK(t, os.Symlink(next.Path, path))
	if s.Begin(next) == nil {
		t.Fatal("accepted symlink in SQLite files")
	}
	stateOK(t, os.Remove(path))
	stateOK(t, s.Begin(next))
}

func TestStorageCompatibility(t *testing.T) {
	for _, tc := range []struct {
		name         string
		active, next uint64
		shared       bool
	}{
		{"legacy", 0, 0, false}, {"first upgrade", 0, 1, false}, {"downgrade", 1, 0, false}, {"migration", 1, 2, false}, {"compatible", 2, 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, s, next := stateFixture(t)
			old := s.Active()
			stateOK(t, os.WriteFile(filepath.Join(s.data, "go-state.sqlite"), []byte("data"), 0600))
			stateOK(t, s.begin(next, tc.active, tc.next))
			if (s.record.SharedStorage != 0) != tc.shared {
				t.Fatal("wrong storage mode")
			}
			if (s.checkCapacity(1<<20, s.record.SharedStorage == 0) == nil) != tc.shared {
				t.Fatal("wrong snapshot space requirement")
			}
			if tc.shared && s.Snapshot() == nil {
				t.Fatal("unexpected snapshot")
			}
			if !tc.shared && s.Commit() == nil {
				t.Fatal("unsafe commit")
			}
			reopened, err := OpenState(base, next)
			stateOK(t, err)
			if reopened.Active() != old || reopened.record.Pending != nil || reopened.record.SharedStorage != 0 {
				t.Fatal("pending trial survived restart")
			}
			assertStateFile(t, filepath.Join(s.data, "go-state.sqlite"), "data")
			if tc.shared {
				stateOK(t, reopened.begin(next, tc.active, tc.next))
				stateOK(t, reopened.Commit())
				committed, err := OpenState(base, old)
				stateOK(t, err)
				if committed.Active() != next || committed.record.SharedStorage != 0 {
					t.Fatal("lost committed trial")
				}
			}
		})
	}
}

func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	oldStderr := os.Stderr
	r, w, err := os.Pipe()
	stateOK(t, err)
	os.Stderr = w
	defer func() {
		os.Stderr = oldStderr
	}()
	fn()
	stateOK(t, w.Close())
	out, err := io.ReadAll(r)
	stateOK(t, err)
	stateOK(t, r.Close())
	return string(out)
}

// Guard #4: when state.json pins an active binary that differs from initial,
// OpenState must preserve the pinned worker and emit a warning naming both.
func TestOpenStateWarnsOnPinnedBinaryMismatch(t *testing.T) {
	base, s, next := stateFixture(t)
	pinned := s.Active()

	var reopened *State
	var err error
	warn := captureStderr(t, func() {
		reopened, err = OpenState(base, next)
	})
	stateOK(t, err)
	if reopened.Active() != pinned {
		t.Fatalf("expected pinned binary %v to remain active, got %v", pinned, reopened.Active())
	}
	for _, want := range []string{"warning", pinned.Path, pinned.SHA256, next.Path, next.SHA256} {
		if !strings.Contains(warn, want) {
			t.Fatalf("expected stderr warning to contain %q, got %q", want, warn)
		}
	}

	quiet := captureStderr(t, func() {
		reopened, err = OpenState(base, pinned)
	})
	stateOK(t, err)
	if quiet != "" {
		t.Fatalf("expected no warning when binary matches, got %q", quiet)
	}
}
