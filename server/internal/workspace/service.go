package workspace

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"unicode/utf8"
)

type Config struct{ BaseDir string }
type Service struct{ base string }
type Error struct {
	Tag      string
	Category string
	Method   string
	Cwd      string
	Path     string
	Cause    error
	Message  string
}

func (e *Error) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return fmt.Sprintf("%s: %s (%s)", e.Tag, e.Category, e.Method)
}
func (e *Error) Unwrap() error { return e.Cause }
func (e *Error) Wire() map[string]any {
	out := map[string]any{"_tag": e.Tag, "message": e.Error()}
	if e.Cwd != "" {
		out["cwd"] = e.Cwd
	}
	if e.Path != "" {
		out["relativePath"] = e.Path
	}
	switch e.Tag {
	case "VcsUnsupportedOperationError":
		out["operation"] = e.Method
		out["kind"] = "git"
		out["detail"] = e.Error()
	case "GitCommandError":
		out["operation"] = e.Method
		out["command"] = "git"
		out["cwd"] = e.Cwd
		out["detail"] = e.Error()
	case "ProjectReadFileError", "ProjectWriteFileError":
		switch e.Category {
		case "workspace_path_outside_root", "resolved_path_outside_root", "path_not_file", "binary_file", "operation_failed":
			out["failure"] = e.Category
		}
	case "ProjectListEntriesError", "ProjectSearchEntriesError", "ProjectSearchContentsError":
		failure := "directory_list_failed"
		if e.Tag != "ProjectListEntriesError" {
			failure = "search_index_search_failed"
		}
		switch e.Category {
		case "workspace_root_not_found", "workspace_root_not_directory", "workspace_root_stat_failed", "search_index_scan_timed_out":
			failure = e.Category
		}
		out["failure"] = failure
	case "FilesystemBrowseError":
		failure := "read_directory_failed"
		if e.Category == "current_project_required" {
			failure = e.Category
		}
		out["failure"] = failure
	}
	return out
}
func New(c Config) (*Service, error) {
	if c.BaseDir == "" {
		c.BaseDir = "."
	}
	p, e := filepath.Abs(expandHome(c.BaseDir))
	if e != nil {
		return nil, e
	}
	p, e = filepath.EvalSymlinks(p)
	if e != nil {
		return nil, e
	}
	st, e := os.Stat(p)
	if e != nil {
		return nil, e
	}
	if !st.IsDir() {
		return nil, fmt.Errorf("base directory is not a directory")
	}
	return &Service{base: p}, nil
}

var methods = []string{"projects.listEntries", "projects.searchEntries", "projects.searchContents", "projects.listIgnoredFiles", "projects.readFile", "projects.writeFile", "projects.moveFile", "projects.deleteFile", "filesystem.browse", "filesystem.getMetadata", "vcs.init", "vcs.refreshStatus", "vcs.refreshBranch", "vcs.listRefs", "vcs.createRef", "vcs.switchRef", "vcs.createWorktree", "vcs.removeWorktree", "vcs.pull", "review.getBranchCommits", "review.getDiffPreview", "review.getDiffFileContents", "git.runStackedAction", "git.resolvePullRequest", "git.preparePullRequestThread"}

