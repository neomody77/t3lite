package orchestration

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"t3lite.local/server/internal/attachmentref"
)

func normalizeQuestionAnswer(value any) (any, error) {
	if text, ok := value.(string); ok {
		return text, nil
	}
	if wrapped, ok := value.(Object); ok {
		value = wrapped["answers"]
	}
	selected, ok := value.([]any)
	if !ok {
		return nil, errors.New("invalid question answer")
	}
	for _, option := range selected {
		if _, ok := option.(string); !ok {
			return nil, errors.New("invalid answer option")
		}
	}
	return selected, nil
}

func (e *Engine) prepareQuestionAnswers(cmd Object) (Object, Object, error) {
	answers := Object{}
	attachments := Object{}
	if raw, present := cmd["answers"]; present {
		supplied, ok := raw.(Object)
		if !ok {
			return nil, nil, errors.New("invalid question answers")
		}
		for id, value := range supplied {
			answer, err := normalizeQuestionAnswer(value)
			if err != nil {
				return nil, nil, err
			}
			answers[id] = answer
		}
	}
	raw, present := cmd["attachmentsByQuestionId"]
	if !present {
		return answers, attachments, nil
	}
	groups, ok := raw.(Object)
	if !ok {
		return nil, nil, errors.New("invalid question attachments")
	}
	count, imageBytes := 0, 0
	for id, group := range groups {
		files, ok := group.([]any)
		if !ok {
			return nil, nil, errors.New("invalid question attachments")
		}
		count += len(files)
		if count > 100 {
			return nil, nil, errors.New("too many question attachments")
		}
		metadata := make([]any, 0, len(files))
		refs := make([]string, 0, len(files))
		seen := map[string]bool{}
		for _, file := range files {
			a := Obj(file)
			key, kind, name := Text(a["id"]), Text(a["type"]), Text(a["name"])
			if key == "" || name == "" || (kind != "image" && kind != "file") || seen[key] {
				return nil, nil, errors.New("invalid or duplicate question attachment")
			}
			seen[key] = true
			if kind == "image" {
				imageBytes += integer(a["sizeBytes"])
				if imageBytes > 80<<20 {
					return nil, nil, errors.New("question images exceed 80 MiB")
				}
			}
			if e.AttachmentPath == nil {
				return nil, nil, errors.New("attachment service unavailable")
			}
			path, err := e.AttachmentPath(key)
			uri := attachmentref.FileURI(path)
			if err != nil || uri == "" {
				return nil, nil, errors.New("question attachment is no longer available; attach it again")
			}
			clean := Object{}
			copyFields(clean, a, "id", "type", "name", "mimeType", "sizeBytes", "source")
			metadata = append(metadata, clean)
			quotedName, _ := json.Marshal(name)
			refs = append(refs, fmt.Sprintf("Attached %s %s (read only if needed): %s", kind, quotedName, uri))
		}
		attachments[id] = metadata
		if len(refs) == 0 {
			continue
		}
		text := strings.Join(refs, "\n")
		if selected, ok := answers[id].([]any); ok {
			answers[id] = append(selected[:len(selected):len(selected)], text)
		} else if answer := Text(answers[id]); answer != "" {
			answers[id] = answer + "\n\n" + text
		} else {
			answers[id] = text
		}
	}
	return answers, attachments, nil
}
