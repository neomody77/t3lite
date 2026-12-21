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

func TestBrowserClosureDoesNotCreateSessionsOrClaimAuthorizationFailure(t *testing.T) {
	for _, payload := range []map[string]any{
		{"threadId": "thread-fixture"},
		{"threadId": "thread-fixture", "runtime": "server", "url": "http://localhost:5173"},
		{"threadId": "thread-fixture", "runtime": "desktop", "url": "https://example.invalid"},
	} {
		value, handled, err := Unary("preview.open", payload)
		var defect interface{ RPCDefect() map[string]any }
		if !handled || value != nil || !errors.As(err, &defect) {
			t.Fatalf("open must refuse without creating a tab: %v, %v, %v", value, handled, err)
		}
		if _, ok := err.(interface{ Wire() map[string]any }); ok {
			t.Fatal("preview.open invented a typed RPC failure")
		}
		d := defect.RPCDefect()
		if d["name"] != "FeatureUnavailable" || d["message"] != browserDetail {
			t.Fatal(d)
		}
	}
	for _, method := range []string{"preview.resize", "preview.adjust", "preview.reportStatus"} {
		_, handled, err := Unary(method, map[string]any{"threadId": "thread-fixture", "tabId": "tab-fixture"})
		want := map[string]any{"_tag": "PreviewSessionLookupError", "threadId": "thread-fixture", "tabId": "tab-fixture"}
		if !handled || !reflect.DeepEqual(wireError(t, err), want) {
			t.Fatalf("%s: %v", method, err)
		}
	}
	first, _, err := Unary("preview.list", map[string]any{"threadId": "thread-one"})
	if err != nil {
		t.Fatal(err)
	}
	state := first.(map[string]any)
	epoch := state["serverEpoch"]
	if len(state["sessions"].([]any)) != 0 || state["revision"] != 0 || epoch == "" {
		t.Fatal(state)
	}
	state["sessions"] = []any{map[string]any{"tabId": "invented"}}
	state["revision"] = 1
	second, _, _ := Unary("preview.list", map[string]any{"threadId": "thread-two"})
	if result := second.(map[string]any); result["serverEpoch"] != epoch || len(result["sessions"].([]any)) != 0 || result["revision"] != 0 {
		t.Fatal(result)
	}
	if result, handled, err := Unary("preview.close", map[string]any{"threadId": "thread-fixture", "tabId": "unknown"}); !handled || result != nil || err != nil {
		t.Fatalf("closing no tab is idempotent: %v, %v, %v", result, handled, err)
	}
}

func TestClosureStreamValuesAreArraysOrObjectsWithoutFakeEvents(t *testing.T) {
	initial, handled, err := Stream("subscribeProjectClones", nil)
	if !handled || err != nil || len(initial) != 1 {
		t.Fatalf("clone snapshot: %v, %v, %v", initial, handled, err)
	}
	clones, ok := initial[0].([]any)
	if !ok || len(clones) != 0 {
		t.Fatalf("clone-list value must be an empty array: %#v", initial[0])
	}
	raw, _ := json.Marshal(initial)
	if string(raw) != "[[]]" {
		t.Fatal(string(raw))
	}
	if initial, handled, err := Stream("subscribePreviewEvents", nil); !handled || err != nil || len(initial) != 0 {
		t.Fatal("empty browser manager must emit no events")
	}
	initial, handled, err = Stream("subscribeDiscoveredLocalServers", map[string]any{"configuredUrls": []any{"http://localhost:5173"}})
	if !handled || err != nil || len(initial) != 1 {
		t.Fatalf("discovery: %v, %v, %v", initial, handled, err)
	}
	discovery := initial[0].(map[string]any)
	if len(discovery["servers"].([]any)) != 0 || discovery["configuredUrlProbing"] != nil {
		t.Fatal(discovery)
	}
	if _, err := time.Parse(time.RFC3339Nano, discovery["scannedAt"].(string)); err != nil {
		t.Fatal(err)
	}
	initial, handled, err = Stream("cloud.installRelayClient", nil)
	if !handled || len(initial) != 0 || wireError(t, err)["reason"] != "managed_by_policy" {
		t.Fatalf("relay install must fail without progress: %v, %v", initial, err)
	}
}

