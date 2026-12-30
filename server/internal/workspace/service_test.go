package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fixture(t *testing.T) (*Service, string) {
	t.Helper()
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	cwd := t.TempDir()
	s, e := New(Config{BaseDir: cwd})
	if e != nil {
		t.Fatal(e)
	}
	return s, cwd
}
func call(t *testing.T, s *Service, cwd, method string, p map[string]any) map[string]any {
	t.Helper()
	if p == nil {
		p = map[string]any{}
	}
	p["cwd"] = cwd
	v, e := s.Dispatch(context.Background(), method, p)
	if e != nil {
		t.Fatalf("%s: %v", method, e)
	}
	if v == nil {
		return nil
	}
	return v.(map[string]any)
}
func TestFileOperationsAndBoundaries(t *testing.T) {
	s, cwd := fixture(t)
	call(t, s, cwd, "projects.writeFile", map[string]any{"relativePath": "nested/中文.txt", "contents": "😀中文 alpha\nalpha beta\n"})
	v := call(t, s, cwd, "projects.readFile", map[string]any{"relativePath": "nested/中文.txt"})
	if v["contents"] != "😀中文 alpha\nalpha beta\n" || v["exists"] != true {
		t.Fatalf("unexpected read: %#v", v)
	}
	missing := call(t, s, cwd, "projects.readFile", map[string]any{"relativePath": "absent", "allowMissing": true})
	if missing["exists"] != false {
		t.Fatal(missing)
	}
	outside := t.TempDir()
	if e := os.WriteFile(filepath.Join(outside, "secret"), []byte("untouched"), 0600); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink(outside, filepath.Join(cwd, "escape")); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink(filepath.Join(cwd, "nested"), filepath.Join(cwd, "inside")); e != nil {
		t.Fatal(e)
	}
	call(t, s, cwd, "projects.readFile", map[string]any{"relativePath": "inside/中文.txt"})
	outsideFile := filepath.Join(outside, "secret")
	realCwd, e := filepath.EvalSymlinks(cwd)
	if e != nil {
		t.Fatal(e)
	}
	realOutsideFile, e := filepath.EvalSymlinks(outsideFile)
	if e != nil {
		t.Fatal(e)
	}
	relOutside, e := filepath.Rel(realCwd, realOutsideFile)
	if e != nil {
		t.Fatal(e)
	}
	for _, path := range []string{relOutside, outsideFile, "escape/secret"} {
		read := call(t, s, cwd, "projects.readFile", map[string]any{"relativePath": path})
		if read["contents"] != "untouched" {
			t.Fatalf("unexpected outside read for %s: %#v", path, read)
		}
	}
	for _, path := range []string{relOutside, outsideFile, "escape/secret"} {
		call(t, s, cwd, "projects.writeFile", map[string]any{"relativePath": path, "contents": "updated:" + path})
		got, e := os.ReadFile(outsideFile)
		if e != nil || string(got) != "updated:"+path {
			t.Fatalf("outside write failed for %s: %q %v", path, got, e)
		}
	}
	cwdEntries := call(t, s, cwd, "projects.listEntries", map[string]any{"directoryPath": ""})
	foundEscape := false
	for _, entry := range cwdEntries["entries"].([]map[string]any) {
		if entry["path"] == "escape" && entry["kind"] == "directory" {
			foundEscape = true
		}
	}
	if !foundEscape {
		t.Fatalf("expected symlink escape directory in listEntries: %#v", cwdEntries)
	}
	outsideEntries := call(t, s, cwd, "projects.listEntries", map[string]any{"directoryPath": outside})
	if len(outsideEntries["entries"].([]map[string]any)) != 1 {
		t.Fatalf("expected outside listEntries to succeed: %#v", outsideEntries)
	}
	if e := os.MkdirAll(filepath.Join(cwd, ".git"), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(filepath.Join(cwd, ".git/config"), []byte("[core]\n"), 0600); e != nil {
		t.Fatal(e)
	}
	for _, tc := range []struct {
		method string
		params map[string]any
	}{
		{"projects.writeFile", map[string]any{"cwd": cwd, "relativePath": ".git/config", "contents": "bad"}},
		{"projects.moveFile", map[string]any{"cwd": cwd, "relativePath": ".git/config", "newRelativePath": "nested/gitcfg"}},
		{"projects.deleteFile", map[string]any{"cwd": cwd, "relativePath": ".git/config"}},
	} {
		if _, e := s.Dispatch(context.Background(), tc.method, tc.params); e == nil {
			t.Fatalf("%s unexpectedly allowed .git/config", tc.method)
		}
	}
	call(t, s, cwd, "projects.moveFile", map[string]any{"relativePath": "nested/中文.txt", "newRelativePath": "nested/moved.txt"})
	call(t, s, cwd, "projects.deleteFile", map[string]any{"relativePath": "nested/moved.txt"})
	if _, e = os.Stat(filepath.Join(cwd, "nested/moved.txt")); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("file not deleted")
	}
}
func TestContentSearchUTF16AndLimits(t *testing.T) {
	s, cwd := fixture(t)
	call(t, s, cwd, "projects.writeFile", map[string]any{"relativePath": "sample.txt", "contents": "😀中文 alpha\nALPHA beta\nalphabet\n"})
	p := map[string]any{"query": "alpha", "limit": 1, "caseSensitive": false, "wholeWord": true, "useRegex": false}
	v := call(t, s, cwd, "projects.searchContents", p)
	matches := v["matches"].([]map[string]any)
	if len(matches) != 1 || v["truncated"] != true {
		t.Fatal(v)
	}
	ranges := matches[0]["matchRanges"].([]map[string]any)
	if ranges[0]["start"] != 5 || ranges[0]["end"] != 10 {
		t.Fatalf("expected UTF-16 ranges, got %#v", ranges)
	}
	fallback := call(t, s, cwd, "projects.searchContents", map[string]any{"query": "[", "limit": 10, "useRegex": true})
	if fallback["regexFallbackError"] == nil {
		t.Fatal("missing regex fallback")
	}
	entries := call(t, s, cwd, "projects.searchEntries", map[string]any{"query": "sample", "limit": 1})
	if len(entries["entries"].([]map[string]any)) != 1 {
		t.Fatal(entries)
	}
}
func TestRootCwdStillSupportsFileReads(t *testing.T) {
	s, cwd := fixture(t)
	call(t, s, cwd, "projects.writeFile", map[string]any{"relativePath": "file.txt", "contents": "kept"})
	root, e := New(Config{BaseDir: "/"})
	if e != nil {
		t.Fatal(e)
	}
	v := call(t, root, "/", "projects.readFile", map[string]any{"relativePath": filepath.Join(cwd, "file.txt")})
	if v["contents"] != "kept" {
		t.Fatal(v)
	}
}

