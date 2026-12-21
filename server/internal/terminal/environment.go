package terminal

import (
	"context"
	"errors"
	"strings"
	"unicode/utf16"
)

func (m *Manager) launchEnvironment(ctx context.Context, p map[string]any) (map[string]string, error) {
	thread, id := stringValue(p, "threadId"), stringValue(p, "terminalId")
	invalid := func() error {
		return &Error{Tag: "TerminalNotRunningError", Category: "invalid_environment", ThreadID: thread, TerminalID: id, Cause: errors.New("invalid terminal environment")}
	}
	input := map[string]string{}
	switch values := p["env"].(type) {
	case map[string]any:
		if len(values) > 128 {
			return nil, invalid()
		}
		for name, v := range values {
			value, ok := v.(string)
			if !ok || !validEnvironment(name, value) || len(name) > 128 || len(utf16.Encode([]rune(value))) > 8192 {
				return nil, invalid()
			}
			input[name] = value
		}
	case map[string]string:
		if len(values) > 128 {
			return nil, invalid()
		}
		for name, value := range values {
			if !validEnvironment(name, value) || len(name) > 128 || len(utf16.Encode([]rune(value))) > 8192 {
				return nil, invalid()
			}
			input[name] = value
		}
	case nil:
	default:
		return nil, invalid()
	}
	providerID := stringValue(p, "providerInstanceId")
	if providerID == "" {
		return input, nil
	}
	unavailable := func() error {
		return &Error{Tag: "TerminalProviderInstanceNotFoundError", Category: "provider_instance_unavailable", ProviderInstanceID: providerID}
	}
	resolver := m.config.ResolveProviderEnvironment
	if resolver == nil {
		return nil, unavailable()
	}
	env, available, err := resolver(ctx, providerID, input)
	if err != nil {
		return nil, &Error{Tag: "TerminalProviderEnvironmentError", Category: "provider_environment_failed", ProviderInstanceID: providerID, Cause: err}
	}
	if !available {
		return nil, unavailable()
	}
	for name, value := range env {
		if !validEnvironment(name, value) {
			return nil, &Error{Tag: "TerminalProviderEnvironmentError", Category: "invalid_provider_environment", ProviderInstanceID: providerID, Cause: errors.New("invalid provider terminal environment")}
		}
	}
	return env, nil
}
func validEnvironment(name, value string) bool {
	return envKey.MatchString(name) && !strings.ContainsRune(value, 0)
}

// Node Buffer.from(text, "latin1") takes one low byte per UTF-16 code unit,
// including both halves of a supplementary code point.
func ptyInput(data string, binary bool) []byte {
	if !binary {
		return []byte(data)
	}
	units := utf16.Encode([]rune(data))
	out := make([]byte, len(units))
	for i, unit := range units {
		out[i] = byte(unit)
	}
	return out
}
