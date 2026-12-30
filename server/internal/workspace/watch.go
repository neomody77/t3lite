package workspace

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/fnv"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	watchMaxSubdirectories = 64
	watchMaxEntriesPerDir  = 2000
	watchMaxChangedPaths   = 50
)

var watchPollInterval = 1200 * time.Millisecond

type watchEntrySig struct {
	kind    string
	size    int64
	modNano int64
}

func (s *Service) resolveWatchRoot(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsRune(trimmed, 0) {
		return "", &Error{
			Tag:      "ProjectListEntriesError",
			Category: "workspace_root_not_found",
			Method:   "filesystem.watchDirectory",
			Cwd:      raw,
			Message:  "directory path is required",
		}
	}
	target := expandHome(trimmed)
	if !filepath.IsAbs(target) {
		target = filepath.Join(s.base, target)
	}
	target = filepath.Clean(target)
	if real, err := filepath.EvalSymlinks(target); err == nil {
		target = real
	} else if errors.Is(err, fs.ErrNotExist) {
		return "", &Error{
			Tag:      "ProjectListEntriesError",
			Category: "workspace_root_not_found",
			Method:   "filesystem.watchDirectory",
			Cwd:      target,
			Cause:    err,
		}
	} else {
		return "", &Error{
			Tag:      "ProjectListEntriesError",
			Category: "workspace_root_stat_failed",
			Method:   "filesystem.watchDirectory",
			Cwd:      target,
			Cause:    err,
		}
	}
	st, err := os.Stat(target)
	if err != nil {
		category := "workspace_root_stat_failed"
		if errors.Is(err, fs.ErrNotExist) {
			category = "workspace_root_not_found"
		}
		return "", &Error{
			Tag:      "ProjectListEntriesError",
			Category: category,
			Method:   "filesystem.watchDirectory",
			Cwd:      target,
			Cause:    err,
		}
	}
	if !st.IsDir() {
		return "", &Error{
			Tag:      "ProjectListEntriesError",
			Category: "workspace_root_not_directory",
			Method:   "filesystem.watchDirectory",
			Cwd:      target,
		}
	}
	return target, nil
}

func parseWatchSubdirectories(raw any) []string {
	var items []string
	switch v := raw.(type) {
	case []string:
		items = v
	case []any:
		items = make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				items = append(items, s)
			}
		}
	default:
		return nil
	}
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, entry := range items {
		if len(out) >= watchMaxSubdirectories {
			break
		}
		if strings.ContainsRune(entry, 0) {
			continue
		}
		trimmed := strings.TrimSpace(strings.TrimSuffix(entry, "/"))
		if trimmed == "" || trimmed == "." {
			continue
		}
		if filepath.IsAbs(trimmed) || strings.HasPrefix(trimmed, "/") {
			continue
		}
		cleaned := filepath.ToSlash(filepath.Clean(filepath.FromSlash(trimmed)))
		if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.Contains(cleaned, "/../") {
			continue
		}
		if _, dup := seen[cleaned]; dup {
			continue
		}
		seen[cleaned] = struct{}{}
		out = append(out, cleaned)
	}
	sort.Strings(out)
	return out
}

func scanWatchedDirs(root string, subdirs []string) (map[string]watchEntrySig, string) {
	explicit := make(map[string]struct{}, len(subdirs))
	dirs := make([]string, 0, 1+len(subdirs))
	dirs = append(dirs, "")
	for _, sub := range subdirs {
		explicit[sub] = struct{}{}
		dirs = append(dirs, sub)
	}
	snapshot := make(map[string]watchEntrySig)
	for _, relDir := range dirs {
		absDir := root
		if relDir != "" {
			absDir = filepath.Join(root, filepath.FromSlash(relDir))
		}
		entries, err := os.ReadDir(absDir)
		if err != nil {
			continue
		}
		limit := len(entries)
		if limit > watchMaxEntriesPerDir {
			limit = watchMaxEntriesPerDir
		}
		for i := 0; i < limit; i++ {
			d := entries[i]
			name := d.Name()
			if name == ".git" {
				continue
			}
			relPath := name
			if relDir != "" {
				relPath = relDir + "/" + name
			}
			if name == "node_modules" {
				if _, ok := explicit[relPath]; !ok {
					continue
				}
			}
			st, err := os.Stat(filepath.Join(absDir, name))
			if err != nil {
				continue
			}
			kind := "file"
			if st.IsDir() {
				kind = "directory"
			} else if !st.Mode().IsRegular() {
				continue
			}
			snapshot[relPath] = watchEntrySig{
				kind:    kind,
				size:    st.Size(),
				modNano: st.ModTime().UnixNano(),
			}
		}
	}
	keys := make([]string, 0, len(snapshot))
	for k := range snapshot {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := fnv.New64a()
	for _, k := range keys {
		sig := snapshot[k]
		_, _ = fmt.Fprintf(h, "%s\x00%s\x00%d\x00%d\n", k, sig.kind, sig.size, sig.modNano)
	}
	return snapshot, hex.EncodeToString(h.Sum(nil))
}

func diffWatchSnapshots(prev, next map[string]watchEntrySig) []string {
	changed := make([]string, 0)
	for k, v := range next {
		if old, ok := prev[k]; !ok || old != v {
			changed = append(changed, k)
		}
	}
	for k := range prev {
		if _, ok := next[k]; !ok {
			changed = append(changed, k)
		}
	}
	sort.Strings(changed)
	if len(changed) > watchMaxChangedPaths {
		changed = changed[:watchMaxChangedPaths]
	}
	return changed
}

func (s *Service) WatchDirectory(ctx context.Context, p map[string]any, send func(any) error) error {
	root, err := s.resolveWatchRoot(str(p, "path"))
	if err != nil {
		return err
	}
	subdirs := parseWatchSubdirectories(p["subdirectories"])
	prevSnap, prevRev := scanWatchedDirs(root, subdirs)
	if err := send(map[string]any{
		"path":         root,
		"revision":     prevRev,
		"changedPaths": []string{},
		"timestamp":    time.Now().UTC().Format(time.RFC3339Nano),
	}); err != nil {
		return err
	}
	ticker := time.NewTicker(watchPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			nextSnap, nextRev := scanWatchedDirs(root, subdirs)
			if nextRev == prevRev {
				continue
			}
			changed := diffWatchSnapshots(prevSnap, nextSnap)
			prevSnap, prevRev = nextSnap, nextRev
			if err := send(map[string]any{
				"path":         root,
				"revision":     nextRev,
				"changedPaths": changed,
				"timestamp":    time.Now().UTC().Format(time.RFC3339Nano),
			}); err != nil {
				return err
			}
		}
	}
}
