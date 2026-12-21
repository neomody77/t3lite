package provider

import (
	"encoding/json"
	"regexp"
	"strings"
	"unicode/utf8"
)

const childScanLimit = 4096

// Suppress the whole preview for sensitive inputs, including any later result.
// Output is filtered independently so a safe command can still be displayed.
var childSensitive = regexp.MustCompile(`(?i)(?:` +
	`\.env\b|\.envrc|\.ssh\b|\.aws\b|\.kube\b|\.netrc|\.npmrc|\.pypirc|\.git-credentials|\.docker[/\\]config|` +
	`id_(?:rsa|dsa|ecdsa|ed25519)|\.(?:pem|key|p12|pfx|jks)\b|credentials?|secrets?|pass(?:word|wd|phrase)|` +
	`(?:api|private|access)[-_ ]?key|tokens?\b|authorization|bearer\s|cookie\b|[a-z]+://[^/\s]+@|` +
	`(?:sk-|gh[pousr]_|github_pat_|xox[baprs]-|AKIA|ASIA|AIza|eyJ)[a-z0-9_-]{6,}|` +
	`data:image/|<thinking>|<system-reminder>|\b(?:(?:agent|session|thread|task|tool_?use|parent_?tool_?use)_?id)\b)`)

func claudeChildInput(label string, input map[string]any) map[string]any {
	switch label {
	case "Read", "Edit", "Write":
		if str(input["file_path"]) == "" {
			return nil
		}
	}
	switch label {
	case "Read":
		return map[string]any{"filePath": input["file_path"], "offset": input["offset"], "limit": input["limit"]}
	case "Write":
		return map[string]any{"filePath": input["file_path"], "content": input["content"]}
	case "Edit":
		return map[string]any{"filePath": input["file_path"], "oldText": input["old_string"], "newText": input["new_string"]}
	case "Bash":
		return map[string]any{"command": input["command"]}
	case "Glob", "Grep":
		return map[string]any{"filePath": input["path"], "pattern": input["pattern"]}
	case "WebSearch":
		return map[string]any{"pattern": input["query"]}
	}
	return nil
}

func childResultText(content any) string {
	if text, ok := content.(string); ok {
		return text
	}
	var b strings.Builder
	blocks, _ := content.([]any)
	for _, v := range blocks {
		block := obj(v)
		if block["type"] != "text" {
			continue
		}
		text := str(block["text"])
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(text[:min(len(text), childScanLimit-b.Len())])
		if b.Len() >= childScanLimit {
			break
		}
	}
	return b.String()
}

func codexChildFields(item map[string]any, call childCall, started bool) map[string]any {
	switch item["type"] {
	case "commandExecution":
		fields := map[string]any{"command": item["command"]}
		if !started {
			fields["exitCode"] = item["exitCode"]
			if str(item["command"]) != "" || str(call.preview["command"]) != "" {
				output := str(item["aggregatedOutput"])
				if output == "" {
					output = call.delta
				}
				fields["output"] = output
			}
		}
		return fields
	case "fileChange":
		changes, _ := item["changes"].([]any)
		// A single filePath cannot faithfully describe a multi-file patch.
		if len(changes) == 1 {
			change := obj(changes[0])
			if str(change["path"]) == "" {
				return nil
			}
			fields := map[string]any{"filePath": change["path"]}
			switch obj(change["kind"])["type"] {
			case "add":
				fields["content"] = change["diff"]
			case "delete":
				fields["oldText"] = change["diff"]
			default:
				fields["output"] = change["diff"]
			}
			return fields
		}
	case "webSearch":
		return map[string]any{"pattern": item["query"]}
	}
	return nil
}

func (call *childCall) mergePreview(fields map[string]any) {
	if call.blocked || len(fields) == 0 {
		return
	}
	detail := map[string]any{}
	for _, key := range []string{"offset", "limit", "exitCode"} {
		v := fields[key]
		if f, ok := v.(float64); ok && f != float64(int(f)) {
			continue
		}
		if n, ok := asInt(v); ok && n >= -1<<31 && n < 1<<31 && (key == "exitCode" || n >= 0) {
			detail[key] = n
		}
	}
	for k, v := range call.preview {
		if k != "output" || str(fields[k]) == "" {
			detail[k] = v
		}
	}
	// Reserve space for JSON keys, punctuation, integers and the truncation flag.
	remaining := 1850
	for _, key := range []string{"filePath", "command", "pattern", "oldText", "newText", "content", "output"} {
		text := str(fields[key])
		if text == "" {
			text = str(detail[key])
		}
		if text == "" {
			continue
		}
		if key == "output" {
			text, _, _ = strings.Cut(text, "<system-reminder>")
		}
		context := key == "filePath" || key == "command" || key == "pattern"
		if (context && len(text) > childScanLimit) || childSensitive.MatchString(text[:min(len(text), childScanLimit)]) {
			if key == "output" {
				delete(detail, key)
				continue
			}
			call.blocked = true
			call.preview = nil
			call.delta = ""
			return
		}
		// Never regress on a replay of a shorter start snapshot.
		if old := str(detail[key]); old != "" && !strings.HasPrefix(text, old) {
			text = old
		}
		limit := remaining
		if key == "oldText" {
			limit /= 2
		}
		clipped, size := childPreviewPrefix(text, limit)
		remaining -= size
		if len(clipped) < len(text) {
			detail["truncated"] = true
		}
		text = clipped
		if text != "" {
			detail[key] = strings.Clone(text)
		} else {
			delete(detail, key)
		}
	}
	call.preview = detail
}

// Count escaped bytes too. Slice before encoding to bound work for large results.
func childPreviewPrefix(text string, limit int) (string, int) {
	text = text[:min(len(text), limit)]
	for {
		for len(text) > 0 && !utf8.ValidString(text) {
			text = text[:len(text)-1]
		}
		encoded, _ := json.Marshal(text)
		size := len(encoded) - 2
		if size <= limit {
			return text, size
		}
		text = text[:len(text)*limit/size]
	}
}
