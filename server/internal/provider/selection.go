package provider

import (
	"encoding/json"
	"strings"
)

// Translate the same manifest metadata used by the existing adapter instead of
// sending product-only effort names or context controls directly to the CLI.
func compileClaudeSelection(req Request, cfg instanceConfig) (Request, []string, error) {
	req.Options = cloneMap(req.Options)
	models := Models("claudeAgent", cfg.raw)
	var selected map[string]any
	for _, model := range models {
		if model["slug"] == req.Model {
			selected = model
			break
		}
	}
	if selected == nil {
		for _, model := range models {
			aliases, _ := model["aliases"].([]any)
			for _, alias := range aliases {
				if alias == req.Model {
					selected = model
					break
				}
			}
			if selected != nil {
				break
			}
		}
	}
	settings := map[string]any{}
	rawEffort := str(req.Options["effort"])
	if rawEffort == "" {
		rawEffort = str(req.Options["reasoningEffort"])
	}
	descriptors, _ := obj(selected["capabilities"])["optionDescriptors"].([]any)
	defaults := map[string]string{}
	for _, value := range descriptors {
		descriptor := obj(value)
		id := str(descriptor["id"])
		if descriptor["type"] == "select" {
			defaults[id] = descriptorChoice(descriptor, str(req.Options[id]))
			if id == "effort" {
				rawEffort = descriptorChoice(descriptor, rawEffort)
			}
		}
		if descriptor["type"] == "boolean" {
			if value, ok := req.Options[id].(bool); ok {
				key := id
				if key == "thinking" {
					key = "alwaysThinkingEnabled"
				}
				if key == "fastMode" || key == "alwaysThinkingEnabled" || key == "ultracode" {
					settings[key] = value
				}
			} else if id == "fastMode" {
				settings[id] = false
			}
		}
		if id == "effort" {
			injected, _ := descriptor["promptInjectedValues"].([]any)
			for _, value := range injected {
				if value == rawEffort {
					req.Prompt += "\n\n" + rawEffort
				}
			}
		}
	}
	if selected == nil {
		if thinking, ok := req.Options["thinking"].(bool); ok {
			settings["alwaysThinkingEnabled"] = thinking
		}
	}
	nativeEffort := rawEffort
	runtime := obj(obj(selected["adapter"])["claudeCode"])
	if value, ok := obj(runtime["effortMap"])[nativeEffort]; ok {
		nativeEffort = str(value)
	}
	delete(req.Options, "reasoningEffort")
	delete(req.Options, "effort")
	if nativeEffort != "" {
		req.Options["effort"] = nativeEffort
	}
	if selected != nil {
		req.Model = str(selected["slug"])
		for option, values := range obj(runtime["modelSuffixes"]) {
			value := str(req.Options[option])
			if value == "" {
				value = defaults[option]
			}
			if suffix := str(obj(values)[value]); suffix != "" && !strings.HasSuffix(req.Model, suffix) {
				req.Model += suffix
			}
		}
		if selected["isCustom"] == true {
			switch req.Model {
			case "opus", "sonnet", "haiku", "fable":
				settings["env"] = map[string]any{"ANTHROPIC_DEFAULT_" + strings.ToUpper(req.Model) + "_MODEL": req.Model}
			}
		}
	}
	if len(settings) == 0 {
		return req, nil, nil
	}
	encoded, err := json.Marshal(settings)
	if err != nil {
		return req, nil, err
	}
	return req, []string{"--settings", string(encoded)}, nil
}
func descriptorChoice(descriptor map[string]any, selection string) string {
	fallback := str(descriptor["currentValue"])
	options, _ := descriptor["options"].([]any)
	for _, value := range options {
		option := obj(value)
		id := str(option["id"])
		if id == selection {
			return id
		}
		if option["isDefault"] == true {
			fallback = id
		}
	}
	return fallback
}