func Methods() []string { return append([]string(nil), methods...) }
func HasMethod(m string) bool {
	if isGitMethod(m) {
		return true
	}
	for _, x := range methods {
		if x == m {
			return true
		}
	}
	return false
}
func (s *Service) Methods() []string          { return Methods() }
func (s *Service) HasMethod(m string) bool    { return HasMethod(m) }
func str(p map[string]any, k string) string   { v, _ := p[k].(string); return v }
func boolean(p map[string]any, k string) bool { v, _ := p[k].(bool); return v }
func integer(p map[string]any, k string, def int) int {
	switch v := p[k].(type) {
	case int:
		return v
	case float64:
		if v == float64(int(v)) {
			return int(v)
		}
	}
	return def
}
func expandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if h, e := os.UserHomeDir(); e == nil {
			if p == "~" {
				return h
			}
			return filepath.Join(h, strings.TrimPrefix(p, "~/"))
		}
	}
	return p
}
func (s *Service) cwd(p map[string]any) (string, error) {
	v := str(p, "cwd")
	if strings.TrimSpace(v) == "" {
		return "", fmt.Errorf("cwd is required")
	}
	v = expandHome(v)
	if !filepath.IsAbs(v) {
		v = filepath.Join(s.base, v)
	}
	v, e := filepath.EvalSymlinks(v)
	if e != nil {
		return "", e
	}
	st, e := os.Stat(v)
	if e != nil {
		return "", e
	}
	if !st.IsDir() {
		return "", fmt.Errorf("cwd is not a directory")
	}
	return v, nil
}
func relative(root, path string, allowRoot bool) (string, error) {
	if strings.ContainsRune(path, 0) {
		return "", fmt.Errorf("invalid path")
	}
	if filepath.IsAbs(path) {
		var e error
		path, e = filepath.Rel(root, path)
		if e != nil {
			return "", e
		}
	}
	path = filepath.Clean(path)
	if !filepath.IsLocal(path) || (!allowRoot && path == ".") {
		return "", fmt.Errorf("workspace_path_outside_root")
	}
	return path, nil
}
func scoped(root *os.Root, path string) (string, error) {
	candidate := filepath.Join(root.Name(), path)
	suffix := []string{}
	for {
		real, err := filepath.EvalSymlinks(candidate)
		if err == nil {
			for i := len(suffix) - 1; i >= 0; i-- {
				real = filepath.Join(real, suffix[i])
			}
			return relative(root.Name(), real, true)
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(candidate)
		if parent == candidate {
			return "", err
		}
		suffix = append(suffix, filepath.Base(candidate))
		candidate = parent
	}
}
func protected(path string) bool {
	for _, part := range strings.Split(filepath.ToSlash(path), "/") {
		if strings.EqualFold(part, ".git") {
			return true
		}
	}
	return false
}
func tagFor(m string) string {
	switch m {
	case "projects.readFile":
		return "ProjectReadFileError"
	case "projects.writeFile", "projects.moveFile", "projects.deleteFile":
		return "ProjectWriteFileError"
	case "projects.searchEntries":
		return "ProjectSearchEntriesError"
	case "projects.searchContents":
		return "ProjectSearchContentsError"
	case "filesystem.browse":
		return "FilesystemBrowseError"
	}
	if strings.HasPrefix(m, "vcs.") || strings.HasPrefix(m, "review.") {
		return "GitCommandError"
	}
	return "ProjectListEntriesError"
}
func (s *Service) Dispatch(ctx context.Context, m string, p map[string]any) (out any, err error) {
	defer func() {
		if err != nil {
			var we *Error
			if !errors.As(err, &we) {
				category := "operation_failed"
				if errors.Is(err, fs.ErrNotExist) {
					category = "workspace_root_not_found"
				}
				if strings.Contains(err.Error(), "outside_root") || strings.Contains(err.Error(), "path escapes from parent") {
					category = "resolved_path_outside_root"
				}
				err = &Error{Tag: tagFor(m), Category: category, Method: m, Cwd: str(p, "cwd"), Path: str(p, "relativePath"), Cause: err}
			}
		}
	}()
	if isGitMethod(m) || m == "projects.listIgnoredFiles" {
		return nil, disabledGit(m, p)
	}
	if !HasMethod(m) {
		return nil, &Error{Tag: "UnsupportedMethodError", Category: "unsupported_method", Method: m}
	}
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	if m == "filesystem.getMetadata" {
		return s.metadata(p)
	}
	browseWithoutCwd := m == "filesystem.browse" && str(p, "cwd") == ""
	if browseWithoutCwd {
		target := expandHome(str(p, "partialPath"))
		if !filepath.IsAbs(target) {
			return nil, &Error{Tag: "FilesystemBrowseError", Category: "current_project_required", Method: m}
		}
		copyPayload := make(map[string]any, len(p)+1)
		for k, v := range p {
			copyPayload[k] = v
		}
		copyPayload["cwd"] = string(filepath.Separator)
		p = copyPayload
	}
	cwd, e := s.cwd(p)
	if e != nil {
		return nil, e
	}
	root, e := os.OpenRoot(cwd)
	if e != nil {
		return nil, e
	}
	defer root.Close()
	switch m {
	case "projects.readFile":
		return readFile(root, cwd, p)
	case "projects.writeFile":
		path, e := relative(cwd, str(p, "relativePath"), false)
		if e != nil {
			return nil, e
		}
		if protected(path) || filepath.IsAbs(str(p, "relativePath")) {
			return nil, fmt.Errorf("workspace_path_outside_root")
		}
		contents, ok := p["contents"].(string)
		if !ok {
			return nil, fmt.Errorf("contents is required")
		}
		requestedPath := path
		path, e = scoped(root, path)
		if e != nil {
			return nil, e
		}
		if protected(path) {
			return nil, fmt.Errorf("workspace_path_outside_root")
		}
		if e = root.MkdirAll(filepath.Dir(path), 0755); e != nil {
			return nil, e
		}
		f, e := root.OpenFile(path, os.O_WRONLY|os.O_CREATE|syscall.O_NONBLOCK, 0644)
		if e != nil {
			return nil, e
		}
		defer f.Close()
		st, e := f.Stat()
		if e != nil {
			return nil, e
		}
		if !st.Mode().IsRegular() {
			return nil, fmt.Errorf("path_not_file")
		}
		if e = f.Truncate(0); e != nil {
			return nil, e
		}
		if _, e = f.WriteString(contents); e != nil {
			return nil, e
		}
		return map[string]any{"relativePath": filepath.ToSlash(requestedPath)}, nil
	case "projects.moveFile":
		old, e := relative(cwd, str(p, "relativePath"), false)
		if e != nil {
			return nil, e
		}
		next, e := relative(cwd, str(p, "newRelativePath"), false)
		if e != nil {
			return nil, e
		}
		if protected(old) || protected(next) {
			return nil, fmt.Errorf("workspace_path_outside_root")
		}
		if _, e = root.Lstat(next); !errors.Is(e, fs.ErrNotExist) {
			return nil, fmt.Errorf("destination exists or is inaccessible")
		}
		if e = root.Rename(old, next); e != nil {
			return nil, e
		}
		return map[string]any{"relativePath": filepath.ToSlash(next)}, nil
	case "projects.deleteFile":
		path, e := relative(cwd, str(p, "relativePath"), false)
		if e != nil {
			return nil, e
		}
		if protected(path) {
			return nil, fmt.Errorf("workspace_path_outside_root")
		}
		if boolean(p, "recursive") {
			e = root.RemoveAll(path)
		} else {
			e = root.Remove(path)
		}
		return nil, e
	case "projects.listEntries":
		return list(root, cwd, str(p, "directoryPath"))
	case "projects.searchEntries":
		return s.searchEntries(ctx, root, p)
	case "projects.searchContents":
		return s.searchContents(ctx, root, p)
	case "filesystem.browse":
		return browse(root, cwd, p, browseWithoutCwd)
	}
	return nil, fmt.Errorf("unsupported method")
}

const maxRead = 1024 * 1024

func readFile(root *os.Root, cwd string, p map[string]any) (any, error) {
	path, e := relative(cwd, str(p, "relativePath"), false)
	if e != nil {
		return nil, e
	}
	path, e = scoped(root, path)
	if e != nil {
		return nil, e
	}
	f, e := root.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if errors.Is(e, fs.ErrNotExist) && boolean(p, "allowMissing") {
		return map[string]any{"relativePath": str(p, "relativePath"), "contents": "", "byteLength": 0, "truncated": false, "exists": false}, nil
	}
	if e != nil {
		return nil, e
	}
	defer f.Close()
	st, e := f.Stat()
	if e != nil {
		return nil, e
	}
	if !st.Mode().IsRegular() {
		return nil, &Error{Tag: "ProjectReadFileError", Category: "path_not_file", Method: "read", Cwd: cwd, Path: path}
	}
	b, e := io.ReadAll(io.LimitReader(f, maxRead+1))
	if e != nil {
		return nil, e
	}
	truncated := len(b) > maxRead
	if truncated {
		b = b[:maxRead]
		end := len(b)
		for end > 0 && !utf8.RuneStart(b[end-1]) {
			end--
		}
		if end > 0 && !utf8.FullRune(b[end-1:]) {
			b = b[:end-1]
		}
	}
	if strings.IndexByte(string(b), 0) >= 0 {
		return nil, &Error{Tag: "ProjectReadFileError", Category: "binary_file", Method: "read", Cwd: cwd, Path: path}
	}
	return map[string]any{"relativePath": str(p, "relativePath"), "contents": strings.ToValidUTF8(string(b), "�"), "byteLength": st.Size(), "truncated": truncated, "exists": true}, nil
}
func list(root *os.Root, cwd, dir string) (any, error) {
	path, e := relative(cwd, dir, true)
	if e != nil {
		return nil, e
	}
	requestedPath := path
	path, e = scoped(root, path)
	if e != nil {
		return nil, e
	}
	f, e := root.Open(path)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	entries, e := f.ReadDir(-1)
	if e != nil {
		return nil, e
	}
	out := make([]map[string]any, 0, len(entries))
	for _, d := range entries {
		if d.Name() == ".git" {
			continue
		}
		p, e := scoped(root, filepath.Join(path, d.Name()))
		if e != nil {
			continue
		}
		st, e := root.Stat(p)
		if e != nil {
			continue
		}
		kind := "file"
		if st.IsDir() {
			kind = "directory"
		} else if !st.Mode().IsRegular() {
			continue
		}
		out = append(out, map[string]any{"path": filepath.ToSlash(filepath.Join(requestedPath, d.Name())), "kind": kind})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i]["kind"] != out[j]["kind"] {
			return out[i]["kind"] == "directory"
		}
		return out[i]["path"].(string) < out[j]["path"].(string)
	})
	return map[string]any{"entries": out, "truncated": false}, nil
}
func browse(root *os.Root, cwd string, p map[string]any, withoutCwd bool) (any, error) {
	partial := str(p, "partialPath")
	path := expandHome(partial)
	if filepath.IsAbs(path) {
		if real, err := filepath.EvalSymlinks(path); err == nil {
			path = real
		} else if parent, err := filepath.EvalSymlinks(filepath.Dir(path)); err == nil {
			path = filepath.Join(parent, filepath.Base(path))
		}
	}
	rel, e := relative(cwd, path, true)
	if e != nil {
		return nil, e
	}
	parent := rel
	prefix := ""
	completeName := rel != "." && partial != "~" && !strings.HasSuffix(partial, "/") && !strings.HasSuffix(partial, `\`)
	// Without a project root, keep an existing absolute target as the listing boundary.
	if withoutCwd {
		st, err := root.Stat(rel)
		completeName = err != nil || !st.IsDir()
	}
	if completeName {
		parent = filepath.Dir(rel)
		prefix = filepath.Base(rel)
		if !withoutCwd {
			prefix = strings.ToLower(prefix)
		}
	}
	v, e := list(root, cwd, parent)
	if e != nil {
		return nil, e
	}
	out := []map[string]any{}
	for _, x := range v.(map[string]any)["entries"].([]map[string]any) {
		full := x["path"].(string)
		name := filepath.Base(full)
		if !withoutCwd {
			name = strings.ToLower(name)
		}
		if x["kind"] == "directory" && strings.HasPrefix(name, prefix) {
			out = append(out, map[string]any{"name": filepath.Base(full), "fullPath": filepath.Join(cwd, full)})
		}
	}
	return map[string]any{"parentPath": filepath.Join(cwd, parent), "entries": out}, nil
}
func (s *Service) metadata(p map[string]any) (any, error) {
	paths, ok := p["paths"].([]any)
	if !ok {
		if v, ok := p["paths"].([]string); ok {
			for _, x := range v {
				paths = append(paths, x)
			}
		}
	}
	if len(paths) < 1 || len(paths) > 64 {
		return nil, fmt.Errorf("paths must contain 1 to 64 entries")
	}
	out := make([]any, 0, len(paths))
	for _, v := range paths {
		path, ok := v.(string)
		if !ok || !filepath.IsAbs(expandHome(path)) {
			out = append(out, nil)
			continue
		}
		st, e := os.Stat(expandHome(path))
		if e != nil {
			out = append(out, nil)
			continue
		}
		kind := "other"
		x := map[string]any{}
		if st.IsDir() {
			kind = "directory"
		} else if st.Mode().IsRegular() {
			kind = "file"
			x["byteLength"] = st.Size()
			if mt := mime.TypeByExtension(filepath.Ext(path)); mt != "" {
				x["mimeType"] = mt
			}
		}
		x["kind"] = kind
		out = append(out, x)
	}
	return map[string]any{"entries": out}, nil
}
