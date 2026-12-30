//go:build darwin || linux

package supervisor

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"unicode/utf8"
)

type Version struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

func Inspect(path string) (Version, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || !utf8.ValidString(path) {
		return Version{}, fmt.Errorf("expected a clean absolute executable path: %q", path)
	}
	info, err := os.Lstat(path)
	if err != nil {
		return Version{}, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return Version{}, fmt.Errorf("not a regular executable: %s", path)
	}
	if err := syscall.Access(path, 1); err != nil {
		return Version{}, fmt.Errorf("execute %s: %w", path, err)
	}
	f, err := os.Open(path)
	if err != nil {
		return Version{}, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return Version{}, err
	}
	after, err := os.Lstat(path)
	if err != nil {
		return Version{}, err
	}
	if !os.SameFile(info, after) || info.Size() != after.Size() || info.ModTime() != after.ModTime() || info.Mode() != after.Mode() {
		return Version{}, fmt.Errorf("executable changed during inspection: %s", path)
	}
	return Version{Path: path, SHA256: fmt.Sprintf("%x", h.Sum(nil))}, nil
}

func (v Version) verify() error {
	actual, err := Inspect(v.Path)
	if err != nil {
		return err
	}
	if actual != v {
		return fmt.Errorf("executable SHA256 mismatch: %s", v.Path)
	}
	return nil
}

type versionRecord struct {
	// Older state files only identify a worker; use the launcher for their first control generation.
	VersionedControl bool     `json:"versionedControl,omitempty"`
	Active           Version  `json:"active"`
	Pending          *Version `json:"pending,omitempty"`
	// A pending trial with shared storage can restart the active worker in place.
	SharedStorage uint64 `json:"sharedStorage,omitempty"`
	// A manifest records even absent files.
	Snapshot map[string]string `json:"snapshot"`
}

// State is used serially by the exclusive master. Recovery requires stopped workers.
type State struct {
	root, data string
	record     versionRecord
	published  []byte
	uncertain  bool
}

func OpenState(base string, initial Version) (*State, error) {
	if base == "" {
		return nil, errors.New("missing supervisor base directory")
	}
	base, err := filepath.Abs(base)
	if err != nil {
		return nil, err
	}
	s := &State{root: filepath.Join(base, "supervisor"), data: filepath.Join(base, "userdata")}
	if err := os.MkdirAll(s.root, 0700); err != nil {
		return nil, err
	}
	if err := checkDirectory(s.root); err != nil {
		return nil, err
	}
	if err := syncDirectory(base); err != nil {
		return nil, err
	}
	s.published, err = os.ReadFile(s.path())
	if errors.Is(err, os.ErrNotExist) {
		if err := initial.verify(); err != nil {
			return nil, err
		}
		if err := s.save(versionRecord{Active: initial}); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	} else {
		if err := json.Unmarshal(s.published, &s.record); err != nil {
			return nil, err
		}
		if s.record.SharedStorage != 0 && (s.record.Pending == nil || s.record.Snapshot != nil) {
			return nil, errors.New("invalid shared storage trial")
		}
		if s.record.Pending == nil && s.record.Snapshot != nil {
			return nil, errors.New("snapshot without pending trial")
		}
		if err := s.Active().verify(); err != nil {
			return nil, err
		}
		if err := syncDirectory(s.root); err != nil {
			return nil, err
		}
		if err := s.Rollback(); err != nil {
			return nil, err
		}
		if active := s.Active(); active != initial {
			fmt.Fprintf(os.Stderr, "supervisor: warning: state.json pins active binary %s (sha256=%s), ignoring initial binary %s (sha256=%s)\n", active.Path, active.SHA256, initial.Path, initial.SHA256)
		}
	}
	return s, nil
}

func (s *State) path() string    { return filepath.Join(s.root, "state.json") }
func (s *State) Active() Version { return s.record.Active }

func (s *State) current() error {
	if s.uncertain {
		return errors.New("supervisor state sync failed, reopen before proceeding")
	}
	b, err := os.ReadFile(s.path())
	if err != nil {
		return err
	}
	if !bytes.Equal(b, s.published) {
		return errors.New("supervisor state changed on disk")
	}
	return nil
}

func (s *State) save(record versionRecord) error {
	b, err := json.Marshal(record)
	if err != nil {
		return err
	}
	if err := replaceFile(s.path(), bytes.NewReader(b), ""); err != nil {
		return err
	}
	// Once renamed, a failed directory sync leaves commit durability unknown. Never
	// use the previous in-memory pending record to restore across that boundary.
	s.record, s.published = record, b
	if err := syncDirectory(s.root); err != nil {
		s.uncertain = true
		return err
	}
	if record.Pending == nil {
		_ = os.RemoveAll(s.snapshotDir())
	}
	return nil
}

func (s *State) Begin(next Version) error {
	return s.begin(next, 0, 0)
}

func (s *State) begin(next Version, activeStorage, nextStorage uint64) error {
	if err := s.current(); err != nil {
		return err
	}
	if s.record.Pending != nil || next.Path == s.Active().Path {
		return errors.New("pending trial or identical executable path")
	}
	if err := s.Active().verify(); err != nil {
		return err
	}
	if err := next.verify(); err != nil {
		return err
	}
	if err := os.RemoveAll(s.snapshotDir()); err != nil {
		return err
	}
	if activeStorage != nextStorage {
		nextStorage = 0
	}
	if err := s.checkSpace(nextStorage == 0); err != nil {
		return err
	}
	return s.save(versionRecord{VersionedControl: s.record.VersionedControl, Active: s.Active(), Pending: &next, SharedStorage: nextStorage})
}

func (s *State) Commit() error {
	if err := s.current(); err != nil {
		return err
	}
	if s.record.Pending == nil || (s.record.Snapshot == nil && s.record.SharedStorage == 0) {
		return errors.New("no compatible or snapshotted trial to commit")
	}
	if err := s.record.Pending.verify(); err != nil {
		return err
	}
	return s.save(versionRecord{VersionedControl: true, Active: *s.record.Pending})
}

func (s *State) Rollback() error {
	if err := s.current(); err != nil {
		return err
	}
	if s.record.Pending == nil {
		return nil
	}
	if s.record.Snapshot != nil {
		if err := s.restore(); err != nil {
			return err
		}
	}
	if err := s.Active().verify(); err != nil {
		return err
	}
	return s.save(versionRecord{VersionedControl: s.record.VersionedControl, Active: s.Active()})
}
