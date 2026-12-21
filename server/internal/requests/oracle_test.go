package requests

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type inputFixture struct {
	Method     string `json:"method"`
	Input      Object `json:"input"`
	Normalized Object `json:"normalized,omitempty"`
	Valid      bool   `json:"valid"`
}
type resultFixture struct {
	Method string `json:"method"`
	Error  Object `json:"error,omitempty"`
	Value  any    `json:"value"`
}

func TestRequestAnswerTypeScriptOracle(t *testing.T) {
	if os.Getenv("T3LITE_TS_ORACLE") != "1" {
		t.Skip("set T3LITE_TS_ORACLE=1 for actual current request answer codecs")
	}
	inputs := []inputFixture{}
	for _, answer := range []Object{
		{"type": "save", "secret": "  synthetic single value \n"},
		{"type": "save", "values": Object{"email": " fixture@example.invalid ", "token": " fixture token "}},
		{"type": "save", "values": Object{}},
		{"type": "save", "secret": "synthetic first", "values": Object{"token": "synthetic second"}},
		{"type": "save", "secret": " ", "values": Object{"token": "synthetic fallback"}},
		{"type": "decline", "secret": "synthetic ignored"},
		{"type": "reference", "reference": Object{"provider": " fixture ", "reference": " fixture://path ", "value": "synthetic ignored"}},
		{"type": "save", "secret": string(rune(0xfeff)) + "synthetic trim" + string(rune(0xfeff))},
		{"type": "save", "secret": "\u0085synthetic preserve\u0085"},
		{"type": "save", "secret": "first\nsecond"},
		{"type": "save", "value": "synthetic wrong-field"},
		{"type": "save", "Secret": "synthetic wrong-case"},
		{"type": "save", "secret": " \n\t"},
		{"type": "save", "values": Object{"token": nil}},
		{"type": "reference", "reference": Object{"provider": "invalid/provider", "reference": "fixture://path"}},
		{"type": "reference", "reference": Object{"provider": "fixture", "reference": "first\nsecond"}},
		{"type": "other"},
	} {
		p := secretPayload(answer)
		p["threadId"] = " thread "
		p["turnItemId"] = " turn-item:secret-request:fixture "
		p["secret"] = "synthetic ignored top level"
		normalized, e := Decode("secrets.answerRequest", p)
		inputs = append(inputs, inputFixture{Method: "secrets.answerRequest", Input: p, Normalized: normalized, Valid: e == nil})
	}
	for _, p := range []Object{feedbackPayload("send", true), feedbackPayload("decline", false), {"threadId": " thread ", "turnItemId": " feedback ", "answer": "send"}, {"threadId": "thread", "turnItemId": "feedback", "answer": "send", "includeConversation": nil}, {"threadId": "thread", "turnItemId": "feedback", "answer": "send", "includeConversation": "yes"}, {"threadId": "thread", "turnItemId": "feedback", "answer": "save"}} {
		normalized, e := Decode("agentFeedback.answerRequest", p)
		inputs = append(inputs, inputFixture{Method: "agentFeedback.answerRequest", Input: p, Normalized: normalized, Valid: e == nil})
	}
	results := []resultFixture{}
	s, _ := fixtureService(t)
	add := func(method string, p Object) {
		_, handled, e := s.Dispatch(t.Context(), method, p)
		if !handled {
			t.Fatal("fixture method not handled")
		}
		f := resultFixture{Method: method}
		if e != nil {
			var typed *Error
			if !errors.As(e, &typed) {
				t.Fatal("untyped fixture failure")
			}
			f.Error = typed.Wire()
		}
		results = append(results, f)
	}
	p := secretPayload(Object{"type": "decline"})
	p["turnItemId"] = "unknown"
	add("secrets.answerRequest", p)
	add("secrets.answerRequest", secretPayload(Object{"type": "save", "secret": "synthetic stored"}))
	add("secrets.answerRequest", secretPayload(Object{"type": "save", "secret": "synthetic duplicate"}))
	add("agentFeedback.answerRequest", feedbackPayload("send", false))
	add("agentFeedback.answerRequest", feedbackPayload("decline", false))
	add("agentFeedback.answerRequest", feedbackPayload("decline", false))
	for _, reason := range []string{"load_failed", "not_found", "already_answered", "fields_mismatch", "agent_stopped", "store_failed", "record_failed", "invalid_ref", "read_failed", "ref_unavailable", "ref_expired", "consume_failed", "not_a_file_request"} {
		results = append(results, resultFixture{Method: "secrets.answerRequest", Error: (&Error{Tag: "SecretRequestError", Reason: reason}).Wire()})
	}
	results = append(results, resultFixture{Method: "secrets.answerRequest", Error: (&Error{Tag: "SecretRequestError", Reason: "reference_unreadable", Provider: "Fixture provider"}).Wire()})
	for _, reason := range []string{"load_failed", "not_found", "already_answered", "feedback_off", "record_failed"} {
		results = append(results, resultFixture{Method: "agentFeedback.answerRequest", Error: (&Error{Tag: "AgentFeedbackRequestError", Reason: reason}).Wire()})
	}
	data := Object{"inputs": inputs, "results": results}
	b, e := json.MarshalIndent(data, "", "  ")
	if e != nil {
		t.Fatal(e)
	}
	path := os.Getenv("T3LITE_RETAINED_ANSWERS_FIXTURES")
	if path == "" {
		path = filepath.Join(t.TempDir(), "fixtures.json")
	}
	if e = os.WriteFile(path, b, 0600); e != nil {
		t.Fatal(e)
	}
	_, source, _, _ := runtime.Caller(0)
	directory := filepath.Dir(source)
	command := exec.Command("node", filepath.Join(directory, "testdata", "oracle.mjs"), path)
	command.Dir = filepath.Clean(filepath.Join(directory, "..", "..", "..", "clients", "web"))
	output, e := command.CombinedOutput()
	if e != nil {
		t.Fatalf("request answer oracle failed: %v\n%s", e, output)
	}
	t.Log(strings.TrimSpace(string(output)))
}
