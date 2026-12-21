package orchestration

import (
	"errors"
	"strings"
	"unicode"
)

// Provider adapters deliberately separate optional notifications, retry warnings
// and foreign-child events from parent turn/error/control events. These three
// extension envelopes are nonterminal, not successful completion signals. Do not
// put their raw params into projections, domain events or failure diagnostics.
func validateProviderExtension(p Object, event RunEvent) error {
	data := event.Data
	if data == nil {
		return errors.New("malformed provider extension envelope")
	}
	if extensionControlIdentity(data) {
		return errors.New("provider control request requires explicit mapping")
	}
	switch event.Type {
	case "provider.warning":
		if retry, ok := data["willRetry"].(bool); ok && retry {
			return nil
		}
		if data["type"] == "rate_limit_event" {
			return nil
		}
		return errors.New("non-retry provider warning requires explicit failure mapping")
	case "provider.child_event":
		if parent, ok := data["parent_tool_use_id"].(string); ok && parent != "" {
			if data["type"] == "control_request" {
				return errors.New("child control request requires explicit mapping")
			}
			return nil
		}
		method, ok := data["method"].(string)
		params, shape := data["params"].(map[string]any)
		parent := Text(p["nativeResumeId"])
		child := Text(params["threadId"])
		if !ok || strings.TrimSpace(method) == "" || !shape || parent == "" || child == "" || parent == child {
			return errors.New("malformed provider child notification envelope")
		}
		if extensionControlIdentity(params) || criticalControlMethod(method) {
			return errors.New("child control request requires explicit mapping")
		}
		// A foreign child's error/completion is not the parent's terminal result.
		// Native control requests bypass adapter child filtering and stay mapped.
		return nil
	case "provider.notification":
		if raw, exists := data["method"]; exists {
			method, ok := raw.(string)
			params, shape := data["params"].(map[string]any)
			if !ok || strings.TrimSpace(method) == "" || !shape {
				return errors.New("malformed provider notification envelope")
			}
			// Unknown notification params are opaque. An error/status field in
			// telemetry does not establish a terminal result for this run.
			if criticalNotificationMethod(method) || extensionControlIdentity(params) {
				return errors.New("critical provider notification requires explicit mapping")
			}
			return nil
		}
		kind, _ := data["type"].(string)
		if data["is_error"] == true {
			return errors.New("critical provider notification requires explicit mapping")
		}
		switch kind {
		case "system":
			if subtype, exists := data["subtype"]; exists {
				label, ok := subtype.(string)
				if !ok {
					return errors.New("malformed provider system notification")
				}
				if criticalNotificationMethod(label) {
					return errors.New("critical provider system notification requires explicit mapping")
				}
			}
			return nil
		case "tool_progress", "tool_use_summary":
			return nil
		default:
			return errors.New("unsupported provider notification envelope")
		}
	}
	return errors.New("unsupported provider extension class")
}

func extensionControlIdentity(data Object) bool {
	for _, key := range []string{"requestId", "request_id"} {
		if value, exists := data[key]; exists && value != nil && value != "" {
			return true
		}
	}
	return false
}
func criticalControlMethod(method string) bool {
	label := strings.ToLower(method)
	for _, token := range []string{"requestapproval", "requestuserinput", "elicitation", "requestsecret", "control_request", "secret.request", "secret/request"} {
		if strings.Contains(label, token) {
			return true
		}
	}
	return false
}
func criticalNotificationMethod(method string) bool {
	label := strings.ToLower(strings.TrimSpace(method))
	if criticalControlMethod(label) {
		return true
	}
	switch label {
	case "turn/started", "turn/completed", "turn/interrupted", "item/started", "item/completed", "item/agentmessage/delta", "item/reasoning/textdelta", "item/reasoning/summarytextdelta", "item/commandexecution/outputdelta", "item/filechange/outputdelta", "item/mcptoolcall/progress":
		return true
	}
	for _, token := range strings.FieldsFunc(label, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		switch token {
		case "error", "failed", "failure", "approval", "secret", "secrets", "control", "toolcall", "tooluse":
			return true
		}
	}
	for _, token := range []string{"tool_call", "tool_use", "tool/call", "tool/use"} {
		if strings.Contains(label, token) {
			return true
		}
	}
	return false
}
