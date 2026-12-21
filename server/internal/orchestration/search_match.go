package orchestration

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

var (
	searchLink    = regexp.MustCompile(`!?\[([^\]\n]*)\]\([^)\s]*\)`)
	searchMarkup  = regexp.MustCompile("\\*\\*|`+")
	searchWebhook = regexp.MustCompile(`(/(?:v1/hooks/[0-9a-f]{16}|api/hooks)/[^/\s"'\\]+/)[A-Za-z0-9_-]+`)
	searchHex     = regexp.MustCompile(`(?i)^[a-f]*[0-9][0-9a-f]*$`)
)

func plainMarkdown(text string) string {
	return searchMarkup.ReplaceAllString(searchLink.ReplaceAllString(text, "$1"), "")
}

func searchSnippet(text []rune, offset int) string {
	start, lead := offset, 24
	for start > 0 && lead >= utf16.RuneLen(text[start-1]) {
		start--
		lead -= utf16.RuneLen(text[start])
	}
	if start > 0 {
		for i := start; i < offset; i++ {
			if unicode.IsSpace(text[i]) {
				start = i + 1
				break
			}
		}
	}
	end, budget := start, 480
	for end < len(text) && budget >= utf16.RuneLen(text[end]) {
		budget -= utf16.RuneLen(text[end])
		end++
	}
	shown := strings.Join(strings.Fields(searchMarkup.ReplaceAllString(string(text[start:end]), "")), " ")
	snippet := clip(shown, 238)
	cut := len(snippet) < len(shown) || end < len(text)
	if start > 0 {
		snippet = "…" + snippet
	}
	if cut {
		snippet += "…"
	}
	return snippet
}

// Keep one folded rune per source rune so match positions still address the original text.
func paletteFold(text string) string {
	return strings.Map(func(r rune) rune {
		if r == '‘' || r == '’' {
			return '\''
		}
		r = unicode.ToLower(r)
		if r >= 128 {
			if d := norm.NFD.PropertiesString(string(r)).Decomposition(); len(d) > 0 {
				base, n := utf8.DecodeRune(d)
				mark, _ := utf8.DecodeRune(d[n:])
				if unicode.IsMark(mark) {
					return base
				}
			}
		}
		return r
	}, text)
}

func cjk(r rune) bool { return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana) }

func wordRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }

func wordStart(text []rune, i int) bool {
	if i == 0 || i >= len(text) || !wordRune(text[i]) {
		return true
	}
	p, r := text[i-1], text[i]
	if i >= 2 && (p == '\'' || p == '’') && wordRune(text[i-2]) {
		return false
	}
	return !wordRune(p) || cjk(r) || unicode.IsNumber(p) != unicode.IsNumber(r) || unicode.IsUpper(r) && (unicode.IsLower(p) || unicode.IsUpper(p) && i+1 < len(text) && unicode.IsLower(text[i+1]))
}

type searchToken struct {
	value  string
	length int
	long   bool
}

type paletteQuery struct {
	value  string
	tokens []searchToken
	long   int
	phrase *regexp.Regexp
}

func newPaletteQuery(raw string) paletteQuery {
	words := strings.Fields(paletteFold(norm.NFC.String(strings.TrimSpace(strings.Trim(raw, "\"'`“”‘’")))))
	q := paletteQuery{value: strings.Join(words, " ")}
	for i, w := range words {
		n := utf8.RuneCountInString(w)
		long := n >= 3 || n == 2 && strings.IndexFunc(w, func(r rune) bool { return cjk(r) || unicode.Is(unicode.Hangul, r) }) >= 0
		if long {
			q.long++
		}
		q.tokens = append(q.tokens, searchToken{w, n, long})
		words[i] = regexp.QuoteMeta(w)
	}
	if len(words) > 1 {
		q.phrase = regexp.MustCompile(`(?:^|[^\pL\pN])(` + strings.Join(words, `[\s\pZ]+`) + `)(?:$|[^\pL\pN])`)
	}
	return q
}

type searchField struct {
	source []rune
	folded string
}

func newSearchField(s string) searchField { return searchField{[]rune(s), paletteFold(s)} }

func (f searchField) token(t searchToken, message bool) (float64, []int) {
	var best float64
	var positions []int
	runEnd, runStart, hex := -1, 0, false
	for cursor, at := 0, 0; cursor < len(f.folded); {
		j := strings.Index(f.folded[cursor:], t.value)
		if j < 0 {
			break
		}
		at += utf8.RuneCountInString(f.folded[cursor : cursor+j])
		cursor += j
		start, end := at, at+t.length
		_, n := utf8.DecodeRuneInString(f.folded[cursor:])
		cursor += n
		at++
		if end > runEnd {
			runStart = start
			runEnd = end
			for runEnd < len(f.source) && wordRune(f.source[runEnd]) {
				runEnd++
			}
			if message {
				for runStart > 0 && wordRune(f.source[runStart-1]) {
					runStart--
				}
				hex = runEnd-runStart >= 7 && searchHex.MatchString(string(f.source[runStart:runEnd]))
			}
		}
		if hex && runStart < start {
			continue
		}
		quality := 1.0
		if !wordStart(f.source, start) {
			if t.length < 4 {
				continue
			}
			quality = .3
		} else if !wordStart(f.source, end) {
			quality = .8
			if !message {
				quality = .7 + .2*float64(t.length)/float64(runEnd-start)
			}
		}
		if quality > best {
			best = quality
			positions = positions[:0]
		}
		// Bound proximity work even for highly repetitive messages.
		if quality == best && len(positions) < 512 {
			positions = append(positions, start)
		}
		if !message && best == 1 {
			break
		}
	}
	return best, positions
}

func (q paletteQuery) message(text string) (float64, string) {
	f := newSearchField(text)
	quality := 1.0
	places := make([][]int, 0, len(q.tokens))
	for _, t := range q.tokens {
		score, at := f.token(t, true)
		if score == 0 {
			return 0, ""
		}
		if t.long {
			quality = min(quality, score)
		}
		places = append(places, at)
	}
	if q.phrase != nil {
		if m := q.phrase.FindStringSubmatchIndex(f.folded); m != nil {
			return quality + .25, searchSnippet(f.source, utf8.RuneCountInString(f.folded[:m[2]]))
		}
	}
	offset, span := places[0][0], len(f.source)+1
	// Advance the leftmost token until one list runs out, retaining the tightest window.
	if len(places) > 1 {
		for {
			left, right := 0, 0
			for i, p := range places {
				if p[0] < places[left][0] {
					left = i
				}
				right = max(right, p[0])
			}
			start := places[left][0]
			if right-start < span {
				offset, span = start, right-start
			}
			if len(places[left]) == 1 {
				break
			}
			places[left] = places[left][1:]
		}
		if q.long > 1 && span <= 60 {
			quality += .1
		}
	}
	return quality, searchSnippet(f.source, offset)
}
