package checkpoint

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

const scratchName = "t3lite-checkpoint-tmp"

type scratch struct {
	path  string
	lease *os.File
}

func lockContext(ctx context.Context, file *os.File) error {
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		e := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if e == nil {
			return nil
		}
		if !errors.Is(e, syscall.EWOULDBLOCK) && !errors.Is(e, syscall.EAGAIN) {
			return e
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}
func acquireScratch(ctx context.Context, common string) (*scratch, error) {
	root := filepath.Join(common, scratchName)
	if e := os.MkdirAll(root, 0700); e != nil {
		return nil, e
	}
	gate, e := os.OpenFile(filepath.Join(root, ".gate"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if e != nil {
		return nil, e
	}
	defer gate.Close()
	if e = lockContext(ctx, gate); e != nil {
		return nil, e
	}
	defer syscall.Flock(int(gate.Fd()), syscall.LOCK_UN)
	entries, e := os.ReadDir(root)
	if e != nil {
		return nil, e
	}
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "capture-") {
			continue
		}
		path := filepath.Join(root, entry.Name())
		lease, e := os.OpenFile(filepath.Join(path, "lease"), os.O_RDWR|syscall.O_NOFOLLOW, 0)
		if errors.Is(e, os.ErrNotExist) {
			if e = os.RemoveAll(path); e != nil {
				return nil, e
			}
			continue
		}
		if e != nil {
			return nil, e
		}
		e = syscall.Flock(int(lease.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if errors.Is(e, syscall.EWOULDBLOCK) || errors.Is(e, syscall.EAGAIN) {
			lease.Close()
			continue
		}
		if e != nil {
			lease.Close()
			return nil, e
		}
		removeErr := os.RemoveAll(path)
		lease.Close()
		if removeErr != nil {
			return nil, removeErr
		}
	}
	path, e := os.MkdirTemp(root, "capture-")
	if e != nil {
		return nil, e
	}
	lease, e := os.OpenFile(filepath.Join(path, "lease"), os.O_CREATE|os.O_EXCL|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if e != nil {
		os.RemoveAll(path)
		return nil, e
	}
	if e = syscall.Flock(int(lease.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); e != nil {
		lease.Close()
		os.RemoveAll(path)
		return nil, e
	}
	return &scratch{path: path, lease: lease}, nil
}
func (s *scratch) Close() error {
	e := os.RemoveAll(s.path)
	closeErr := s.lease.Close()
	if e != nil {
		return e
	}
	return closeErr
}

// Cleanup removes only inactive captures in this repository's dedicated scratch directory.
func (m *Manager) Cleanup(ctx context.Context, cwd string) error {
	cwd, e := m.cwd(cwd)
	if e != nil {
		return e
	}
	repo, e := discover(ctx, cwd)
	if e != nil {
		return e
	}
	s, e := acquireScratch(ctx, repo.common)
	if e != nil {
		return errAt("CheckpointStorageError", "cleanup_failed", "cleanup", cwd, e)
	}
	return s.Close()
}

var fanout = regexp.MustCompile(`^[0-9a-f]{2}$`)
var looseName = regexp.MustCompile(`^(?:[0-9a-f]{38}|[0-9a-f]{62})$`)
var packName = regexp.MustCompile(`^pack-(?:[0-9a-f]{40}|[0-9a-f]{64})\.(?:pack|idx|rev)$`)

func publishObjects(source, destination string) error {
	entries, e := os.ReadDir(source)
	if e != nil {
		return e
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !fanout.MatchString(name) && name != "pack" {
			continue
		}
		srcDir := filepath.Join(source, name)
		dstDir := filepath.Join(destination, name)
		if e = os.MkdirAll(dstDir, 0755); e != nil {
			return e
		}
		files, e := os.ReadDir(srcDir)
		if e != nil {
			return e
		}
		if name == "pack" {
			for _, suffix := range []string{".pack", ".idx", ".rev"} {
				for _, file := range files {
					if !packName.MatchString(file.Name()) || !strings.HasSuffix(file.Name(), suffix) {
						continue
					}
					if suffix != ".pack" {
						base := strings.TrimSuffix(file.Name(), suffix)
						if _, e = os.Stat(filepath.Join(srcDir, base+".pack")); e != nil {
							return fmt.Errorf("checkpoint pack missing data")
						}
					}
					if e = publishObject(filepath.Join(srcDir, file.Name()), filepath.Join(dstDir, file.Name())); e != nil {
						return e
					}
				}
			}
		} else {
			for _, file := range files {
				if !looseName.MatchString(file.Name()) {
					continue
				}
				if e = publishObject(filepath.Join(srcDir, file.Name()), filepath.Join(dstDir, file.Name())); e != nil {
					return e
				}
			}
		}
		if e = syncDirectory(dstDir); e != nil {
			return e
		}
	}
	return syncDirectory(destination)
}
func publishObject(source, destination string) error {
	st, e := os.Lstat(source)
	if e != nil {
		return e
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("checkpoint object is not a regular file")
	}
	f, e := os.Open(source)
	if e != nil {
		return e
	}
	e = f.Sync()
	closeErr := f.Close()
	if e != nil {
		return e
	}
	if closeErr != nil {
		return closeErr
	}
	if e = os.Link(source, destination); e != nil && !errors.Is(e, os.ErrExist) {
		return e
	}
	return nil
}
func syncDirectory(path string) error {
	f, e := os.Open(path)
	if e != nil {
		return e
	}
	defer f.Close()
	return f.Sync()
}
