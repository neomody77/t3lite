package workspace

import (
	"bufio"
	"context"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"

	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

type searchEntry struct{ name, kind string }

func candidates(ctx context.Context, root *os.Root) ([]searchEntry, error) {
	var out []searchEntry
	var scopes []ignoreScope
	e := fs.WalkDir(root.FS(), ".", func(path string, d fs.DirEntry, err error) error {
		if e := ctx.Err(); e != nil {
			return e
		}
		if err != nil {
			return err
		}
		if path == "." {
			scopes = append(scopes, ignoreScope{}.enter(root, path))
			return nil
		}
		if d.Name() == ".git" {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() && d.Name() == "node_modules" {
			return fs.SkipDir
		}
		depth := strings.Count(path, "/")
		scopes = scopes[:depth+1]
		scope := scopes[depth]
		if scope.ignored(path, d.IsDir()) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			scopes = append(scopes, scope.enter(root, path))
		}
		if len(out) >= 100000 {
			return fmtLimit()
		}
		mode := d.Type()
		if mode&fs.ModeSymlink != 0 {
			st, err := root.Stat(path)
			if err != nil {
				return nil
			}
			mode = st.Mode()
		}
		kind := "file"
		if mode.IsDir() {
			kind = "directory"
		} else if !mode.IsRegular() {
			return nil
		}
		out = append(out, searchEntry{path, kind})
		return nil
	})
	return out, e
}

func fmtLimit() error {
	return &Error{Tag: "ProjectSearchEntriesError", Category: "search_index_scan_timed_out", Method: "scan"}
}

func (s *Service) searchEntries(ctx context.Context, root *os.Root, p map[string]any) (any, error) {
	limit := integer(p, "limit", 0)
	query := strings.TrimSpace(str(p, "query"))
	if limit < 1 || limit > 200 || utf16Len(query) > 256 {
		return nil, os.ErrInvalid
	}
	paths, e := candidates(ctx, root)
	if e != nil {
		return nil, e
	}
	query = strings.ToLower(strings.ReplaceAll(query, "[", ""))
	// WalkDir already orders ties. Only the first page at each score can survive ranking.
	var ranked [maxNameScore + 1][]searchEntry
	total := 0
	filter, imageOnly := str(p, "kind"), boolean(p, "imageOnly")
	for {
		var glob *regexp.Regexp
		if strings.ContainsAny(query, "*?{") {
			glob = compileGlob(query, true)
		}
		for _, entry := range paths {
			name, kind := entry.name, entry.kind
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			score := 1
			if glob != nil {
				candidate := name
				if !strings.Contains(query, "/") {
					candidate = path.Base(name)
				}
				if !glob.MatchString(candidate) {
					continue
				}
			} else {
				score = nameScore(strings.ToLower(name), query)
				if score == 0 {
					continue
				}
			}
			if imageOnly {
				switch strings.ToLower(filepath.Ext(name)) {
				case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".svg", ".ico", ".avif", ".bmp", ".heic", ".heif", ".tif", ".tiff", ".icns":
				default:
					continue
				}
			}
			if filter != "" && filter != kind || imageOnly && kind != "file" {
				continue
			}
			total++
			if len(ranked[score]) < limit {
				ranked[score] = append(ranked[score], entry)
			}
		}
		if total > 0 || !strings.Contains(query, "{") {
			break
		}
		query = strings.ReplaceAll(query, "{", "")
	}
	out := make([]map[string]any, 0, min(limit, total))
	for score := maxNameScore; score > 0 && len(out) < limit; score-- {
		group := ranked[score]
		for _, entry := range group[:min(len(group), limit-len(out))] {
			out = append(out, map[string]any{"path": entry.name, "kind": entry.kind})
		}
	}
	return map[string]any{"entries": out, "truncated": total > limit}, nil
}

func wordAt(s string, left bool) bool {
	if len(s) == 0 {
		return false
	}
	var r rune
	if left {
		r, _ = utf8.DecodeLastRuneInString(s)
	} else {
		r, _ = utf8.DecodeRuneInString(s)
	}
	return r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r)
}

