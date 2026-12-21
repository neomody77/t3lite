package orchestration

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf16"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"t3lite.local/server/internal/store"
)

const (
	maxOutputSchemaChars = 32_000
	maxOutputBytes       = 256 << 10
	maxOutputDepth       = 32
)

// Without reference expansion, the schema and value node counts bound the
// number of schema/value pairs visited by combinators and collection keywords.
func checkOutputTree(value any, depth int, remaining *int, schema bool) error {
	*remaining--
	if depth > maxOutputDepth || *remaining < 0 {
		return errors.New("outputSchema validation exceeds the depth or node limit")
	}
	switch v := value.(type) {
	case Object:
		for key, child := range v {
			if schema {
				switch key {
				case "$ref", "$dynamicRef", "$recursiveRef":
					return errors.New("outputSchema references are not supported; inline the schema")
				case "$schema":
					if child != "https://json-schema.org/draft/2020-12/schema" {
						return errors.New("outputSchema requires JSON Schema Draft 2020-12")
					}
				}
			}
			if err := checkOutputTree(child, depth+1, remaining, schema); err != nil {
				return err
			}
		}
	case []any:
		for _, child := range v {
			if err := checkOutputTree(child, depth+1, remaining, schema); err != nil {
				return err
			}
		}
	}
	return nil
}

func compileOutputSchema(raw any) (*jsonschema.Schema, error) {
	const resource = "urn:t3:run-output"
	invalid := errors.New("outputSchema must be a usable JSON Schema object")
	schema, ok := raw.(Object)
	if !ok || schema == nil {
		return nil, invalid
	}
	nodes := 512
	if err := checkOutputTree(schema, 0, &nodes, true); err != nil {
		return nil, err
	}
	var encoded bytes.Buffer
	enc := json.NewEncoder(&encoded)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(schema); err != nil {
		return nil, invalid
	}
	// The TypeScript contract counts UTF-16 code units in JSON.stringify(schema).
	size := 0
	for _, r := range strings.TrimSuffix(encoded.String(), "\n") {
		size += utf16.RuneLen(r)
		if size > maxOutputSchemaChars {
			return nil, errors.New("outputSchema exceeds 32000 characters")
		}
	}
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	compiler.UseLoader(jsonschema.SchemeURLLoader{})
	if err := compiler.AddResource(resource, schema); err != nil {
		return nil, invalid
	}
	compiled, err := compiler.Compile(resource)
	if err != nil {
		return nil, invalid
	}
	return compiled, nil
}

func (e *Engine) validateOutputRequest(cmd, selection Object) error {
	raw, declared := cmd["outputSchema"]
	if !declared {
		for _, option := range Arr(selection["options"]) {
			if Obj(option)["id"] == "outputSchema" {
				return errOutputModelOption
			}
		}
		return nil
	}
	id := Text(selection["instanceId"])
	instance := Obj(Obj(e.Settings()["providerInstances"])[id])
	return validateOutputTarget(raw, id, instance, Text(cmd["text"]), Arr(cmd["attachments"]))
}

var errOutputModelOption = errors.New("outputSchema must be declared on the message, not as a model option")

func prepareRunOutput(run Object, req *RunRequest) error {
	raw, ok := run["outputSchema"]
	if !ok {
		if _, option := req.Options["outputSchema"]; option {
			return errOutputModelOption
		}
		return nil
	}
	if err := validateOutputTarget(raw, req.ProviderInstanceID, req.Instance, req.Prompt, req.Attachments); err != nil {
		return err
	}
	req.Options["outputSchema"] = raw
	return nil
}

func validateOutputTarget(raw any, instanceID string, instance Object, prompt string, attachments []any) error {
	driver := Text(instance["driver"])
	if driver == "" {
		driver = instanceID
	}
	if driver != "codex" {
		return errors.New("outputSchema is supported only by Codex")
	}
	if len(attachments) == 0 {
		command := strings.ToLower(strings.TrimSpace(prompt))
		if command == "/compact" || command == "/logout" || command == "/goal" || strings.HasPrefix(command, "/goal ") {
			return errors.New("A command cannot be asked for a result. Ask for it in a message.")
		}
	}
	_, err := compileOutputSchema(raw)
	return err
}

func finishRunOutput(tx *store.Tx, p, run Object) error {
	raw, ok := run["outputSchema"]
	if !ok || run["output"] != nil {
		return nil
	}
	var text string
	items := Arr(p["turnItems"])
	for i := len(items) - 1; i >= 0; i-- {
		item := Obj(items[i])
		if item["runId"] == run["id"] && item["type"] == "assistant_message" && item["phase"] == "final_answer" {
			text = Text(item["text"])
			break
		}
	}
	if len(text) > maxOutputBytes {
		return errors.New("outputSchema result exceeds 256 KiB")
	}
	var value any
	if json.Unmarshal([]byte(text), &value) != nil {
		return errors.New("outputSchema requires a final answer containing valid JSON")
	}
	nodes := 4096
	if err := checkOutputTree(value, 0, &nodes, false); err != nil {
		return err
	}
	schema, err := compileOutputSchema(raw)
	if err != nil {
		return err
	}
	if schema.Validate(value) != nil {
		return errors.New("the final answer does not match outputSchema")
	}
	output := Object{"value": value, "submittedAt": Now()}
	if err := emit(tx, Text(run["threadId"]), "run.output-submitted", Object{"runId": run["id"], "output": output}); err != nil {
		return err
	}
	run["output"] = output
	return nil
}
