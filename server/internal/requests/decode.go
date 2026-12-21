package requests

import (
	"regexp"
	"strings"
	"unicode/utf16"

	"t3lite.local/server/internal/validation"
)

var providerID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]*$`)

func trim(value string) string {
	return strings.TrimFunc(value, func(r rune) bool {
		return r >= 9 && r <= 13 || r == 32 || r == 0xa0 || r == 0x1680 || r >= 0x2000 && r <= 0x200a || r == 0x2028 || r == 0x2029 || r == 0x202f || r == 0x205f || r == 0x3000 || r == 0xfeff
	})
}
func nonblank(v any) (string, bool) { s, ok := v.(string); return trim(s), ok && trim(s) != "" }
func inputError(method, path string) error {
	return &validation.Error{Method: method, Path: path, Rule: "request_answer"}
}

// Decode mirrors the two Effect structs, including union order, trimming, and ignored excess fields.
// The only secret input field is answer.secret, or one value per answer.values field name.
func Decode(method string, p Object) (Object, error) {
	thread, ok := nonblank(p["threadId"])
	if !ok {
		return nil, inputError(method, "$.threadId")
	}
	item, ok := nonblank(p["turnItemId"])
	if !ok {
		return nil, inputError(method, "$.turnItemId")
	}
	out := Object{"threadId": thread, "turnItemId": item}
	switch method {
	case "secrets.answerRequest":
		a := obj(p["answer"])
		answer := Object{"type": a["type"]}
		switch a["type"] {
		case "save":
			// The single-value member is first in the actual TS union, even if values is also present.
			if secret, valid := nonblank(a["secret"]); valid {
				answer["secret"] = secret
			} else {
				values, valid := a["values"].(map[string]any)
				if !valid {
					return nil, inputError(method, "$.answer")
				}
				normalized := Object{}
				for k, v := range values {
					secret, valid := nonblank(v)
					if !valid {
						return nil, inputError(method, "$.answer.values")
					}
					normalized[k] = secret
				}
				answer["values"] = normalized
			}
		case "decline":
		case "reference":
			reference := obj(a["reference"])
			provider, valid := nonblank(reference["provider"])
			path, validPath := nonblank(reference["reference"])
			if !valid || !validPath || len(provider) > 64 || !providerID.MatchString(provider) || len(utf16.Encode([]rune(path))) > 1024 || strings.ContainsAny(path, "\r\n") {
				return nil, inputError(method, "$.answer.reference")
			}
			answer["reference"] = Object{"provider": provider, "reference": path}
		default:
			return nil, inputError(method, "$.answer.type")
		}
		out["answer"] = answer
	case "agentFeedback.answerRequest":
		a := p["answer"]
		if a != "send" && a != "decline" {
			return nil, inputError(method, "$.answer")
		}
		out["answer"] = a
		if v, present := p["includeConversation"]; present {
			b, valid := v.(bool)
			if !valid {
				return nil, inputError(method, "$.includeConversation")
			}
			out["includeConversation"] = b
		}
	default:
		return nil, inputError(method, "$")
	}
	return out, nil
}
