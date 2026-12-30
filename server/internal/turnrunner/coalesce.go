package turnrunner

import "t3lite.local/server/internal/provider"

const (
	maxCoalescedDeltaBytes = 64 << 10
	immediateFlushBytes    = 32 << 10
)

func isReasoningDeltaType(t string) bool {
	return t == "reasoning.delta" || t == "reasoning_delta"
}

func isTextDeltaType(t string) bool {
	return t == "text.delta" || t == "text_delta" || t == "assistant_delta" || t == "delta"
}

func isCoalescibleStreamEvent(ev provider.Event) bool {
	switch ev.Type {
	case "reasoning.delta", "reasoning_delta",
		"text.delta", "text_delta", "assistant_delta", "delta",
		"tool.delta", "plan.delta", "usage":
		return true
	default:
		return false
	}
}

func isReasoningOrUsage(ev provider.Event) bool {
	return isReasoningDeltaType(ev.Type) || ev.Type == "usage"
}

func strField(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	if s, ok := m[key].(string); ok {
		return s
	}
	return ""
}

func firstNonEmptyField(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func deltaText(data map[string]any) string {
	if s := strField(data, "text"); s != "" {
		return s
	}
	return strField(data, "delta")
}

func reasoningDeltaBytes(ev provider.Event) int {
	if !isReasoningDeltaType(ev.Type) {
		return 0
	}
	return len(deltaText(ev.Data))
}

func deltaPayloadBytes(ev provider.Event) int {
	if !isCoalescibleStreamEvent(ev) || ev.Type == "usage" {
		return 0
	}
	return len(deltaText(ev.Data))
}

func cloneEventData(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func hasOnlyToolDeltaKeys(m map[string]any) bool {
	for k := range m {
		switch k {
		case "itemId", "id", "delta":
		default:
			return false
		}
	}
	return true
}

func asNonNegInt(v any) (int64, bool) {
	switch n := v.(type) {
	case int:
		return int64(n), n >= 0
	case int64:
		return n, n >= 0
	case float64:
		return int64(n), n >= 0 && float64(int(n)) == n
	default:
		return 0, false
	}
}

func isValidUsageData(data map[string]any) bool {
	if data == nil {
		return false
	}
	used := data["usedTokens"]
	if tokens, ok := data["tokenUsage"].(map[string]any); ok && len(tokens) > 0 {
		last, _ := tokens["last"].(map[string]any)
		used = last["totalTokens"]
	} else if data["used"] != nil {
		used = data["used"]
	}
	_, ok := asNonNegInt(used)
	return ok
}

func mergeProviderEvent(prev, next provider.Event) (provider.Event, bool) {
	if isReasoningDeltaType(prev.Type) && isReasoningDeltaType(next.Type) {
		combined := deltaText(prev.Data) + deltaText(next.Data)
		if len(combined) > maxCoalescedDeltaBytes {
			return provider.Event{}, false
		}
		return provider.Event{
			Type: "reasoning.delta",
			Data: map[string]any{"delta": combined},
		}, true
	}
	if isTextDeltaType(prev.Type) && isTextDeltaType(next.Type) {
		if prev.Data["replace"] == true || next.Data["replace"] == true {
			return provider.Event{}, false
		}
		if strField(prev.Data, "messageId") != strField(next.Data, "messageId") ||
			strField(prev.Data, "itemId") != strField(next.Data, "itemId") ||
			strField(prev.Data, "phase") != strField(next.Data, "phase") {
			return provider.Event{}, false
		}
		combined := deltaText(prev.Data) + deltaText(next.Data)
		if len(combined) > maxCoalescedDeltaBytes {
			return provider.Event{}, false
		}
		data := cloneEventData(prev.Data)
		delete(data, "text")
		data["delta"] = combined
		return provider.Event{Type: "text.delta", Data: data}, true
	}
	if prev.Type == "tool.delta" && next.Type == "tool.delta" {
		prevID := firstNonEmptyField(strField(prev.Data, "itemId"), strField(prev.Data, "id"))
		nextID := firstNonEmptyField(strField(next.Data, "itemId"), strField(next.Data, "id"))
		if prevID == "" || prevID != nextID {
			return provider.Event{}, false
		}
		if !hasOnlyToolDeltaKeys(prev.Data) || !hasOnlyToolDeltaKeys(next.Data) {
			return provider.Event{}, false
		}
		combined := strField(prev.Data, "delta") + strField(next.Data, "delta")
		if len(combined) > maxCoalescedDeltaBytes {
			return provider.Event{}, false
		}
		data := cloneEventData(prev.Data)
		data["delta"] = combined
		return provider.Event{Type: "tool.delta", Data: data}, true
	}
	if prev.Type == "plan.delta" && next.Type == "plan.delta" {
		if prev.Data["replace"] == true || next.Data["replace"] == true {
			return provider.Event{}, false
		}
		prevID := firstNonEmptyField(strField(prev.Data, "itemId"), strField(prev.Data, "id"))
		nextID := firstNonEmptyField(strField(next.Data, "itemId"), strField(next.Data, "id"))
		if prevID != nextID {
			return provider.Event{}, false
		}
		combined := deltaText(prev.Data) + deltaText(next.Data)
		if len(combined) > maxCoalescedDeltaBytes {
			return provider.Event{}, false
		}
		data := cloneEventData(prev.Data)
		delete(data, "text")
		data["delta"] = combined
		return provider.Event{Type: "plan.delta", Data: data}, true
	}
	if prev.Type == "usage" && next.Type == "usage" {
		if isValidUsageData(next.Data) {
			return next, true
		}
		return prev, false
	}
	return provider.Event{}, false
}

func coalesceIntoUnsent(events []SequencedEvent, sentSeq int64, ev provider.Event) ([]SequencedEvent, bool) {
	if !isCoalescibleStreamEvent(ev) {
		return events, false
	}
	for i := len(events) - 1; i >= 0 && events[i].Seq > sentSeq && isCoalescibleStreamEvent(events[i].Event); i-- {
		if ev.Type == "usage" {
			if events[i].Event.Type != "usage" {
				continue
			}
			if merged, ok := mergeProviderEvent(events[i].Event, ev); ok {
				events[i].Event = merged
				return events, true
			}
			continue
		}
		if events[i].Event.Type == "usage" {
			continue
		}
		if merged, ok := mergeProviderEvent(events[i].Event, ev); ok {
			events[i].Event = merged
			return events, true
		}
		break
	}
	return events, false
}

func coalesceWireBatch(raw []SequencedEvent) ([]SequencedEvent, int64) {
	if len(raw) == 0 {
		return nil, 0
	}
	maxSeq := raw[len(raw)-1].Seq
	out := make([]SequencedEvent, 0, len(raw))
	runStart := 0
	for _, item := range raw {
		if !isCoalescibleStreamEvent(item.Event) {
			out = append(out, item)
			runStart = len(out)
			continue
		}
		merged := false
		for i := len(out) - 1; i >= runStart; i-- {
			if item.Event.Type == "usage" {
				if out[i].Event.Type != "usage" {
					continue
				}
				if m, ok := mergeProviderEvent(out[i].Event, item.Event); ok {
					moveMergedToEnd(out, i, SequencedEvent{Seq: item.Seq, Event: m})
					merged = true
					break
				}
				continue
			}
			if out[i].Event.Type == "usage" {
				continue
			}
			if m, ok := mergeProviderEvent(out[i].Event, item.Event); ok {
				moveMergedToEnd(out, i, SequencedEvent{Seq: item.Seq, Event: m})
				merged = true
				break
			}
			break
		}
		if !merged {
			out = append(out, item)
		}
	}
	if len(out) > 0 {
		out[len(out)-1].Seq = maxSeq
	}
	return out, maxSeq
}

func moveMergedToEnd(out []SequencedEvent, idx int, item SequencedEvent) {
	if idx < len(out)-1 {
		copy(out[idx:], out[idx+1:])
	}
	out[len(out)-1] = item
}