func TestInactiveCloneActionsDoNotClaimWorkWasStartedOrCancelled(t *testing.T) {
	for _, method := range []string{"projectClone.cancel", "projectClone.retry"} {
		value, handled, err := Unary(method, map[string]any{"projectId": "project-fixture"})
		if !handled || err != nil || !reflect.DeepEqual(value, map[string]any{"applied": false}) {
			t.Fatalf("%s: %v, %v, %v", method, value, handled, err)
		}
	}
	for _, method := range []string{"sourceControl.cloneRepository", "sourceControl.publishRepository", "projectClone.start"} {
		_, handled, err := Unary(method, map[string]any{"provider": "gitlab"})
		wire := wireError(t, err)
		if !handled || wire["_tag"] != "SourceControlRepositoryError" || wire["provider"] != "gitlab" {
			t.Fatalf("%s: %v", method, wire)
		}
	}
}

func TestExistingDeviceSurfaceRemainsEntirelyInert(t *testing.T) {
	for _, method := range []string{"device.testHost", "device.list", "device.configure", "device.open", "device.close", "device.shutdown", "device.detail", "device.action"} {
		_, handled, err := Unary(method, map[string]any{})
		want := map[string]any{"_tag": "DeviceOperationError", "operation": "unsupported", "reason": "hub_rejected", "cause": deviceDetail}
		if !handled || !reflect.DeepEqual(wireError(t, err), want) {
			t.Fatalf("%s: %v", method, err)
		}
	}
	for method, tag := range map[string]string{"device.easAccount": "DeviceEasAccountError", "device.simlockIdentity": "DeviceSimlockIdentityError"} {
		_, _, err := Unary(method, nil)
		if !reflect.DeepEqual(wireError(t, err), map[string]any{"_tag": tag, "reason": deviceDetail}) {
			t.Fatal(method, err)
		}
	}
	state := deviceState()
	if state["hostStatus"] != "disabled" || len(state["hosts"].([]any)) != 0 || len(state["devices"].([]any)) != 0 || len(state["sessions"].([]any)) != 0 || state["agentAccessEnabled"] != false {
		t.Fatal(state)
	}
}

func closurePayload(method string) map[string]any {
	switch method {
	case "sourceControl.cloneRepository":
		return map[string]any{"provider": "github", "remoteUrl": "https://example.invalid/repository.git", "destinationPath": "/tmp/disabled-clone"}
	case "sourceControl.publishRepository":
		return map[string]any{"cwd": "/tmp/disabled-repository", "provider": "github", "repository": "owner/repository", "visibility": "private"}
	case "projectClone.start":
		return map[string]any{"projectId": "project-fixture", "title": "Fixture", "createdAt": "2026-01-01T00:00:00Z", "provider": "github", "destinationPath": "/tmp/disabled-clone", "remoteUrl": "https://example.invalid/repository.git"}
	case "projectClone.cancel", "projectClone.retry":
		return map[string]any{"projectId": "project-fixture"}
	case "mcpApps.callTool":
		return map[string]any{"threadId": "thread-fixture", "itemId": "item-fixture", "name": "fixture_tool", "arguments": map[string]any{}}
	case "mcpApps.toolInfo":
		return map[string]any{"threadId": "thread-fixture", "itemId": "item-fixture", "name": "fixture_tool"}
	case "mcpApps.readResource":
		return map[string]any{"threadId": "thread-fixture", "itemId": "item-fixture", "uri": "app://fixture"}
	case "mcpApps.updateModelContext":
		return map[string]any{"threadId": "thread-fixture", "itemId": "item-fixture", "conversationThreadId": "conversation-fixture", "content": []any{}}
	case "orchestration.getWorkflowScript":
		return map[string]any{"threadId": "thread-fixture", "scriptPath": "/tmp/disabled-workflow.js"}
	case "orchestration.stopWorkflow":
		return map[string]any{"threadId": "thread-fixture", "subagentId": "node-fixture"}
	case "preview.resize":
		return map[string]any{"threadId": "thread-fixture", "tabId": "tab-fixture", "viewport": map[string]any{"_tag": "freeform", "width": 800, "height": 600}}
	case "preview.adjust":
		return map[string]any{"threadId": "thread-fixture", "tabId": "tab-fixture", "colorScheme": "dark"}
	case "preview.reportStatus":
		return map[string]any{"threadId": "thread-fixture", "tabId": "tab-fixture", "navStatus": map[string]any{"_tag": "Idle"}, "canGoBack": false, "canGoForward": false}
	case "preview.close":
		return map[string]any{"threadId": "thread-fixture", "tabId": "tab-fixture"}
	case "preview.open":
		return map[string]any{"threadId": "thread-fixture", "runtime": "server"}
	case "preview.list":
		return map[string]any{"threadId": "thread-fixture"}
	case "preview.stopLocalServer":
		return map[string]any{"pid": 12345, "port": 5173}
	case "subscribeDiscoveredLocalServers":
		return map[string]any{"configuredUrls": []any{"http://localhost:5173"}}
	default:
		return map[string]any{}
	}
}

