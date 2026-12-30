//go:build darwin || linux

package supervisor

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

var sqliteFiles = [...]string{
	"go-state.sqlite", "go-state.sqlite-wal", "go-state.sqlite-shm", "go-state.sqlite-journal",
	"statev2.sqlite", "statev2.sqlite-wal", "statev2.sqlite-shm", "statev2.sqlite-journal",
}

func (s *State) snapshotDir() string { return filepath.Join(s.root, "snapshot") }

func checkDirectory(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("expected directory at %s", path)
	}
	return nil
}

func syncDirectory(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func (s *State) checkSpace(snapshot bool) error {
	if err := checkDirectory(s.data); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var fs syscall.Statfs_t
	if err := syscall.Statfs(s.root, &fs); err != nil {
		return err
	}
	return s.checkCapacity(uint64(fs.Bavail)*uint64(fs.Bsize), snapshot)
}

func (s *State) checkCapacity(available uint64, snapshot bool) error {
	// Allow for metadata, block rounding and a second atomic state write.
	var required uint64 = 1 << 20
	for _, name := range sqliteFiles {
		path := filepath.Join(s.data, name)
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("expected regular SQLite file at %s", path)
		}
		if snapshot {
			required += uint64(info.Size())
		}
		if required > available {
			return fmt.Errorf("insufficient space for SQLite update: need at least %d bytes, have %d", required, available)
		}
	}
	if required > available {
		return syscall.ENOSPC
	}
	return nil
}

// Snapshot runs once after the old worker exits. The state record publishes the
// manifest only after every file and its directory entry are durable.
func (s *State) Snapshot() error {
	if err := s.current(); err != nil {
		return err
	}
	if s.record.Pending == nil || s.record.Snapshot != nil || s.record.SharedStorage != 0 {
		return errors.New("expected a pending update without a snapshot")
	}
	if err := s.Active().verify(); err != nil {
		return err
	}
	if err := s.checkSpace(true); err != nil {
		return err
	}
	if err := os.Mkdir(s.snapshotDir(), 0700); err != nil {
		return err
	}
	record := s.record
	record.Snapshot = make(map[string]string)
	for _, name := range sqliteFiles {
		path := filepath.Join(s.data, name)
		f, err := os.Open(path)
		if errors.Is(err, os.ErrNotExist) {
			record.Snapshot[name] = ""
			continue
		}
		if err != nil {
			return err
		}
		h := sha256.New()
		err = replaceFile(filepath.Join(s.snapshotDir(), name), io.TeeReader(f, h), "")
		f.Close()
		if err != nil {
			return err
		}
		record.Snapshot[name] = fmt.Sprintf("%x", h.Sum(nil))
	}
	if err := syncDirectory(s.snapshotDir()); err != nil {
		return err
	}
	if err := syncDirectory(s.root); err != nil {
		return err
	}
	if err := record.Pending.verify(); err != nil {
		return err
	}
	return s.save(record)
}

func (s *State) restore() error {
	if err := checkDirectory(s.snapshotDir()); err != nil {
		return err
	}
	if err := os.MkdirAll(s.data, 0700); err != nil {
		return err
	}
	if err := checkDirectory(s.data); err != nil {
		return err
	}
	for _, name := range sqliteFiles {
		digest, ok := s.record.Snapshot[name]
		if !ok {
			return fmt.Errorf("incomplete SQLite snapshot manifest: %s", name)
		}
		path := filepath.Join(s.data, name)
		if digest == "" {
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			continue
		}
		f, err := os.Open(filepath.Join(s.snapshotDir(), name))
		if err != nil {
			return err
		}
		err = replaceFile(path, f, digest)
		f.Close()
		if err != nil {
			return err
		}
	}
	return syncDirectory(s.data)
}

// Callers sync the containing directory after publishing the whole group.
func replaceFile(path string, src io.Reader, expected string) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".supervisor-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	h := sha256.New()
	if expected != "" {
		src = io.TeeReader(src, h)
	}
	_, err = io.Copy(f, src)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if expected != "" && fmt.Sprintf("%x", h.Sum(nil)) != expected {
		return fmt.Errorf("SQLite snapshot checksum mismatch for %s", path)
	}
	return os.Rename(f.Name(), path)
}