func seedSearch(t *testing.T, cwd string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		path := filepath.Join(cwd, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDenseContentBounds(t *testing.T) {
	s, cwd := fixture(t)
	seedSearch(t, cwd, map[string]string{
		"a": "😀" + strings.Repeat("x", maxRead-1024) + "\n" + strings.Repeat("x\n", 101), "b": strings.Repeat("a", 511) + "😀x",
	})
	p := map[string]any{"query": "x", "limit": 1}
	v := call(t, s, cwd, "projects.searchContents", p)
	m := v["matches"].([]map[string]any)[0]
	ranges := m["matchRanges"].([]map[string]any)
	data, err := json.Marshal(v)
	if err != nil || len(data) > 16000 || len(ranges) != 510 || ranges[509]["end"] != 512 || m["lineContent"] != "😀"+strings.Repeat("x", 510) || v["truncated"] != true {
		t.Fatalf("bytes=%d ranges=%d error=%v", len(data), len(ranges), err)
	}
	p["limit"] = 500
	v = call(t, s, cwd, "projects.searchContents", p)
	rows := v["matches"].([]map[string]any)
	if len(rows) != 101 || rows[100]["path"] != "b" || rows[100]["lineContent"] != strings.Repeat("a", 511) || len(rows[100]["matchRanges"].([]map[string]any)) != 0 || v["truncated"] != true {
		t.Fatalf("rows=%d truncated=%v", len(rows), v["truncated"])
	}
}

func TestSearchIgnorePrecedence(t *testing.T) {
	s, cwd := fixture(t)
	seedSearch(t, cwd, map[string]string{
		".git/info/exclude": "local.ts\nprivate.md\n",
		"private.md":        "needle",
		".gitignore":        "build/\n*.ts\n!src/show.ts\n",
		".ignore":           "!local.ts\n!src/kept.ts\n**/hide.*\n",
		"src/.ignore":       "show.ts\n!hide.md\n",
		"build/a.md":        "needle",
		"src/show.ts":       "needle",
		"src/kept.ts":       "needle",
		"src/hide.md":       "needle",
		"hide.md":           "needle",
		"local.ts":          "needle",
		"src/hidden.ts":     "needle",
		"src/sub/hide.md":   "needle",
		"src/sub/.ignore":   "/hide.md\n",
	})
	for _, spec := range []struct{ method, query, key string }{
		{"projects.searchEntries", "*.{ts,md}", "entries"},
		{"projects.searchContents", "needle", "matches"},
	} {
		v := call(t, s, cwd, spec.method, map[string]any{"query": spec.query, "limit": 10})
		rows := v[spec.key].([]map[string]any)
		if len(rows) != 3 || rows[0]["path"] != "local.ts" || rows[1]["path"] != "src/hide.md" || rows[2]["path"] != "src/kept.ts" {
			t.Errorf("%s: %v", spec.method, rows)
		}
	}
}

func TestSearchRankingAndGlobs(t *testing.T) {
	s, cwd := fixture(t)
	seedSearch(t, cwd, map[string]string{
		"aaa/ufp-long.ts":        "",
		"src/useFilePreview.ts":  "",
		"src/app/[id]/index.tsx": "",
		"src/foo{bar}.md":        "",
		"zzz/ufp.ts":             "",
		"src/icon.icns":          "",
	})
	for _, tc := range []struct {
		query, first string
		truncated    bool
	}{
		{"ufp", "zzz/ufp.ts", true},
		{"usfp", "src/useFilePreview.ts", false},
		{"*.{ts,tsx}", "aaa/ufp-long.ts", true},
		{"src/**/index.tsx", "src/app/[id]/index.tsx", false},
		{"app/[id]", "src/app/[id]/index.tsx", false},
		{"foo{bar}.md", "src/foo{bar}.md", false},
		{"src/{foo{bar},icon}.icns", "src/icon.icns", false},
	} {
		v := call(t, s, cwd, "projects.searchEntries", map[string]any{"query": tc.query, "limit": 1, "kind": "file"})
		rows := v["entries"].([]map[string]any)
		if len(rows) != 1 || rows[0]["path"] != tc.first || v["truncated"] != tc.truncated {
			t.Errorf("%q: %v", tc.query, v)
		}
	}
}

func TestBrowseWithinCwd(t *testing.T) {
	s, cwd := fixture(t)
	seedSearch(t, cwd, map[string]string{"Folder/a": "", "FolderNext/a": ""})
	for _, partial := range []string{"./fol", filepath.Join(cwd, "Folder")} {
		v := call(t, s, cwd, "filesystem.browse", map[string]any{"partialPath": partial})
		if len(v["entries"].([]map[string]any)) != 2 {
			t.Errorf("%v", v)
		}
	}
	t.Setenv("HOME", cwd)
	home := call(t, s, cwd, "filesystem.browse", map[string]any{"partialPath": "~/Folder/"})
	if filepath.Base(home["parentPath"].(string)) != "Folder" {
		t.Fatal(home)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(cwd, "escape")); err != nil {
		t.Fatal(err)
	}
	for _, partial := range []string{"./escape/", "../", filepath.Dir(cwd) + "/"} {
		if _, err := s.Dispatch(context.Background(), "filesystem.browse", map[string]any{"cwd": cwd, "partialPath": partial}); err != nil {
			t.Errorf("unexpected browse failure %q: %v", partial, err)
		}
	}
	if _, err := s.Dispatch(context.Background(), "filesystem.browse", map[string]any{"cwd": cwd, "partialPath": "./missing/"}); err == nil {
		t.Errorf("unexpected browse success %q", "./missing/")
	}
}

func TestContentPreviewWordBoundaries(t *testing.T) {
	s, cwd := fixture(t)
	seedSearch(t, cwd, map[string]string{"a": strings.Repeat(" ", 511) + "xy\nx\u0301\n😀x 😀x\n"})
	v := call(t, s, cwd, "projects.searchContents", map[string]any{"query": "x", "wholeWord": true, "limit": 1})
	rows := v["matches"].([]map[string]any)
	if len(rows) != 1 || rows[0]["lineNumber"] != 3 || v["truncated"] != false {
		t.Fatal(v)
	}
	ranges := rows[0]["matchRanges"].([]map[string]any)
	if len(ranges) != 2 || ranges[0]["start"] != 2 || ranges[1]["start"] != 6 || ranges[1]["end"] != 7 {
		t.Fatal(ranges)
	}
}
