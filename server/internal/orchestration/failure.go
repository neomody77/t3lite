package orchestration

import (
	"strings"
	"t3lite.local/server/internal/store"
)

// runFailure retains structured native failure metadata across the Runner's
// error return; the host bridge already forwards this error without replacing it.
type runFailure struct {
	message string
	failure Object
}

func (err *runFailure) Error() string { return err.message }
func newRunFailure(data Object) *runFailure {
	failure := store.NormalizeProviderFailure(data, Text(data["message"]))
	message := Text(data["message"])
	if strings.TrimSpace(message) == "" {
		message = Text(Obj(data["failure"])["message"])
	}
	if strings.TrimSpace(message) == "" {
		message = Text(failure["message"])
	}
	// Keep the full native failure text until putItem constructs the bounded
	// failure plus its optional full-detail notice in the same transaction.
	if original := Text(Obj(data["failure"])["message"]); strings.TrimSpace(original) != "" {
		failure["message"] = original
	}
	return &runFailure{message: message, failure: failure}
}
