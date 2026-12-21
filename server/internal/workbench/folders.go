package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/tailscale/hujson"
	"t3lite.local/server/internal/store"
)

func readJSON(path string, out any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	data, err = hujson.Standardize(data)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}
func boundedName(name string) string {
	r := []rune(name)
	if len(r) > 128 {
		r = r[:128]
	}
	return strings.TrimSpace(string(r))
}
func folderState(path string) string {
	if repository(path) {
		return "git"
	}
	if exists(path) {
		return "plain"
	}
	return "missing"
}
func childNames(path string) []string {
	entries, err := os.ReadDir(path)
	if err != nil {
		return nil
	}
	out := []string{}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), ".") && e.Name() != "node_modules" {
			out = append(out, e.Name())
		}
	}
	return out
}
func submodulePaths(root string) map[string]bool {
	data, _ := os.ReadFile(filepath.Join(root, ".gitmodules"))
	out := map[string]bool{}
	for _, line := range strings.Split(string(data), "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok && strings.TrimSpace(key) == "path" {
			value = strings.ReplaceAll(strings.TrimSpace(value), "\"", "")
			value = strings.TrimRight(strings.ReplaceAll(value, "\\", "/"), "/")
			out[filepath.Clean(filepath.FromSlash(value))] = true
		}
	}
	return out
}
func (s *Service) scan(ctx context.Context, input string, limit int) (Object, error) {
	root := s.path(strings.TrimSpace(input))
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, folderError("scan", fmt.Sprintf("Could not read %s.", root), err)
	}
	candidates := []Object{}
	var codeFile any
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".code-workspace") {
			var doc struct {
				Folders []struct {
					Path string `json:"path"`
					Name string `json:"name"`
				} `json:"folders"`
			}
			if readJSON(filepath.Join(root, entry.Name()), &doc) == nil {
				codeFile = filepath.Join(root, entry.Name())
				for _, f := range doc.Folders {
					if strings.TrimSpace(f.Path) == "" {
						continue
					}
					path := f.Path
					if !filepath.IsAbs(path) {
						path = filepath.Join(root, path)
					}
					name := boundedName(f.Name)
					if name == "" {
						name = boundedName(filepath.Base(path))
					}
					candidates = append(candidates, Object{"path": filepath.Clean(path), "name": name, "source": "code-workspace"})
				}
			}
			break
		}
	}
	for _, name := range childNames(root) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		path := filepath.Join(root, name)
		if ownHistory(path) {
			candidates = append(candidates, Object{"path": path, "name": boundedName(name), "source": "child"})
			continue
		}
		if repository(path) {
			continue
		}
		for _, nested := range childNames(path) {
			nestedPath := filepath.Join(path, nested)
			if ownHistory(nestedPath) {
				candidates = append(candidates, Object{"path": nestedPath, "name": boundedName(nested), "source": "child"})
			}
		}
	}
	seen := map[string]bool{}
	subs := submodulePaths(root)
	realRoot := canonical(root)
	folders := []any{}
	for _, f := range candidates {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		path := text(f["path"])
		real := canonical(path)
		if seen[real] || within(realRoot, real) {
			continue
		}
		seen[real] = true
		rel, _ := filepath.Rel(root, path)
		if subs[rel] || !exists(path) {
			continue
		}
		f["isGitRepository"] = repository(path)
		folders = append(folders, f)
		if limit > 0 && len(folders) >= limit {
			break
		}
	}
	return Object{"workspaceRoot": root, "isGitRepository": repository(root), "codeWorkspaceFile": codeFile, "folders": folders}, nil
}
func (s *Service) projectFolders(ctx context.Context, project Object) []Object {
	root := s.path(text(project["workspaceRoot"]))
	realRoot := canonical(root)
	var cfg struct {
		IgnoreRepositories []string `json:"ignoreRepositories"`
	}
	_ = readJSON(filepath.Join(root, "t3.json"), &cfg)
	ignored := []string{}
	skipAll := false
	for _, entry := range cfg.IgnoreRepositories {
		path := entry
		if !filepath.IsAbs(path) {
			path = filepath.Join(root, path)
		}
		path = filepath.Clean(path)
		ignored = append(ignored, path)
		if within(root, path) {
			skipAll = true
		}
	}
	discovered := []Object{}
	found := map[string]bool{}
	if !skipAll {
		if result, err := s.scan(ctx, root, 0); err == nil {
			for _, v := range arr(result["folders"]) {
				f := obj(v)
				path := text(f["path"])
				if !ownHistory(path) || canonical(path) == realRoot || !within(canonical(path), realRoot) {
					continue
				}
				ignoredFolder := false
				for _, exclude := range ignored {
					if within(path, exclude) {
						ignoredFolder = true
						break
					}
				}
				if ignoredFolder {
					continue
				}
				found[path] = true
				discovered = append(discovered, Object{"path": path, "name": f["name"], "discovered": true})
			}
		}
	}
	added := []Object{}
	for _, v := range arr(project["trackedFolders"]) {
		f := obj(v)
		if f["discovered"] == true || found[text(f["path"])] {
			continue
		}
		added = append(added, clone(f))
		if len(added) == 128 {
			break
		}
	}
	room := 128 - len(added)
	if len(discovered) > room {
		discovered = discovered[:room]
	}
	return append(discovered, added...)
}
func (s *Service) listFolders(ctx context.Context, id string) (Object, error) {
	p, err := s.getProject(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, folderError("list", fmt.Sprintf("Project %s was not found.", id), err)
		}
		return nil, folderError("list", "Failed to read project.", err)
	}
	folders := []any{}
	for _, f := range s.projectFolders(ctx, p) {
		f["state"] = folderState(text(f["path"]))
		folders = append(folders, f)
	}
	return Object{"folders": folders}, nil
}
func (s *Service) findTaskFolder(ctx context.Context, path string) (Object, error) {
	if !filepath.IsAbs(path) {
		return nil, nil
	}
	var result Object
	target := filepath.Clean(path)
	real := canonical(target)
	err := s.cfg.Engine.Store.View(ctx, func(tx *store.Tx) error {
		rows, err := tx.List("taskFolder")
		if err != nil {
			return err
		}
		sort.Slice(rows, func(i, j int) bool { return len(text(rows[i]["root"])) > len(text(rows[j]["root"])) })
		for _, row := range rows {
			root := text(row["root"])
			if within(target, root) || within(real, canonical(root)) {
				result = row
				break
			}
		}
		return nil
	})
	if err != nil {
		return nil, taskError("read", "Could not read task folders.", err)
	}
	return result, nil
}

// RegisterTaskFolder stores an existing folder layout without creating checkouts.
func (s *Service) RegisterTaskFolder(ctx context.Context, folder Object) error {
	for _, key := range []string{"root", "projectRoot", "anchor", "projectPath"} {
		if !filepath.IsAbs(text(folder[key])) {
			return taskError("read", "Task folder paths must be absolute.", nil)
		}
	}
	if !within(canonical(text(folder["projectPath"])), canonical(text(folder["root"]))) {
		return taskError("read", "Project path lies outside the task folder.", nil)
	}
	_, err := s.cfg.Engine.Store.Update(ctx, "", nil, func(tx *store.Tx) (any, error) { return nil, tx.Put("taskFolder", text(folder["root"]), folder) })
	if err != nil {
		return taskError("read", "Could not save task folder.", err)
	}
	return nil
}
