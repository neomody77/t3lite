package workspace

import (
	"bufio"
	"io"
	"os"
	"path"
	"regexp"
	"strings"
	"syscall"
	"unicode/utf8"
)

// Search globs support brace alternatives. Ignore patterns use character
// classes instead, and a slash anchors them to the directory of the rule.
func compileGlob(pattern string, search bool) *regexp.Regexp {
	var b strings.Builder
	if search {
		b.WriteString("(?i)")
	}
	b.WriteString("(?s)^")
	depth := 0
	for i := 0; i < len(pattern); i++ {
		switch pattern[i] {
		case '*':
			if (i == 0 || pattern[i-1] == '/') && strings.HasPrefix(pattern[i:], "**/") {
				b.WriteString("(?:.*/)?")
				i += 2
			} else if pattern[i:] == "**" && (i == 0 || pattern[i-1] == '/') {
				b.WriteString(".*")
				i++
			} else {
				b.WriteString("[^/]*")
			}
		case '?':
			b.WriteString("[^/]")
		case '{':
			if search {
				depth++
				b.WriteString("(?:")
			} else {
				b.WriteString(`\{`)
			}
		case '}':
			if depth > 0 {
				depth--
				b.WriteByte(')')
			} else {
				b.WriteString(`\}`)
			}
		case ',':
			if depth > 0 {
				b.WriteByte('|')
			} else {
				b.WriteByte(',')
			}
		case '[':
			end := strings.IndexByte(pattern[i+1:], ']')
			if !search && end > 0 {
				class := pattern[i+1 : i+1+end]
				if strings.HasPrefix(class, "!") {
					class = "^" + class[1:]
				}
				b.WriteString("[" + class + "]")
				i += end + 1
			} else {
				b.WriteString(`\[`)
			}
		case '\\':
			if i+1 < len(pattern) {
				i++
			}
			b.WriteString(regexp.QuoteMeta(pattern[i : i+1]))
		default:
			b.WriteString(regexp.QuoteMeta(pattern[i : i+1]))
		}
	}
	b.WriteByte('$')
	re, err := regexp.Compile(b.String())
	if err != nil {
		return nil
	}
	return re
}

type ignoreRule struct {
	base             string
	pattern          *regexp.Regexp
	dirOnly, include bool
}

func readIgnore(root *os.Root, dir, file string, rules []ignoreRule) []ignoreRule {
	name := path.Join(dir, file)
	if st, err := root.Lstat(name); err != nil || !st.Mode().IsRegular() || st.Size() > maxRead {
		return rules
	}
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return rules
	}
	defer f.Close()
	scan := bufio.NewScanner(io.LimitReader(f, maxRead))
	for scan.Scan() {
		line := strings.TrimPrefix(scan.Text(), "\uFEFF")
		for strings.HasSuffix(line, " ") && !strings.HasSuffix(line, `\ `) {
			line = strings.TrimSuffix(line, " ")
		}
		if line == "" || line[0] == '#' {
			continue
		}
		include := line[0] == '!'
		if include {
			line = line[1:]
		}
		dirOnly := strings.HasSuffix(line, "/")
		line = strings.TrimSuffix(line, "/")
		base := ""
		if strings.Contains(line, "/") {
			base = dir
			line = strings.TrimPrefix(line, "/")
		}
		if line == "" {
			continue
		}
		if re := compileGlob(line, false); re != nil {
			rules = append(rules, ignoreRule{base, re, dirOnly, include})
		}
	}
	return rules
}

type ignoreScope struct{ local, git []ignoreRule }

func (scope ignoreScope) enter(root *os.Root, dir string) ignoreScope {
	if info, err := root.Lstat(path.Join(dir, ".git")); err == nil && info.IsDir() {
		scope.git = readIgnore(root, dir, ".git/info/exclude", scope.git)
	}
	scope.git = readIgnore(root, dir, ".gitignore", scope.git)
	scope.local = readIgnore(root, dir, ".ignore", scope.local)
	return scope
}

func (scope ignoreScope) ignored(name string, dir bool) bool {
	for _, rules := range [][]ignoreRule{scope.local, scope.git} {
		for i := len(rules) - 1; i >= 0; i-- {
			r := rules[i]
			if r.dirOnly && !dir {
				continue
			}
			candidate := path.Base(name)
			if r.base != "" {
				candidate = name
				if r.base != "." {
					candidate = strings.TrimPrefix(name, r.base+"/")
				}
			}
			if r.pattern.MatchString(candidate) {
				return !r.include
			}
		}
	}
	return false
}

const maxNameScore = 8

func nameScore(name, query string) int {
	if query == "" {
		return 1
	}
	base := path.Base(name)
	switch {
	case name == query || base == query:
		return maxNameScore
	case strings.TrimSuffix(base, path.Ext(base)) == query:
		return 7
	case strings.HasPrefix(base, query):
		return 6
	case strings.Contains(base, query):
		return 5
	case strings.Contains(name, query):
		return 4
	case subsequence(base, query):
		return 3
	case subsequence(name, query):
		return 2
	}
	return 0
}

func subsequence(name, query string) bool {
	for _, r := range query {
		i := strings.IndexRune(name, r)
		if i < 0 {
			return false
		}
		_, size := utf8.DecodeRuneInString(name[i:])
		name = name[i+size:]
	}
	return true
}
