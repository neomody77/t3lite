package disabled

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"
)

func wireError(t *testing.T, err error) map[string]any {
	t.Helper()
	var typed interface{ Wire() map[string]any }
	if !errors.As(err, &typed) {
		t.Fatalf("expected a typed wire error, got %v", err)
	}
	return typed.Wire()
}

func TestDispatchRefusesOnlyExplicitDisabledMethods(t *testing.T) {
	for _, method := range []string{
		"issues.linkedThreads", "pullRequests.linkedThreads", "pullRequests.futureMethod",
		"issues.futureMethod", "device.futureMethod", "workflows.futureMethod", "scheduledTasks.futureMethod",
		"sourceControl.lookupRepository",
		"git.resolvePullRequest", "git.preparePullRequestThread", "vcs.init", "guestShare.create",
		"assets.createUrl", "assets.persistChatAttachments", "projects.readFile", "terminal.attach",
		"preview.futureMethod", "mcpApps.futureMethod", "projectClone.futureMethod", "cloud.futureMethod",
		"subscribeAuthAccess", "peerLinks.list", "peerLinks.subscribeThread",
	} {
		t.Run(method, func(t *testing.T) {
			result, handled, err := Unary(method, nil)
			if result != nil || handled || err != nil {
				t.Fatalf("live or unknown method was intercepted: %v, %v, %v", result, handled, err)
			}
			initial, handled, err := Stream(method, nil)
			if initial != nil || handled || err != nil {
				t.Fatalf("live or unknown stream was intercepted: %v, %v, %v", initial, handled, err)
			}
		})
	}
}

func TestSourceControlSignInPreservesRequestIdentity(t *testing.T) {
	for _, method := range []string{"sourceControl.signInStart", "sourceControl.signInWait", "sourceControl.signInCancel"} {
		for _, provider := range []string{"github", "gitlab"} {
			_, handled, err := Unary(method, map[string]any{"provider": provider, "host": "forge.example"})
			if !handled {
				t.Fatalf("%s was not handled", method)
			}
			want := map[string]any{"_tag": "SourceControlSignInError", "provider": provider, "host": "forge.example", "reason": "unsupported", "detail": signInDetail}
			if got := wireError(t, err); !reflect.DeepEqual(got, want) {
				t.Fatalf("%s: got %#v, want %#v", method, got, want)
			}
		}
	}
}

func TestDeviceInspectionIsAvailableWithoutMutation(t *testing.T) {
	for _, payload := range []map[string]any{
		{"inspectOnly": true},
		{"inspectOnly": true, "retryHostId": "ignored-for-inspection"},
	} {
		result, handled, err := Unary("device.list", payload)
		if !handled || err != nil || !reflect.DeepEqual(result, deviceState()) {
			t.Fatalf("inspection: got %#v, %v, %v", result, handled, err)
		}
	}
	for _, payload := range []map[string]any{
		nil,
		{"inspectOnly": false},
		{"inspectOnly": true, "updateTool": "hub"},
		{"inspectOnly": true, "updateTool": "agent"},
		{"retryHostId": "host"},
	} {
		_, handled, err := Unary("device.list", payload)
		if !handled || wireError(t, err)["_tag"] != "DeviceOperationError" {
			t.Fatalf("mutation: got %v, %v", handled, err)
		}
	}
}

func TestStreamsPreserveNeverInitialAndFailureDistinctions(t *testing.T) {
	for _, method := range streamMethods {
		t.Run(method, func(t *testing.T) {
			initial, handled, err := Stream(method, nil)
			if !handled {
				t.Fatal("missing stream handler")
			}
			switch method {
			case "scheduledTasks.subscribe":
				if len(initial) != 0 || wireError(t, err)["_tag"] != "ScheduledTaskError" {
					t.Fatalf("scheduled subscription must fail before any chunk: %v, %v", initial, err)
				}
			case "pullRequests.subscribeRefreshes", "pullRequests.subscribeLinkedThreadRefreshes":
				if len(initial) != 0 || err != nil {
					t.Fatalf("never stream emitted a value or failed: %v, %v", initial, err)
				}
			default:
				if len(initial) != 1 || err != nil {
					t.Fatalf("expected one initial value followed by never: %v, %v", initial, err)
				}
			}
			if _, handled, _ := Unary(method, nil); handled {
				t.Fatal("stream incorrectly registered as unary")
			}
		})
	}
}

func TestReturnedResultsDoNotShareMutableState(t *testing.T) {
	initial, _, _ := Stream("subscribeDeviceState", nil)
	initial[0].(map[string]any)["hostStatus"] = "ready"
	initial[0].(map[string]any)["hostStatuses"].(map[string]any)["host"] = "ready"
	fresh, _, _ := Stream("subscribeDeviceState", nil)
	if !reflect.DeepEqual(fresh[0], deviceState()) {
		t.Fatal("device snapshot was changed by another request")
	}
	_, _, err := Unary("device.close", nil)
	first := wireError(t, err)
	first["reason"] = "changed"
	if wireError(t, err)["reason"] != "hub_rejected" {
		t.Fatal("Wire exposed mutable error fields")
	}
}

