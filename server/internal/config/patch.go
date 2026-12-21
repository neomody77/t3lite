package config

func object(v any) Object {
	x, _ := v.(map[string]any)
	if x == nil {
		return Object{}
	}
	return x
}
func array(v any) []any {
	x, _ := v.([]any)
	if x == nil {
		return []any{}
	}
	return x
}

func idleCompaction(settings Object) string {
	if mode, ok := settings["idleCompaction"].(string); ok {
		return mode
	}
	if mode, ok := settings["compactIdleThreads"].(string); ok {
		return mode
	}
	if settings["compactIdleThreads"] == true {
		return "beforeCacheExpires"
	}
	return "onReturn"
}

func normalizeIdleCompaction(settings Object, mode string) {
	settings["idleCompaction"] = mode
	settings["compactIdleThreads"] = mode == "beforeCacheExpires"
}

// Picker edits apply to the value under the settings lock, so concurrent clients do not undo one another.
func applyPatch(current, patch Object) {
	mode := idleCompaction(current)
	if explicit, ok := patch["idleCompaction"].(string); ok {
		mode = explicit
	} else if legacy, ok := patch["compactIdleThreads"]; ok {
		if legacyMode, ok := legacy.(string); ok {
			mode = legacyMode
		} else if legacy == true {
			mode = "beforeCacheExpires"
		} else if mode != "off" {
			mode = "onReturn"
		}
	}
	ordinary := clone(patch)
	for _, key := range []string{"migrateModelPreferences", "setModelFavorites", "setModelsHidden", "setProviderModelOrder", "providerModelPreferences", "usageLimitSources", "textGenerators", "secretProviders", "sourceControlHosts", "usagePriceOverrides", "usageModelAliases", "projectSettingsOverrides"} {
		delete(ordinary, key)
	}
	merge(current, ordinary)
	normalizeIdleCompaction(current, mode)
	migration := object(patch["migrateModelPreferences"])
	if current["favorites"] == nil && migration["favorites"] != nil {
		current["favorites"] = migration["favorites"]
	}
	if v, ok := patch["providerModelPreferences"]; ok {
		current["providerModelPreferences"] = v
	} else if current["providerModelPreferences"] == nil && migration["providerModelPreferences"] != nil {
		current["providerModelPreferences"] = migration["providerModelPreferences"]
	}
	if changes, ok := patch["setModelFavorites"]; ok {
		favorites := array(current["favorites"])
		for _, value := range array(changes) {
			change := object(value)
			next := []any{}
			exists := false
			for _, v := range favorites {
				favorite := object(v)
				same := favorite["provider"] == change["provider"] && favorite["model"] == change["model"]
				if same {
					exists = true
				}
				if !same || change["favorite"] == true {
					next = append(next, v)
				}
			}
			if change["favorite"] == true && !exists {
				next = append(next, Object{"provider": change["provider"], "model": change["model"]})
			}
			favorites = next
		}
		current["favorites"] = favorites
	}
	if changes, ok := patch["setModelsHidden"]; ok && len(array(changes)) > 0 {
		preferences := object(current["providerModelPreferences"])
		for _, v := range array(changes) {
			change := object(v)
			id, _ := change["provider"].(string)
			entry := object(preferences[id])
			if entry["modelOrder"] == nil {
				entry["modelOrder"] = []any{}
			}
			hidden := []any{}
			for _, m := range array(entry["hiddenModels"]) {
				if m != change["model"] {
					hidden = append(hidden, m)
				}
			}
			if change["hidden"] == true {
				hidden = append(hidden, change["model"])
			}
			entry["hiddenModels"] = hidden
			preferences[id] = entry
		}
		current["providerModelPreferences"] = preferences
	}
	if order, ok := patch["setProviderModelOrder"]; ok {
		change := object(order)
		id, _ := change["provider"].(string)
		preferences := object(current["providerModelPreferences"])
		entry := object(preferences[id])
		if entry["hiddenModels"] == nil {
			entry["hiddenModels"] = []any{}
		}
		entry["modelOrder"] = array(change["modelOrder"])
		preferences[id] = entry
		current["providerModelPreferences"] = preferences
	}
	for _, key := range []string{"usageLimitSources", "textGenerators", "secretProviders", "sourceControlHosts", "usagePriceOverrides", "usageModelAliases", "projectSettingsOverrides"} {
		if updates, ok := patch[key]; ok {
			entries := object(current[key])
			for id, v := range object(updates) {
				if v == nil {
					delete(entries, id)
				} else {
					entries[id] = v
				}
			}
			current[key] = entries
		}
	}
}
