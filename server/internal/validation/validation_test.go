package validation

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"

	"t3lite.local/server/internal/compat"
)

var testValidator = sync.OnceValues(New)

func TestCompiledPayloadSchemas(t *testing.T) {
	v, err := testValidator()
	if err != nil {
		t.Fatal(err)
	}
	if len(v.methods) != len(compat.RPCPayloadSchemas()) {
		t.Fatal("not all declared RPC schemas were compiled")
	}
	for _, payload := range []any{map[string]any{}, float64(1), "fixture", []any{}} {
		if err := v.Validate("server.probe", payload); err != nil {
			t.Fatalf("empty Effect Struct accepts non-null JSON values: %v", err)
		}
	}
	if err := v.Validate("terminal.write", map[string]any{"threadId": "compat-thread", "data": "fixture"}); err == nil {
		t.Fatal("required terminalId was not enforced")
	}
	if err := v.Validate("server.probe", nil); err == nil {
		t.Fatal("empty Effect Struct rejects null")
	}
	var payloadError *Error
	if err := v.Validate("compat.undeclared", map[string]any{}); !errors.As(err, &payloadError) || payloadError.Rule != "unknown_method" {
		t.Fatalf("unknown method was not rejected with payload error: %v", err)
	}
}

func TestOriginalContractFixtures(t *testing.T) {
	v, err := testValidator()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile("testdata/original-contract-fixtures.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixtures []struct {
		Name       string `json:"name"`
		Method     string `json:"method"`
		Payload    any    `json:"payload"`
		Expansions []struct {
			Path   []any  `json:"path"`
			Value  any    `json:"value"`
			String string `json:"string"`
			Repeat int    `json:"repeat"`
		} `json:"expansions"`
		Accepted bool `json:"acceptedByOriginalContract"`
	}
	if err := json.Unmarshal(data, &fixtures); err != nil {
		t.Fatal(err)
	}
	for _, fixture := range fixtures {
		t.Run(fixture.Name, func(t *testing.T) {
			t.Parallel()
			for _, expansion := range fixture.Expansions {
				parent := fixture.Payload
				for _, part := range expansion.Path[:len(expansion.Path)-1] {
					if key, ok := part.(string); ok {
						parent = parent.(map[string]any)[key]
					} else {
						parent = parent.([]any)[int(part.(float64))]
					}
				}
				var value any
				if expansion.String != "" {
					value = strings.Repeat(expansion.String, expansion.Repeat)
				} else {
					items := make([]any, expansion.Repeat)
					for i := range items {
						items[i] = expansion.Value
					}
					value = items
				}
				last := expansion.Path[len(expansion.Path)-1]
				if key, ok := last.(string); ok {
					parent.(map[string]any)[key] = value
				} else {
					parent.([]any)[int(last.(float64))] = value
				}
			}
			before, _ := json.Marshal(fixture.Payload)
			err := v.Validate(fixture.Method, fixture.Payload)
			if (err == nil) != fixture.Accepted {
				t.Fatalf("source contract accepted=%t, Go result=%v", fixture.Accepted, err)
			}
			after, _ := json.Marshal(fixture.Payload)
			if string(before) != string(after) {
				t.Fatal("validation changed the supplied payload")
			}
			if err != nil {
				var payloadError *Error
				if !errors.As(err, &payloadError) {
					t.Fatalf("expected independent payload error, got %T", err)
				}
			}
		})
	}
}
