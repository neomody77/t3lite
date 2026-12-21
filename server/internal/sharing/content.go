package sharing

import (
	"encoding/json"
	"strings"
	"unicode"
)

func safeName(name string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '/' || r == '\\' || r == 0x061c || r == 0x200e || r == 0x200f || r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069 {
			return '_'
		}
		return r
	}, name)
	name = strings.TrimSpace(name)
	runes := []rune(name)
	if len(runes) > 255 {
		name = string(runes[:255])
	}
	if name == "" {
		name = "file"
	}
	return name
}
func htmlReference(value any, depth int) Object {
	if depth > 8 {
		return nil
	}
	switch x := value.(type) {
	case string:
		if len(x) > 1<<20 {
			return nil
		}
		var parsed any
		if json.Unmarshal([]byte(x), &parsed) == nil {
			return htmlReference(parsed, depth+1)
		}
	case []any:
		if len(x) > 256 {
			return nil
		}
		for _, v := range x {
			if block := obj(v); block != nil {
				if ref := htmlReference(block["text"], depth+1); ref != nil {
					return ref
				}
			}
			if ref := htmlReference(v, depth+1); ref != nil {
				return ref
			}
		}
	case map[string]any:
		if x["isError"] == true || x["is_error"] == true || x["error"] != nil {
			return nil
		}
		if ref := obj(x["htmlRender"]); ref != nil {
			return ref
		}
		for _, key := range []string{"structuredContent", "content", "text"} {
			if ref := htmlReference(x[key], depth+1); ref != nil {
				return ref
			}
		}
	}
	return nil
}