const (
	previewUnits  = 512
	maxFileLines  = 100
	contentBudget = 250 * time.Millisecond
)

func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}

func preview(text string) string {
	n := 0
	for i, r := range text {
		n += utf16.RuneLen(r)
		if n > previewUnits {
			return text[:i]
		}
	}
	return text
}

func lineMatch(re *regexp.Regexp, text string, whole bool) (string, []map[string]any, bool) {
	// Search the original line so anchors and word boundaries survive clipping.
	// At most one match can start at each preview position, including its end.
	indices := re.FindAllStringIndex(text, previewUnits+1)
	if len(indices) == 0 {
		return "", nil, false
	}
	line := preview(text)
	ranges := make([]map[string]any, 0, len(indices))
	last, units := 0, 0
	for _, r := range indices {
		if r[1] > len(line) {
			break
		}
		if whole && (wordAt(text[:r[0]], true) || wordAt(text[r[1]:], false)) {
			continue
		}
		start := units + utf16Len(text[last:r[0]])
		units = start + utf16Len(text[r[0]:r[1]])
		last = r[1]
		ranges = append(ranges, map[string]any{"start": start, "end": units})
	}
	return strings.Clone(line), ranges, !whole || len(ranges) > 0
}

func (s *Service) searchContents(ctx context.Context, root *os.Root, p map[string]any) (any, error) {
	query := str(p, "query")
	limit := integer(p, "limit", 0)
	if query == "" || utf16Len(query) > 256 || limit < 1 || limit > 500 {
		return nil, os.ErrInvalid
	}
	pattern := query
	if !boolean(p, "useRegex") {
		pattern = regexp.QuoteMeta(query)
	}
	if !boolean(p, "caseSensitive") {
		pattern = "(?i)" + pattern
	}
	re, e := regexp.Compile(pattern)
	fallback := ""
	if e != nil {
		fallback = "Invalid or unsupported regular expression; used literal search."
		pattern = regexp.QuoteMeta(query)
		if !boolean(p, "caseSensitive") {
			pattern = "(?i)" + pattern
		}
		re = regexp.MustCompile(pattern)
	}
	paths, e := candidates(ctx, root)
	if e != nil {
		return nil, e
	}
	out := []map[string]any{}
	truncated := false
	deadline := time.Now().Add(contentBudget)
	whole := boolean(p, "wholeWord")
outer:
	for _, entry := range paths {
		if entry.kind != "file" {
			continue
		}
		path := entry.name
		if e = ctx.Err(); e != nil {
			return nil, e
		}
		if time.Now().After(deadline) {
			truncated = true
			break
		}
		st, e := root.Stat(path)
		if e != nil || !st.Mode().IsRegular() || st.Size() > maxRead {
			continue
		}
		f, e := root.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
		if e != nil {
			continue
		}
		scan := bufio.NewScanner(io.LimitReader(f, maxRead+1))
		scan.Buffer(make([]byte, 4096), maxRead+1)
		line, matchCount := 0, 0
		for scan.Scan() {
			line++
			if line%128 == 0 {
				if err := ctx.Err(); err != nil {
					f.Close()
					return nil, err
				}
				if time.Now().After(deadline) {
					truncated = true
					f.Close()
					break outer
				}
			}
			text := scan.Text()
			if strings.ContainsRune(text, 0) {
				break
			}
			content, ranges, ok := lineMatch(re, text, whole)
			if !ok {
				continue
			}
			if matchCount >= maxFileLines {
				truncated = true
				break
			}
			matchCount++
			if len(out) >= limit {
				truncated = true
				f.Close()
				break outer
			}
			out = append(out, map[string]any{"path": path, "lineNumber": line, "lineContent": content, "matchRanges": ranges})
		}
		scanErr := scan.Err()
		f.Close()
		if scanErr != nil {
			return nil, scanErr
		}
	}
	result := map[string]any{"matches": out, "truncated": truncated}
	if fallback != "" {
		result["regexFallbackError"] = fallback
	}
	return result, nil
}
