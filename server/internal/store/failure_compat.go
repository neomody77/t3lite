package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
)

const FailureMessageMaxUnits = 4096

func compatObject(value any) Object { out, _ := value.(map[string]any); return out }
func compatString(value any) string { out, _ := value.(string); return out }
func compatClone(value any) any {
	switch value := value.(type) {
	case map[string]any:
		out := Object{}
		for key, item := range value {
			out[key] = compatClone(item)
		}
		return out
	case []any:
		out := make([]any, len(value))
		for index, item := range value {
			out[index] = compatClone(item)
		}
		return out
	case []map[string]any:
		out := make([]any, len(value))
		for index, item := range value {
			out[index] = compatClone(item)
		}
		return out
	default:
		return value
	}
}

// Match JavaScript String.trim used by the original contract, including BOM
// and excluding U+0085 (which Go's strings.TrimSpace also removes).
func compatTrim(text string) string {
	return strings.TrimFunc(text, func(r rune) bool { return r == 0xfeff || (r != '\u0085' && unicode.IsSpace(r)) })
}
func compatUnits(text string) int { return len(utf16.Encode([]rune(text))) }
func compatClip(text string, max int) string {
	units := 0
	for offset, r := range text {
		cost := 1
		if r > 0xffff {
			cost = 2
		}
		if units+cost > max {
			return text[:offset]
		}
		units += cost
	}
	return text
}
func validFailureClass(class string) bool {
	switch class {
	case "usage_limit", "provider_error", "transport_error", "permission_error", "validation_error", "unknown":
		return true
	}
	return false
}
func inferFailureClass(message string) string {
	lower := strings.ToLower(message)
	switch {
	case strings.Contains(lower, "rate limit"), strings.Contains(lower, "rate_limit"), strings.Contains(lower, "usage_limit"), strings.Contains(lower, "usage limit"), strings.Contains(lower, "quota exceeded"), strings.Contains(lower, "http 429"):
		return "usage_limit"
	case strings.Contains(lower, "connection refused"), strings.Contains(lower, "connection reset"), strings.Contains(lower, "broken pipe"), strings.Contains(lower, "unexpected eof"), strings.Contains(lower, "process exited"), strings.Contains(lower, "invalid provider stream"):
		return "transport_error"
	case strings.Contains(lower, "permission denied"), strings.Contains(lower, "access denied"):
		return "permission_error"
	case strings.Contains(lower, "codex turn failed"), strings.HasPrefix(lower, "claude "), strings.Contains(lower, "provider error"):
		return "provider_error"
	}
	return "unknown"
}

// NormalizeProviderFailure builds the original contract's required fields. It
// preserves explicit provider metadata; unknown retryability and code remain null.
// A long message is summarized only in this bounded field; the original message
// remains in the raw item and a separate legal notice carries its full details.
func NormalizeProviderFailure(data Object, fallback string) Object {
	source := compatObject(data["failure"])
	if source == nil {
		source = data
	} else {
		// Some native events wrap only part of the failure. Keep accompanying
		// top-level metadata unless the nested failure explicitly overrides it.
		merged := Object{}
		for key, value := range data {
			merged[key] = value
		}
		for key, value := range source {
			merged[key] = value
		}
		source = merged
	}
	message := compatString(source["message"])
	if compatTrim(message) == "" {
		message = fallback
	}
	if compatTrim(message) == "" {
		message = compatString(data["message"])
	}
	message = compatTrim(message)
	if message == "" {
		message = "The run failed without an error message."
	}
	class := compatString(source["class"])
	if !validFailureClass(class) {
		class = compatString(data["failureClass"])
	}
	if !validFailureClass(class) {
		class = inferFailureClass(message)
	}
	var code any
	switch value := source["code"].(type) {
	case string:
		if text := compatTrim(value); text != "" {
			code = compatTrim(compatClip(text, 128))
		}
	case json.Number:
		code = value.String()
	case float64:
		code = fmt.Sprint(value)
	case int:
		code = fmt.Sprint(value)
	case int64:
		code = fmt.Sprint(value)
	}
	if text, ok := code.(string); ok {
		code = compatTrim(compatClip(text, 128))
	}
	var retryable any
	if value, ok := source["retryable"].(bool); ok {
		retryable = value
	}
	summary := message
	if compatUnits(summary) > FailureMessageMaxUnits {
		summary = compatTrim(compatClip(summary, FailureMessageMaxUnits-1)) + "…"
	}
	out := Object{"class": class, "message": summary, "code": code, "retryable": retryable}
	if value, ok := source["resetAt"]; ok {
		if value == nil {
			out["resetAt"] = nil
		} else if text := compatString(value); text != "" {
			if parsed, err := time.Parse(time.RFC3339Nano, text); err == nil {
				out["resetAt"] = parsed.UTC().Format(time.RFC3339Nano)
			}
		}
	}
	return out
}

