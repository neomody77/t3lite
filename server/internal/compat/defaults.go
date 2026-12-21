// Package compat embeds wire defaults generated from the existing TypeScript contracts.
package compat

import (
	_ "embed"
	"encoding/json"
)

//go:embed default-settings.json
var defaultServerSettingsJSON []byte

// DefaultServerSettingsJSON returns a copy so callers cannot mutate the embedded defaults.
func DefaultServerSettingsJSON() []byte {
	return append([]byte(nil), defaultServerSettingsJSON...)
}

// DefaultServerSettings returns a fresh map on every call, safe to overlay with isolated user settings.
func DefaultServerSettings() map[string]any {
	var settings map[string]any
	if err := json.Unmarshal(defaultServerSettingsJSON, &settings); err != nil {
		panic("invalid embedded contracts default settings: " + err.Error())
	}
	return settings
}
