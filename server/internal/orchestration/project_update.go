package orchestration

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

func applyProjectUpdate(p, cmd Object) error {
	stamp := Now()
	for _, key := range []string{"pinned", "archived"} {
		value, present := cmd[key]
		if !present {
			continue
		}
		enabled, ok := value.(bool)
		if !ok {
			return fmt.Errorf("%s must be a boolean", key)
		}
		if !enabled {
			p[key+"At"] = nil
		} else if p[key+"At"] == nil {
			p[key+"At"] = stamp
		}
	}
	if icon := cmd["faviconPath"]; icon != nil && !filepath.IsLocal(Text(icon)) {
		return errors.New("faviconPath must be relative to the project folder")
	}
	copyFields(p, cmd, "title", "workspaceRoot", "defaultModelSelection", "defaultThreadEnvMode", "scripts", "faviconPath", "projectIcon", "autoPull")
	p["updatedAt"] = stamp
	return updateTrackedFolders(p, cmd)
}

func updateTrackedFolders(p, cmd Object) error {
	for _, key := range []string{"trackedFolders", "trackFolders", "untrackFolders"} {
		if value, present := cmd[key]; present {
			if _, ok := value.([]any); !ok {
				return fmt.Errorf("%s must be an array", key)
			}
		}
	}
	if cmd["trackedFolders"] == nil && cmd["trackFolders"] == nil && cmd["untrackFolders"] == nil {
		return nil
	}
	remove := map[string]bool{}
	for _, raw := range Arr(cmd["untrackFolders"]) {
		if !filepath.IsAbs(Text(raw)) {
			return errors.New("untracked folder path must be absolute")
		}
		remove[filepath.Clean(Text(raw))] = true
	}
	known, kept := map[string]bool{}, map[string]bool{}
	folders := []any{}
	for _, raw := range Arr(p["trackedFolders"]) {
		folder := Obj(raw)
		path := filepath.Clean(Text(folder["path"]))
		known[path] = true
		if folder["discovered"] == true || (cmd["trackedFolders"] == nil && !remove[path]) {
			folders = append(folders, folder)
			kept[path] = true
		}
	}
	for _, key := range []string{"trackedFolders", "trackFolders"} {
		for _, raw := range Arr(cmd[key]) {
			folder := Obj(raw)
			path := filepath.Clean(Text(folder["path"]))
			name := strings.TrimSpace(Text(folder["name"]))
			if !filepath.IsAbs(path) || name == "" || utf8.RuneCountInString(name) > 128 {
				return errors.New("tracked folders require an absolute path and a name of 1–128 characters")
			}
			if kept[path] || (key == "trackedFolders" && remove[path]) {
				continue
			}
			if rel, err := filepath.Rel(path, Text(p["workspaceRoot"])); err == nil && filepath.IsLocal(rel) {
				return errors.New("cannot track the project folder or its ancestors")
			}
			if !known[path] {
				if info, err := os.Stat(path); err != nil || !info.IsDir() {
					return fmt.Errorf("tracked folder %q is not a directory", path)
				}
			}
			folders = append(folders, Object{"path": path, "name": name})
			kept[path] = true
		}
	}
	if len(folders) > 128 {
		return errors.New("a project can track at most 128 folders")
	}
	p["trackedFolders"] = folders
	return nil
}