// NormalizeTurnItem is a copied output view. The persisted legacy message and
// event stay available for audit; a missing failure never changes event identity.
func NormalizeTurnItem(item Object) Object {
	return normalizeDecodedTurnItem(compatClone(item).(map[string]any))
}

func normalizeDecodedTurnItem(out Object) Object {
	kind := compatString(out["type"])
	if kind != "error" && kind != "system_notice" {
		return out
	}
	for _, key := range []string{"runId", "nodeId", "providerThreadId", "providerTurnId", "parentItemId"} {
		if out[key] == "" {
			out[key] = nil
		}
	}
	if out["title"] != nil {
		if _, ok := out["title"].(string); !ok {
			out["title"] = nil
		}
	}
	if kind == "error" {
		out["failure"] = NormalizeProviderFailure(out, compatString(out["message"]))
	} else {
		if _, ok := out["message"].(string); !ok {
			if text := compatString(out["title"]); text != "" {
				out["message"] = text
			} else {
				out["message"] = "The provider emitted a notice without a text message."
			}
		}
		if level, ok := out["level"]; ok && level != "info" && level != "warning" && level != "error" {
			delete(out, "level")
		}
	}
	return out
}
func detailMessage(item Object) string {
	if compatString(item["type"]) != "error" {
		return ""
	}
	text := compatString(item["message"])
	if compatUnits(text) <= FailureMessageMaxUnits {
		text = compatString(compatObject(item["failure"])["message"])
	}
	if compatUnits(text) <= FailureMessageMaxUnits {
		return ""
	}
	return text
}

// FailureDetailItem preserves overflow in a schema-supported system notice rather
// than putting an over-limit string into failure.message or inventing a code.
func FailureDetailItem(item Object, ordinal int) Object {
	text := detailMessage(item)
	if text == "" {
		return nil
	}
	digest := sha256.Sum256([]byte(compatString(item["id"]) + "\x00" + text))
	out := compatClone(item).(map[string]any)
	out["id"] = "failure-details:" + hex.EncodeToString(digest[:])
	out["type"] = "system_notice"
	out["message"] = text
	out["level"] = "error"
	out["ordinal"] = ordinal
	delete(out, "failure")
	delete(out, "retry")
	return NormalizeTurnItem(out)
}
func detailItems(projection Object) []Object {
	entries, _ := projection["turnItems"].([]any)
	known := map[string]bool{}
	ordinal := 0
	for _, value := range entries {
		item := compatObject(value)
		known[compatString(item["id"])] = true
		if number, ok := item["ordinal"].(float64); ok && int(number) >= ordinal {
			ordinal = int(number) + 1
		}
		if number, ok := item["ordinal"].(int); ok && number >= ordinal {
			ordinal = number + 1
		}
	}
	details := []Object{}
	for _, value := range entries {
		if detail := FailureDetailItem(compatObject(value), ordinal); detail != nil && !known[compatString(detail["id"])] {
			details = append(details, detail)
			known[compatString(detail["id"])] = true
			ordinal++
		}
	}
	return details
}
func appendFailureDetails(projection Object, details []Object) {
	entries, _ := projection["turnItems"].([]any)
	rows, _ := projection["visibleTurnItems"].([]any)
	for _, detail := range details {
		entries = append(entries, detail)
		rows = append(rows, Object{"position": len(rows), "visibility": "local", "sourceThreadId": detail["threadId"], "sourceItemId": detail["id"], "item": detail})
	}
	projection["turnItems"] = entries
	projection["visibleTurnItems"] = rows
}

func restoreMessageContext(item, message Object, threadID string) {
	if item["type"] != "user_message" || item["context"] != nil || threadID == "" || item["threadId"] != threadID || message["threadId"] != threadID {
		return
	}
	id := compatString(item["messageId"])
	if id != "" && message["id"] == id && message["role"] == "user" && compatObject(message["context"]) != nil {
		item["context"] = compatClone(message["context"])
	}
}

