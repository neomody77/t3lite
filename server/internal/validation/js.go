package validation

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
)

// ECMAScript WhiteSpace + LineTerminator, rather than Go's broader unicode.IsSpace.
func jsSpace(r rune) bool {
	return r >= 0x09 && r <= 0x0d || r == 0x20 || r == 0xa0 || r == 0x1680 || r >= 0x2000 && r <= 0x200a || r == 0x2028 || r == 0x2029 || r == 0x202f || r == 0x205f || r == 0x3000 || r == 0xfeff
}
func jsTrim(s string) string { return strings.TrimFunc(s, jsSpace) }
func utf16Length(s string) int {
	n := 0
	for _, r := range s {
		if r > 0xffff {
			n += 2
		} else {
			n++
		}
	}
	return n
}

func jsStringLength(s string) int {
	n := 2
	for _, r := range s {
		switch r {
		case '\b', '\f', '\n', '\r', '\t', '"', '\\':
			n += 2
		default:
			if r < 0x20 {
				n += 6
			} else if r > 0xffff {
				n += 2
			} else {
				n++
			}
		}
	}
	return n
}

func number(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case float32:
		return float64(n)
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case uint64:
		return float64(n)
	case json.Number:
		f, _ := strconv.ParseFloat(string(n), 64)
		return f
	default:
		b, _ := json.Marshal(v)
		f, _ := strconv.ParseFloat(string(b), 64)
		return f
	}
}

func jsNumberLength(v any) int {
	n := number(v)
	if math.IsNaN(n) || math.IsInf(n, 0) {
		return 4
	}
	if n == 0 {
		return 1
	}
	abs := math.Abs(n)
	if abs >= 1e-6 && abs < 1e21 {
		return len(strconv.FormatFloat(n, 'f', -1, 64))
	}
	s := strconv.FormatFloat(n, 'e', -1, 64)
	parts := strings.SplitN(s, "e", 2)
	exponent, _ := strconv.Atoi(parts[1])
	if exponent >= 0 {
		return len(parts[0]) + 2 + len(strconv.Itoa(exponent))
	}
	return len(parts[0]) + 1 + len(strconv.Itoa(exponent))
}

// Count JSON.stringify UTF-16 units without serializing secrets or escaping HTML.
// This helper operates only on already parsed JSON-compatible data.
func jsJSONLength(value any) int {
	switch value := value.(type) {
	case nil:
		return 4
	case bool:
		if value {
			return 4
		}
		return 5
	case string:
		return jsStringLength(value)
	case []any:
		n := 2
		for i, child := range value {
			if i > 0 {
				n++
			}
			n += jsJSONLength(child)
		}
		return n
	case map[string]any:
		n := 2
		for key, child := range value {
			if n > 2 {
				n++
			}
			n += jsStringLength(key) + 1 + jsJSONLength(child)
		}
		return n
	default:
		return jsNumberLength(value)
	}
}