type closureFixture struct {
	oracleFixture
	Defect map[string]any `json:"defect"`
}

func closureFixtures(t *testing.T) []closureFixture {
	t.Helper()
	methods := make([]string, 0, len(closureUnaryMethods)+len(closureStreamMethods))
	for method := range closureUnaryMethods {
		methods = append(methods, method)
	}
	methods = append(methods, closureStreamMethods...)
	sort.Strings(methods)
	fixtures := []closureFixture{}
	record := func(method string, payload map[string]any) {
		f := closureFixture{oracleFixture: oracleFixture{Method: method, Payload: payload, Initial: []any{}}}
		value, handled, err := Unary(method, payload)
		if handled {
			f.Mode = "unary"
			f.Value = value
		} else {
			f.Mode = "stream"
			initial, handled, e := Stream(method, payload)
			if !handled {
				t.Fatal("unhandled closure method", method)
			}
			err = e
			f.Never = err == nil
			if initial != nil {
				f.Initial = initial
			}
		}
		if err != nil {
			var defect interface{ RPCDefect() map[string]any }
			if errors.As(err, &defect) {
				f.Defect = defect.RPCDefect()
			} else {
				f.Error = wireError(t, err)
			}
		}
		fixtures = append(fixtures, f)
	}
	for _, method := range methods {
		record(method, closurePayload(method))
	}
	for _, method := range []string{"sourceControl.cloneRepository", "projectClone.start"} {
		payload := closurePayload(method)
		delete(payload, "provider")
		record(method, payload)
	}
	for _, method := range []string{"mcpApps.callTool", "mcpApps.toolInfo", "mcpApps.readResource", "mcpApps.updateModelContext", "preview.resize", "preview.adjust", "preview.reportStatus"} {
		payload := closurePayload(method)
		payload["threadId"] = "thread-other"
		if _, ok := payload["tabId"]; ok {
			payload["tabId"] = "tab-other"
		}
		record(method, payload)
	}
	record("preview.list", map[string]any{"threadId": "thread-other"})
	record("preview.open", map[string]any{"threadId": "thread-fixture", "runtime": "desktop", "url": "https://example.invalid"})
	record("preview.open", map[string]any{"threadId": "thread-fixture"})
	record("preview.close", map[string]any{"threadId": "thread-fixture"})
	record("subscribeDiscoveredLocalServers", map[string]any{})
	return fixtures
}

func TestClosureTypeScriptContractOracle(t *testing.T) {
	if os.Getenv("T3LITE_TS_ORACLE") != "1" {
		t.Skip("set T3LITE_TS_ORACLE=1 to run the real WsRpcGroup JSON codecs")
	}
	path := os.Getenv("T3LITE_DISABLED_CLOSURE_FIXTURES")
	if path == "" {
		path = filepath.Join(t.TempDir(), "closure-fixtures.json")
	}
	data, err := json.Marshal(closureFixtures(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	_, source, _, _ := runtime.Caller(0)
	directory := filepath.Dir(source)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "node", filepath.Join(directory, "testdata", "closure-oracle.mjs"), path)
	command.Dir = filepath.Clean(filepath.Join(directory, "..", "..", "..", "clients", "web"))
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("closure oracle: %v\n%s", err, output)
	}
	t.Log(strings.TrimSpace(string(output)))
}