// RestoreUserMessageContexts fills missing context on a private projection copy.
// Forked rows belong to the source thread, even when message IDs coincide.
func RestoreUserMessageContexts(out Object) {
	threadID := compatString(compatObject(out["thread"])["id"])
	messages, _ := out["messages"].([]any)
	if threadID == "" || len(messages) == 0 {
		return
	}
	hasContext := false
	for _, value := range messages {
		if compatObject(value)["context"] != nil {
			hasContext = true
			break
		}
	}
	if !hasContext {
		return
	}
	byID := make(map[string]Object)
	for _, value := range messages {
		message := compatObject(value)
		if message["threadId"] == threadID {
			id := compatString(message["id"])
			if _, duplicate := byID[id]; duplicate {
				message = nil
			}
			byID[id] = message
		}
	}
	restore := func(item Object) {
		restoreMessageContext(item, byID[compatString(item["messageId"])], threadID)
	}
	items, _ := out["turnItems"].([]any)
	for _, value := range items {
		restore(compatObject(value))
	}
	rows, _ := out["visibleTurnItems"].([]any)
	for _, value := range rows {
		row := compatObject(value)
		if row["sourceThreadId"] == threadID && row["visibility"] == "local" {
			restore(compatObject(row["item"]))
		}
	}
}

func NormalizeThreadProjection(projection Object) Object {
	return NormalizeDecodedThreadProjection(compatClone(projection).(map[string]any))
}

// NormalizeDecodedThreadProjection takes ownership of a freshly decoded projection.
// Shared projections must use NormalizeThreadProjection instead.
func NormalizeDecodedThreadProjection(out Object) Object {
	RestoreUserMessageContexts(out)
	details := detailItems(out)
	if entries, ok := out["turnItems"].([]any); ok {
		for index, value := range entries {
			if item := compatObject(value); item != nil {
				entries[index] = normalizeDecodedTurnItem(item)
			}
		}
	}
	if rows, ok := out["visibleTurnItems"].([]any); ok {
		for _, value := range rows {
			row := compatObject(value)
			if item := compatObject(row["item"]); item != nil {
				row["item"] = normalizeDecodedTurnItem(item)
			}
		}
	}
	appendFailureDetails(out, details)
	return out
}
func NormalizeDomainEvent(event Object) Object {
	out := compatClone(event).(map[string]any)
	if out["type"] == "turn-item.updated" {
		if payload := compatObject(out["payload"]); payload != nil {
			out["payload"] = NormalizeTurnItem(payload)
		}
	}
	return out
}

// RepairLegacyFailureDetails is an explicit startup-only repair for overflow
// details. It leaves original event rows untouched and archives the exact old
// projection before adding deterministic full-detail notices with new sequences.
// It enqueues no effects and is safe to repeat across process restarts.
func (s *Store) RepairLegacyFailureDetails(ctx context.Context) (int, error) {
	result, err := s.Update(ctx, "", nil, func(tx *Tx) (any, error) {
		projections, err := tx.List("thread")
		if err != nil {
			return nil, err
		}
		count := 0
		for _, original := range projections {
			details := detailItems(original)
			if len(details) == 0 {
				continue
			}
			raw, err := json.Marshal(original)
			if err != nil {
				return nil, err
			}
			digest := sha256.Sum256(raw)
			auditID := "failure-output-v1:" + hex.EncodeToString(digest[:])
			projection := compatClone(original).(map[string]any)
			threadID := compatString(compatObject(projection["thread"])["id"])
			originalBody, err := tx.GetRaw("thread", threadID)
			if err != nil {
				return nil, err
			}
			if err = tx.Put("failure-compat-audit", auditID, Object{"threadId": threadID, "originalBody": originalBody, "originalProjection": original}); err != nil {
				return nil, err
			}
			appendFailureDetails(projection, details)
			if err = tx.Put("thread", threadID, projection); err != nil {
				return nil, err
			}
			for _, detail := range details {
				event := Object{"id": "failure-details-event:" + compatString(detail["id"]), "threadId": threadID, "occurredAt": detail["updatedAt"], "type": "turn-item.updated", "payload": detail}
				if _, err = tx.Emit(threadID, "domain", event); err != nil {
					return nil, err
				}
				count++
			}
		}
		return count, nil
	})
	if err != nil {
		return 0, err
	}
	count, _ := result.(int)
	return count, nil
}