func TestVoidAndNegativeSuccesses(t *testing.T) {
	for _, method := range []string{"pullRequests.invalidate", "preview.clearProfile", "preview.reportProfiles"} {
		result, handled, err := Unary(method, nil)
		if !handled || err != nil || result != nil {
			t.Fatalf("%s: expected void, got %v, %v, %v", method, result, handled, err)
		}
		encoded, err := json.Marshal(result)
		if err != nil || string(encoded) != "null" {
			t.Fatalf("%s: void must encode to null", method)
		}
	}
	for _, method := range []string{"sourceControl.star", "sourceControl.starred"} {
		result, handled, err := Unary(method, nil)
		if !handled || err != nil || result != false {
			t.Fatalf("%s: expected false, got %v, %v, %v", method, result, handled, err)
		}
	}
}

func TestMethodsAreCompleteSortedAndIndependent(t *testing.T) {
	methods := Methods()
	if !sort.StringsAreSorted(methods) || len(methods) != len(unaryMethods)+len(streamMethods)+len(closureUnaryMethods)+len(closureStreamMethods) {
		t.Fatalf("invalid method list: %v", methods)
	}
	seen := map[string]bool{}
	for _, method := range methods {
		if seen[method] {
			t.Fatalf("duplicate method %s", method)
		}
		seen[method] = true
		_, unary, _ := Unary(method, nil)
		_, stream, _ := Stream(method, nil)
		if unary == stream {
			t.Fatalf("%s must have exactly one dispatch mode", method)
		}
	}
	methods[0] = "changed"
	if Methods()[0] == "changed" {
		t.Fatal("caller changed method registry")
	}
}

type oracleFixture struct {
	Method  string         `json:"method"`
	Mode    string         `json:"mode"`
	Payload map[string]any `json:"payload"`
	Value   any            `json:"value"`
	Initial []any          `json:"initial"`
	Error   map[string]any `json:"error"`
	Never   bool           `json:"never"`
}

func legacyMethods() []string {
	methods := make([]string, 0, len(unaryMethods)+len(streamMethods))
	for method := range unaryMethods {
		methods = append(methods, method)
	}
	methods = append(methods, streamMethods...)
	sort.Strings(methods)
	return methods
}

func fixtures(t *testing.T) []oracleFixture {
	t.Helper()
	var fixtures []oracleFixture
	for _, method := range legacyMethods() {
		payload := map[string]any{"provider": "github", "host": "forge.example"}
		fixture := oracleFixture{Method: method, Payload: payload, Initial: []any{}}
		result, handled, err := Unary(method, payload)
		if handled {
			fixture.Mode, fixture.Value = "unary", result
		} else {
			fixture.Mode = "stream"
			initial, streamHandled, streamErr := Stream(method, payload)
			if !streamHandled {
				t.Fatalf("missing handler: %s", method)
			}
			err = streamErr
			fixture.Never = err == nil
			if initial != nil {
				fixture.Initial = initial
			}
		}
		if err != nil {
			fixture.Error = wireError(t, err)
		}
		fixtures = append(fixtures, fixture)
	}
	for _, payload := range []map[string]any{
		{"inspectOnly": true},
		{"inspectOnly": true, "retryHostId": "host-test"},
		{"inspectOnly": true, "updateTool": "hub"},
	} {
		value, _, err := Unary("device.list", payload)
		fixture := oracleFixture{Method: "device.list", Mode: "unary", Payload: payload, Value: value, Initial: []any{}}
		if err != nil {
			fixture.Error = wireError(t, err)
		}
		fixtures = append(fixtures, fixture)
	}
	return fixtures
}

// Run with T3LITE_TS_ORACLE=1 from a checkout with the TS server dependencies.
// This optional integration check imports contracts only; it starts no service.
func TestTypeScriptContractOracle(t *testing.T) {
	if os.Getenv("T3LITE_TS_ORACLE") != "1" {
		t.Skip("set T3LITE_TS_ORACLE=1 to validate against the current TS WsRpcGroup")
	}
	_, source, _, _ := runtime.Caller(0)
	directory := filepath.Dir(source)
	serverDirectory := filepath.Clean(filepath.Join(directory, "..", "..", "..", "clients", "web"))
	fixturePath := os.Getenv("T3LITE_DISABLED_FIXTURES")
	if fixturePath == "" {
		fixturePath = filepath.Join(t.TempDir(), "disabled-fixtures.json")
	}
	encoded, err := json.Marshal(fixtures(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fixturePath, encoded, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "node", filepath.Join(directory, "testdata", "oracle.mjs"), fixturePath)
	command.Dir = serverDirectory
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("TS RPC oracle: %v\n%s", err, output)
	}
	t.Log(strings.TrimSpace(string(output)))
}
