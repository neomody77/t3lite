package validation

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"golang.org/x/text/cases"
	"golang.org/x/text/language"
	"golang.org/x/text/unicode/norm"
)

func object(v any) map[string]any     { m, _ := v.(map[string]any); return m }
func array(v any) []any               { a, _ := v.([]any); return a }
func text(v any) string               { s, _ := v.(string); return s }
func invalid(path, rule string) error { return &Error{Path: path, Rule: rule} }

func (v *Validator) checkSemantics(method string, payload any) error {
	input := object(payload)
	switch method {
	case "server.updateSettings":
		return checkSettings(object(input["patch"]))
	case "orchestration.getTurnDiff":
		if number(input["fromTurnCount"]) > number(input["toTurnCount"]) {
			return invalid("$.fromTurnCount", "turn_range_order")
		}
	case "preview.open", "preview.resize":
		viewport := object(input["viewport"])
		if tag := text(viewport["_tag"]); tag == "freeform" || tag == "preset" {
			if number(viewport["width"])*number(viewport["height"]) > 3840*2160 {
				return invalid("$.viewport", "viewport_area")
			}
		}
	case "scheduledTasks.upsert":
		schedule := object(input["schedule"])
		if text(schedule["type"]) == "webhook" {
			dedupe := object(schedule["dedupe"])
			for _, key := range []string{"replayKey", "coalesceKey"} {
				if value, ok := dedupe[key].(string); ok && !validDedupeTemplate(value) {
					return invalid("$.schedule.dedupe."+key, "webhook_dedupe_template")
				}
			}
		}
	case "assets.persistChatAttachments":
		return v.checkAttachments(input["attachments"], "$.attachments")
	case "orchestration.launchThread":
		return v.checkMessage(object(input["initialMessage"]), "$.initialMessage")
	case "orchestration.dispatchCommand":
		switch text(input["type"]) {
		case "thread.create":
			return v.checkMessage(object(input["initialMessage"]), "$.initialMessage")
		case "thread.metadata.update":
			if recovery := object(input["limitRecovery"]); recovery != nil && recovery["autoResume"] == nil && recovery["snooze"] == nil {
				return invalid("$.limitRecovery", "recovery_requires_action")
			}
		case "message.dispatch", "queued-run.edit":
			if err := v.checkMessage(input, "$"); err != nil {
				return err
			}
			if text(input["type"]) == "message.dispatch" {
				source := object(object(input["notification"])["source"])
				if v.notificationKinds[text(source["kind"])] && v.support["knownNotificationSource"].Validate(source) != nil {
					return invalid("$.notification.source", "known_notification_kind_requires_full_shape")
				}
			}
		case "runtime-request.respond":
			for question, attachments := range object(input["attachmentsByQuestionId"]) {
				if err := v.checkAttachments(attachments, fmt.Sprintf("$.attachmentsByQuestionId[%q]", question)); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (v *Validator) checkMessage(message map[string]any, path string) error {
	if err := v.checkAttachments(message["attachments"], path+".attachments"); err != nil {
		return err
	}
	return v.checkContext(object(message["context"]), path+".context")
}

func (v *Validator) checkAttachments(value any, path string) error {
	for i, item := range array(value) {
		attachment := object(item)
		if text(attachment["type"]) != "image" {
			continue
		}
		accessibility := object(object(attachment["source"])["accessibility"])
		if accessibility != nil {
			if err := v.checkAccessibility(accessibility, fmt.Sprintf("%s[%d].source.accessibility", path, i)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (v *Validator) checkAccessibility(accessibility map[string]any, path string) error {
	if text(accessibility["format"]) != "element-tree" {
		return nil
	}
	if err := v.support["accessibility"].Validate(accessibility); err != nil {
		return invalid(path, "accessibility_shape")
	}
	stack := []any{accessibility["root"]}
	nodes := 0
	for len(stack) > 0 {
		node := object(stack[len(stack)-1])
		stack = stack[:len(stack)-1]
		nodes++
		if nodes > 10_000 {
			return invalid(path, "accessibility_node_limit")
		}
		for key, limit := range map[string]int{"role": 100, "name": 1000, "value": 8000, "description": 2000} {
			if raw, present := node[key]; present {
				value := jsTrim(text(raw))
				if value == "" || utf16Length(value) > limit {
					return invalid(path+".root", "accessibility_text")
				}
			}
		}
		for _, action := range array(node["actions"]) {
			if value := jsTrim(text(action)); value == "" || utf16Length(value) > 100 {
				return invalid(path+".root.actions", "accessibility_action")
			}
		}
		stack = append(stack, array(node["children"])...)
	}
	// The Effect check runs after unknown properties have been stripped and
	// accessibility strings have been trimmed, not on the raw input object.
	decoded := projectAccessibility(v.support["accessibility"], accessibility)
	if jsJSONLength(decoded) > 32_000 {
		return invalid(path, "accessibility_serialized_limit")
	}
	return nil
}

func projectAccessibility(schema *jsonschema.Schema, value any) any {
	if schema.Ref != nil {
		return projectAccessibility(schema.Ref, value)
	}
	for _, branches := range [][]*jsonschema.Schema{schema.AnyOf, schema.OneOf} {
		for _, branch := range branches {
			if branch.Validate(value) == nil {
				return projectAccessibility(branch, value)
			}
		}
	}
	if fields, ok := value.(map[string]any); ok && len(schema.Properties) > 0 {
		projected := map[string]any{}
		for key, child := range schema.Properties {
			if raw, present := fields[key]; present {
				if raw == nil {
					required := false
					for _, name := range schema.Required {
						if name == key {
							required = true
						}
					}
					if !required {
						continue
					}
				}
				projected[key] = projectAccessibility(child, raw)
			}
		}
		return projected
	}
	if values, ok := value.([]any); ok && schema.Items2020 != nil {
		projected := make([]any, len(values))
		for i, child := range values {
			projected[i] = projectAccessibility(schema.Items2020, child)
		}
		return projected
	}
	if value, ok := value.(string); ok {
		return jsTrim(value)
	}
	return value
}

var contextID = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)
var contextKind = regexp.MustCompile(`^[a-z][a-z0-9-]{0,39}$`)

func (v *Validator) checkContext(context map[string]any, path string) error {
	records := array(context["records"])
	if context == nil {
		return nil
	}
	if jsJSONLength(records) > 16_000_000 {
		return invalid(path+".records", "context_serialized_limit")
	}
	seen := map[string]bool{}
	for _, value := range records {
		record := object(value)
		kind := text(record["kind"])
		id := jsTrim(text(record["contextId"]))
		if id == "" || utf16Length(id) > 128 || !contextID.MatchString(id) {
			continue
		}
		if v.contextKinds[kind] {
			if v.support["knownContextRecord"].Validate(record) != nil {
				continue
			}
			// These source filters affect which forward-compatible records survive.
			if kind == "terminal" && number(record["lineEnd"]) < number(record["lineStart"]) {
				continue
			}
			if kind == "review-comment" && number(record["endIndex"]) < number(record["startIndex"]) {
				continue
			}
			if kind == "image" {
				if accessibility := object(object(record["source"])["accessibility"]); accessibility != nil && v.checkAccessibility(accessibility, path+".records") != nil {
					continue
				}
			}
			if v.support["knownContextRecordDecoded"].Validate(trimContextStrings(record)) != nil {
				continue
			}
		} else {
			kind = jsTrim(kind)
			if !contextKind.MatchString(kind) || v.contextKinds[kind] || v.support["unknownContextRecord"].Validate(record) != nil || jsJSONLength(record["payload"]) > 64_000 {
				continue
			}
		}
		if seen[id] {
			return invalid(path+".records", "duplicate_context_id")
		}
		seen[id] = true
	}
	return nil
}

// This candidate-only projection checks post-trim required fields while deciding
// which context records survive. It never rewrites the host's input payload.
func trimContextStrings(value any) any {
	switch value := value.(type) {
	case string:
		return jsTrim(value)
	case map[string]any:
		copy := make(map[string]any, len(value))
		for key, child := range value {
			copy[key] = trimContextStrings(child)
		}
		return copy
	case []any:
		copy := make([]any, len(value))
		for i, child := range value {
			copy[i] = trimContextStrings(child)
		}
		return copy
	default:
		return value
	}
}

func checkSettings(patch map[string]any) error {
	if err := checkSpeechWords(patch["speechProjectCustomWords"], "$.patch.speechProjectCustomWords"); err != nil {
		return err
	}
	for id, value := range object(patch["projectSettingsOverrides"]) {
		if err := checkSpeechWords(object(value)["speechProjectCustomWords"], fmt.Sprintf("$.patch.projectSettingsOverrides[%q].speechProjectCustomWords", id)); err != nil {
			return err
		}
	}
	for _, key := range []string{"deviceHosts", "easDeviceHosts", "simlockDeviceHosts"} {
		seen := map[string]bool{}
		for i, value := range array(patch[key]) {
			host := object(value)
			id := jsTrim(text(host["id"]))
			path := fmt.Sprintf("$.patch.%s[%d]", key, i)
			if id == "local" || id == "" {
				return invalid(path+".id", "reserved_or_empty_host_id")
			}
			if seen[id] {
				return invalid("$.patch."+key, "duplicate_host_id")
			}
			seen[id] = true
			if key == "easDeviceHosts" {
				idle, maximum := float64(10), float64(30)
				if raw, present := host["idleMinutes"]; present {
					idle = number(raw)
				}
				if raw, present := host["maxSessionMinutes"]; present {
					maximum = number(raw)
				}
				if idle >= maximum {
					return invalid(path, "eas_idle_before_session_end")
				}
			}
		}
	}
	return nil
}

func checkSpeechWords(value any, path string) error {
	seen := map[string]bool{}
	lower := cases.Lower(language.Und)
	for _, value := range array(value) {
		entry := object(value)
		spellings := append([]any{entry["term"]}, array(entry["aliases"])...)
		for _, spelling := range spellings {
			key := lower.String(norm.NFC.String(jsTrim(text(spelling))))
			if key == "" || seen[key] {
				return invalid(path, "speech_dictionary_unique_nonempty")
			}
			seen[key] = true
		}
	}
	return nil
}

const jsWhitespace = `\x{0009}-\x{000d}\x{0020}\x{00a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}\x{feff}`

var webhookPlaceholder = regexp.MustCompile(`\{\{[` + jsWhitespace + `]*(?:(?:body|headers|query)(?:\.[^{}.` + jsWhitespace + `]+)*|request)[` + jsWhitespace + `]*\}\}`)

func validDedupeTemplate(value string) bool {
	if !webhookPlaceholder.MatchString(value) {
		return false
	}
	remainder := webhookPlaceholder.ReplaceAllString(value, "")
	return !strings.Contains(remainder, "{{") && !strings.Contains(remainder, "}}")
}
