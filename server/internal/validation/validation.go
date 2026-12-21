// Package validation validates RPC JSON payloads without changing or authorizing them.
package validation

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"t3lite.local/server/internal/compat"
)

// Error is a request-payload failure. It is not an authorization failure and must
// not be encoded as EnvironmentAuthorizationError or as a declared RPC Fail.
// Error() deliberately excludes rejected input values, which may contain secrets.
type Error struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	Rule   string `json:"rule"`
	Cause  error  `json:"-"`
}

func (e *Error) Error() string {
	return fmt.Sprintf("invalid RPC payload for %s at %s (%s)", e.Method, e.Path, e.Rule)
}
func (e *Error) Unwrap() error { return e.Cause }

// Validator owns immutable compiled schemas and is safe to reuse across requests.
// Validation does not apply Effect defaults, aliases, transformations or guards.
type Validator struct {
	methods           map[string]*jsonschema.Schema
	support           map[string]*jsonschema.Schema
	contextKinds      map[string]bool
	notificationKinds map[string]bool
}

type supportDocument struct {
	Schemas           map[string]json.RawMessage `json:"schemas"`
	ContextKinds      []string                   `json:"contextKinds"`
	NotificationKinds []string                   `json:"notificationKinds"`
}

type offlineLoader struct{}

func (offlineLoader) Load(uri string) (any, error) {
	return nil, fmt.Errorf("RPC schema is not embedded: %s", uri)
}

// New compiles every source-derived Draft 2020-12 document once, using only
// embedded resources. An unsupported schema fails startup with its exact method.
func New() (*Validator, error) {
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	compiler.UseLoader(offlineLoader{})
	compiler.AssertFormat()
	v := &Validator{methods: map[string]*jsonschema.Schema{}, support: map[string]*jsonschema.Schema{}, contextKinds: map[string]bool{}, notificationKinds: map[string]bool{}}
	var support supportDocument
	if err := json.Unmarshal(compat.RPCPayloadSupportJSON(), &support); err != nil {
		return nil, fmt.Errorf("decode embedded RPC semantic schemas: %w", err)
	}
	compile := func(name string, raw json.RawMessage) (*jsonschema.Schema, error) {
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
		if err != nil {
			return nil, fmt.Errorf("decode RPC schema %s: %w", name, err)
		}
		location := "https://schemas.invalid/rpc/" + url.PathEscape(name) + ".json"
		if err = compiler.AddResource(location, doc); err != nil {
			return nil, fmt.Errorf("register RPC schema %s: %w", name, err)
		}
		schema, err := compiler.Compile(location)
		if err != nil {
			return nil, fmt.Errorf("compile RPC schema %s: %w", name, err)
		}
		return schema, nil
	}
	methods := compat.RPCPayloadSchemas()
	declared := compat.RPCMethods()
	if len(methods) != len(declared) {
		return nil, fmt.Errorf("RPC payload inventory mismatch: %d schemas for %d methods", len(methods), len(declared))
	}
	for name := range declared {
		if _, present := methods[name]; !present {
			return nil, fmt.Errorf("missing RPC payload schema: %s", name)
		}
	}
	names := make([]string, 0, len(methods))
	for name := range methods {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		schema, err := compile(name, methods[name])
		if err != nil {
			return nil, err
		}
		v.methods[name] = schema
	}
	for name, raw := range support.Schemas {
		schema, err := compile("support-"+name, raw)
		if err != nil {
			return nil, err
		}
		v.support[name] = schema
	}
	for _, name := range []string{"accessibility", "knownContextRecord", "knownContextRecordDecoded", "unknownContextRecord", "knownNotificationSource"} {
		if v.support[name] == nil {
			return nil, fmt.Errorf("missing RPC semantic support schema: %s", name)
		}
	}
	if len(support.ContextKinds) == 0 || len(support.NotificationKinds) == 0 {
		return nil, fmt.Errorf("missing RPC semantic discriminator inventory")
	}
	for _, kind := range support.ContextKinds {
		v.contextKinds[kind] = true
	}
	for _, kind := range support.NotificationKinds {
		v.notificationKinds[kind] = true
	}
	return v, nil
}

// Validate checks a JSON-compatible value (map[string]any, []any and JSON scalar
// types), followed by the explicitly implemented runtime filters. Unknown RPCs
// are rejected. The supplied payload is never changed.
func (v *Validator) Validate(method string, payload any) error {
	schema, ok := v.methods[method]
	if !ok {
		return &Error{Method: method, Path: "$", Rule: "unknown_method"}
	}
	if err := schema.Validate(payload); err != nil {
		return &Error{Method: method, Path: "$", Rule: "json_schema", Cause: err}
	}
	if err := v.checkSemantics(method, payload); err != nil {
		if issue, ok := err.(*Error); ok {
			issue.Method = method
			return issue
		}
		return &Error{Method: method, Path: "$", Rule: "semantic_check", Cause: err}
	}
	return nil
}
