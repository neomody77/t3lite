package system

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// ScratchDir is reserved for ephemeral files owned by this Go system service.
func (s *Service) ScratchDir() string {
	return filepath.Join(s.config.BaseDir, "scratch", "server-go", "system")
}
func (s *Service) databaseStorage(ctx context.Context) (any, error) {
	path := filepath.Join(s.config.BaseDir, "userdata", "go-state.sqlite")
	if _, e := os.Stat(path); errors.Is(e, os.ErrNotExist) {
		return nil, nil
	} else if e != nil {
		return nil, e
	}
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro"}
	db, e := sql.Open("sqlite", u.String())
	if e != nil {
		return nil, e
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	values := make([]int64, 4)
	for i, q := range []string{"page_count", "page_size", "freelist_count", "auto_vacuum"} {
		if e = db.QueryRowContext(ctx, "PRAGMA "+q).Scan(&values[i]); e != nil {
			return nil, e
		}
	}
	quoted := "'" + strings.ReplaceAll(path, "'", "'\\''") + "'"
	return Object{"databaseBytes": values[0] * values[1], "reclaimableBytes": values[2] * values[1], "incrementalVacuumEnabled": values[3] == 2, "compactCommand": "sqlite3 " + quoted + " 'VACUUM;'", "canReclaim": s.config.ReclaimDatabase != nil}, nil
}

func (s *Service) cleanup(ctx context.Context) (Object, error) {
	s.cleanupMu.Lock()
	defer s.cleanupMu.Unlock()
	started := now()
	entries := []any{}
	counts := Object{"removed": 0, "kept": 0, "failed": 0}
	bytesFreed := int64(0)
	report := func() Object {
		return Object{"trigger": "manual", "startedAt": started, "finishedAt": now(), "entries": entries, "counts": counts, "omittedCount": 0, "bytesFreed": bytesFreed}
	}
	add := func(kind, outcome, reason, path string, bytes, files any) {
		counts[outcome] = int(number(counts[outcome])) + 1
		entries = append(entries, Object{"kind": kind, "outcome": outcome, "reason": reason, "path": path, "projectPath": nil, "threadId": nil, "threadTitle": nil, "bytes": bytes, "files": files})
	}
	base, e := os.OpenRoot(s.config.BaseDir)
	if e != nil {
		return nil, e
	}
	defer base.Close()
	for _, path := range []string{"scratch", "scratch/server-go", "scratch/server-go/system"} {
		info, e := base.Lstat(path)
		if errors.Is(e, os.ErrNotExist) {
			r := report()
			s.publishCleanup(r)
			return r, nil
		}
		if e != nil {
			return nil, e
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("cleanup refuses non-directory or symlink %s", path)
		}
	}
	root, e := base.OpenRoot("scratch/server-go/system")
	if e != nil {
		return nil, e
	}
	defer root.Close()
	settings := obj(s.config.Settings.Get()["storageCleanup"])
	for _, category := range []struct{ kind, key string }{{"logs", "logsAfterDays"}, {"browser-artifacts", "browserArtifactsAfterDays"}} {
		if e := ctx.Err(); e != nil {
			return nil, e
		}
		dir := category.kind
		info, e := root.Lstat(dir)
		if errors.Is(e, os.ErrNotExist) {
			continue
		}
		if e != nil {
			add(dir, "failed", e.Error(), filepath.Join(s.ScratchDir(), dir), nil, nil)
			continue
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			add(dir, "kept", "Only regular scratch directories owned by this server can be cleaned.", filepath.Join(s.ScratchDir(), dir), nil, nil)
			continue
		}
		days := number(settings[category.key])
		retentionEnabled := settings[category.key] != nil && days > 0
		child, e := root.OpenRoot(dir)
		if e != nil {
			add(dir, "failed", e.Error(), filepath.Join(s.ScratchDir(), dir), nil, nil)
			continue
		}
		walkErr := fs.WalkDir(child.FS(), ".", func(path string, d fs.DirEntry, walkErr error) error {
			if e := ctx.Err(); e != nil {
				return e
			}
			if path == "." {
				return walkErr
			}
			full := filepath.Join(s.ScratchDir(), dir, path)
			if walkErr != nil {
				add(dir, "failed", walkErr.Error(), full, nil, nil)
				return nil
			}
			if d.IsDir() {
				return nil
			}
			i, e := d.Info()
			if e != nil {
				add(dir, "failed", e.Error(), full, nil, nil)
				return nil
			}
			if !i.Mode().IsRegular() {
				add(dir, "kept", "Symlinks and special files are never followed or removed.", full, nil, nil)
				return nil
			}
			if !retentionEnabled {
				add(dir, "kept", "Retention is disabled for this scratch category.", full, i.Size(), 1)
				return nil
			}
			if i.ModTime().After(time.Now().Add(-time.Duration(days * 24 * float64(time.Hour)))) {
				add(dir, "kept", "Within the configured retention period.", full, i.Size(), 1)
				return nil
			}
			if e := child.Remove(path); e != nil {
				add(dir, "failed", e.Error(), full, i.Size(), 1)
			} else {
				bytesFreed += i.Size()
				add(dir, "removed", "Expired server-owned scratch file.", full, i.Size(), 1)
			}
			return nil
		})
		child.Close()
		if walkErr != nil {
			return nil, walkErr
		}
	}
	r := report()
	s.publishCleanup(r)
	return r, nil
}
