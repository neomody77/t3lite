package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

type mockControlProcess struct {
	once  sync.Once
	done  chan struct{}
	err   error
	input []byte
	mu    sync.Mutex
}

func (p *mockControlProcess) Write(data []byte) error {
	p.mu.Lock()
	p.input = append(p.input, data...)
	p.mu.Unlock()
	return nil
}
func (p *mockControlProcess) Wait() error      { <-p.done; return p.err }
func (p *mockControlProcess) Close() error     { p.finish(context.Canceled); return nil }
func (p *mockControlProcess) finish(err error) { p.once.Do(func() { p.err = err; close(p.done) }) }
func controlFixture(t *testing.T, driver string) (*Manager, *ControlConfig, map[string]any) {
	t.Helper()
	base := t.TempDir()
	instance := map[string]any{"driver": driver, "config": map[string]any{"binaryPath": filepath.Join(base, "external-cli"), "homePath": filepath.Join(base, "fixture-home")}}
	var mu sync.Mutex
	control := &ControlConfig{Instances: func(context.Context) (map[string]any, error) {
		mu.Lock()
		defer mu.Unlock()
		return map[string]any{"local": deepMerge(nil, instance)}, nil
	}, UpdateInstance: func(_ context.Context, id string, value map[string]any) error {
		mu.Lock()
		defer mu.Unlock()
		for key := range instance {
			delete(instance, key)
		}
		for key, value := range value {
			instance[key] = value
		}
		return nil
	}, NativeHomes: map[string]string{"local": filepath.Join(base, "fixture-home")}, Probe: func(_ context.Context, command ControlCommand) (string, error) {
		if _, err := os.Stat(command.Binary); err != nil {
			return "", err
		}
		return "fixture-cli 9.8.7", nil
	}}
	m, err := New(Config{BaseDir: base, Control: control, ProbeTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	return m, control, instance
}
func dispatchControl(t *testing.T, m *Manager, method string, input map[string]any) map[string]any {
	t.Helper()
	value, handled, err := m.Dispatch(context.Background(), method, input)
	if !handled || err != nil {
		t.Fatalf("%s: handled=%v error=%v", method, handled, err)
	}
	if value == nil {
		return nil
	}
	return value.(map[string]any)
}
func controlErrorTag(t *testing.T, err error, want string) {
	t.Helper()
	var typed interface{ Wire() map[string]any }
	if !errors.As(err, &typed) || typed.Wire()["_tag"] != want {
		t.Fatalf("wanted %s; error=%v", want, err)
	}
}
func nextControl(t *testing.T, ch <-chan map[string]any, phase string) map[string]any {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for {
		select {
		case value, ok := <-ch:
			if !ok {
				t.Fatalf("stream ended before %s", phase)
			}
			if value["phase"] == phase {
				return value
			}
		case <-ctx.Done():
			t.Fatalf("state %s never arrived", phase)
		}
	}
}

func TestControlCredentialsAndPublicSnapshots(t *testing.T) {
	m, config, _ := controlFixture(t, "codex")
	stored := map[string]string{}
	config.StoreCredentials = func(_ context.Context, id string, values map[string]string) error {
		for key, value := range values {
			stored[key] = value
		}
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	updates, handled, err := m.Subscribe(ctx, "provider.auth.subscribe", map[string]any{"instanceId": "local"})
	if !handled || err != nil {
		t.Fatal(err)
	}
	nextControl(t, updates, "idle")
	start := dispatchControl(t, m, "provider.auth.start", map[string]any{"instanceId": "local", "methodId": "api-key"})
	if start["phase"] != "waiting" {
		t.Fatal(start)
	}
	flow := str(start["flowId"])
	_, _, err = m.Dispatch(ctx, "provider.auth.respond", map[string]any{"instanceId": "local", "flowId": flow, "interactionId": "stale", "response": map[string]any{"type": "credentials", "values": map[string]any{"apiKey": "fixture-private-value"}}})
	controlErrorTag(t, err, "ProviderSetupError")
	state := dispatchControl(t, m, "provider.auth.respond", map[string]any{"instanceId": "local", "flowId": flow, "interactionId": flow, "response": map[string]any{"type": "credentials", "values": map[string]any{"apiKey": "fixture-private-value"}}})
	if state["phase"] != "succeeded" || stored["OPENAI_API_KEY"] != "fixture-private-value" {
		t.Fatalf("credentials were not stored: phase=%v", state["phase"])
	}
	nextControl(t, updates, "succeeded")
	public, _ := json.Marshal(m.PublicSnapshot())
	if strings.Contains(string(public), "fixture-private-value") {
		t.Fatal("raw credential in public state")
	}
	raw := map[string]any{"apiKey": "private-value", "credentials": map[string]any{"accessToken": "private-value"}, "interaction": map[string]any{"output": "Bearer private-value"}, "ok": true}
	clean, _ := json.Marshal(PublicSnapshot(raw))
	if strings.Contains(string(clean), "private-value") {
		t.Fatal("public snapshot redaction failed")
	}
	runControlOracle(t, []controlOracleFixture{{Method: "provider.auth.start", Value: start}, {Method: "provider.auth.respond", Value: state}, {Method: "provider.auth.subscribe", Initial: []map[string]any{start, state}}})
}
func TestControlNativeLoginCancelAndOwnership(t *testing.T) {
	m, config, instance := controlFixture(t, "codex")
	var emitter func([]byte)
	process := &mockControlProcess{done: make(chan struct{})}
	config.Launch = func(ctx context.Context, spec ControlCommand, emit func([]byte)) (ControlProcess, error) {
		if fmt.Sprint(spec.Args) != "[login --device-auth]" {
			t.Fatalf("unexpected native login: %v", spec.Args)
		}
		emitter = emit
		go func() { <-ctx.Done(); _ = process.Close() }()
		return process, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	updates, _, err := m.Subscribe(ctx, "provider.auth.subscribe", map[string]any{"instanceId": "local"})
	if err != nil {
		t.Fatal(err)
	}
	start := dispatchControl(t, m, "provider.auth.start", map[string]any{"instanceId": "local"})
	emitter([]byte("Open https://example.invalid/device and enter ABCD-EFGH\n"))
	waiting := nextControl(t, updates, "waiting")
	if obj(waiting["interaction"])["type"] != "deviceCode" {
		t.Fatal(waiting)
	}
	result := dispatchControl(t, m, "provider.auth.cancel", map[string]any{"instanceId": "local", "flowId": start["flowId"]})
	if result["phase"] != "cancelled" {
		t.Fatal(result)
	}
	_, _, err = m.Dispatch(ctx, "provider.auth.logout", map[string]any{"instanceId": "local"})
	controlErrorTag(t, err, "ProviderSetupError")
	if str(obj(instance["config"])["homePath"]) == "" {
		t.Fatal("external account path changed")
	}
	_, _, err = m.Dispatch(ctx, "provider.auth.complete", map[string]any{"instanceId": "local", "flowId": start["flowId"], "callbackUrl": "https://example.invalid/callback?token=must-not-leak"})
	controlErrorTag(t, err, "ProviderSetupError")
	if strings.Contains(err.Error(), "must-not-leak") {
		t.Fatal("callback leaked in typed error")
	}
	runControlOracle(t, []controlOracleFixture{{Method: "provider.auth.start", Value: start}, {Method: "provider.auth.subscribe", Initial: []map[string]any{waiting}}, {Method: "provider.auth.cancel", Value: result}})
}
func TestManagedInstallationLifecycle(t *testing.T) {
	m, config, _ := controlFixture(t, "codex")
	process := &mockControlProcess{done: make(chan struct{})}
	var installRoot string
	config.Launch = func(ctx context.Context, spec ControlCommand, emit func([]byte)) (ControlProcess, error) {
		if spec.Binary != "npm" || !strings.Contains(fmt.Sprint(spec.Args), "@openai/codex") {
			t.Fatalf("non-owning installer: %#v", spec)
		}
		installRoot = spec.Cwd
		path := filepath.Join(spec.Cwd, "node_modules", ".bin", "codex")
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("fixture-owned-executable"), 0700); err != nil {
			t.Fatal(err)
		}
		go func() { <-ctx.Done(); _ = process.Close() }()
		return process, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	updates, handled, err := m.Subscribe(ctx, "provider.install.subscribe", map[string]any{"instanceId": "local"})
	if !handled || err != nil {
		t.Fatal(err)
	}
	nextControl(t, updates, "idle")
	start := dispatchControl(t, m, "provider.install.start", map[string]any{"instanceId": "local"})
	process.finish(nil)
	installed := nextControl(t, updates, "succeeded")
	if installed["canRemove"] != true || installed["installedVersion"] != "9.8.7" {
		t.Fatal(installed)
	}
	external := filepath.Join(m.config.BaseDir, "unrelated-cli")
	if err = os.WriteFile(external, []byte("keep"), 0700); err != nil {
		t.Fatal(err)
	}
	removed := dispatchControl(t, m, "provider.install.remove", map[string]any{"instanceId": "local"})
	if removed["phase"] != "idle" {
		t.Fatal(removed)
	}
	if _, err = os.Stat(installRoot); !os.IsNotExist(err) {
		t.Fatal("owned installation was not removed")
	}
	if _, err = os.Stat(external); err != nil {
		t.Fatal("external executable removed")
	}
	runControlOracle(t, []controlOracleFixture{{Method: "provider.install.start", Value: start}, {Method: "provider.install.subscribe", Initial: []map[string]any{installed}}, {Method: "provider.install.remove", Value: removed}})
}
func TestControlRefusesGlobalRemovalAndSymlinkManagedRoot(t *testing.T) {
	m, config, instance := controlFixture(t, "codex")
	path := str(obj(instance["config"])["binaryPath"])
	if err := os.WriteFile(path, []byte("global-fixture"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	_, _, err := m.Dispatch(ctx, "provider.install.remove", map[string]any{"instanceId": "local"})
	controlErrorTag(t, err, "ProviderSetupError")
	if _, err = os.Stat(path); err != nil {
		t.Fatal("external executable changed")
	}
	config.Probe = func(context.Context, ControlCommand) (string, error) { return "", os.ErrNotExist }
	outside := t.TempDir()
	if err = os.Symlink(outside, m.managedRoot()); err != nil {
		t.Fatal(err)
	}
	config.Launch = func(context.Context, ControlCommand, func([]byte)) (ControlProcess, error) {
		t.Fatal("installer launched across a symlink")
		return nil, nil
	}
	_, _, err = m.Dispatch(ctx, "provider.install.start", map[string]any{"instanceId": "local"})
	controlErrorTag(t, err, "ProviderSetupError")
	files, _ := os.ReadDir(outside)
	if len(files) != 0 {
		t.Fatal("wrote outside owned managed root")
	}
}
func TestControlInstallCancellation(t *testing.T) {
	m, config, _ := controlFixture(t, "claudeAgent")
	process := &mockControlProcess{done: make(chan struct{})}
	config.Launch = func(ctx context.Context, _ ControlCommand, _ func([]byte)) (ControlProcess, error) {
		go func() { <-ctx.Done(); _ = process.Close() }()
		return process, nil
	}
	started := dispatchControl(t, m, "provider.install.start", map[string]any{"instanceId": "local"})
	cancelled := dispatchControl(t, m, "provider.install.cancel", map[string]any{"instanceId": "local", "operationId": started["operationId"]})
	if cancelled["phase"] != "cancelled" {
		t.Fatal(cancelled)
	}
	runControlOracle(t, []controlOracleFixture{{Method: "provider.install.cancel", Value: cancelled}})
}

func writeNativeFixture(t *testing.T, path string, records ...map[string]any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	for _, record := range records {
		if err = json.NewEncoder(file).Encode(record); err != nil {
			t.Fatal(err)
		}
	}
}
func nativeFixture(t *testing.T) (*Manager, *ControlConfig, *NativeProject) {
	t.Helper()
	m, config, instance := controlFixture(t, "codex")
	home := config.NativeHomes["local"]
	workspace := filepath.Join(m.config.BaseDir, "workspace")
	if err := os.Mkdir(workspace, 0700); err != nil {
		t.Fatal(err)
	}
	at := "2026-01-02T03:04:05Z"
	writeNativeFixture(t, filepath.Join(home, "sessions", "2026", "rollout.jsonl"), map[string]any{"type": "session_meta", "timestamp": at, "payload": map[string]any{"id": "fixture-session", "cwd": workspace, "source": "cli"}}, map[string]any{"type": "event_msg", "timestamp": at, "payload": map[string]any{"type": "user_message", "message": "你好 fixture"}}, map[string]any{"type": "response_item", "timestamp": at, "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "你好 fixture"}}}}, map[string]any{"type": "response_item", "timestamp": at, "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "fixture answer"}}}})
	project := &NativeProject{ID: "project-fixture", Path: workspace, Title: "Fixture project"}
	config.NativeProject = func(_ context.Context, id string) (NativeProject, error) {
		if id != project.ID {
			return NativeProject{}, os.ErrNotExist
		}
		return *project, nil
	}
	config.NativeProjects = func(context.Context) ([]NativeProject, error) { return []NativeProject{*project}, nil }
	_ = instance
	return m, config, project
}
func TestNativeScanImportAndListing(t *testing.T) {
	m, config, project := nativeFixture(t)
	imports := 0
	config.ImportNative = func(_ context.Context, p NativeProject, history NativeHistory) (bool, error) {
		imports++
		if history.ThreadID != NativeThreadID(project.ID, "local", "fixture-session") || history.SessionID != "fixture-session" || len(history.Messages) != 2 || history.Messages[0].Text != "你好 fixture" {
			t.Fatalf("bad native history: %#v", history)
		}
		if _, ok := history.Source["inode"].(string); !ok {
			t.Fatal("inode precision lost")
		}
		project.Imported = append(project.Imported, cloneMap(history.Source))
		return true, nil
	}
	scan := dispatchControl(t, m, "agentSessions.scan", nil)
	candidates := scan["candidates"].([]any)
	if len(candidates) != 1 || obj(candidates[0])["threadCount"] != 1 || obj(candidates[0])["alreadyImported"] != false {
		t.Fatal(scan)
	}
	before, err := m.ListNativeSessions(context.Background(), map[string]any{"instanceId": "local", "projectId": project.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(before["sessions"].([]any)) != 1 || obj(before["sessions"].([]any)[0])["importedThreadId"] != nil {
		t.Fatal(before)
	}
	_, _, err = m.Dispatch(context.Background(), "agentSessions.import", map[string]any{"projectId": project.ID, "expectedWorkspaceRoot": filepath.Join(m.config.BaseDir, "moved")})
	controlErrorTag(t, err, "AgentSessionImportProjectChangedError")
	result := dispatchControl(t, m, "agentSessions.import", map[string]any{"projectId": project.ID, "expectedWorkspaceRoot": project.Path})
	if result["importedCount"] != 1 || imports != 1 {
		t.Fatal(result)
	}
	again := dispatchControl(t, m, "agentSessions.import", map[string]any{"projectId": project.ID})
	if again["importedCount"] != 0 || imports != 1 {
		t.Fatal("identical source imported twice")
	}
	listed := dispatchControl(t, m, "server.listAcpRegistrySessions", map[string]any{"instanceId": "local", "projectId": project.ID})
	session := obj(listed["sessions"].([]any)[0])
	if session["importedThreadId"] != NativeThreadID(project.ID, "local", "fixture-session") || session["nativeHistoryPending"] != false || listed["canDelete"] != false {
		t.Fatal(listed)
	}
	selected := dispatchControl(t, m, "server.importAcpRegistrySession", map[string]any{"instanceId": "local", "projectId": project.ID, "sessionId": "fixture-session"})
	if selected["imported"] != false {
		t.Fatal(selected)
	}
	runControlOracle(t, []controlOracleFixture{{Method: "agentSessions.scan", Value: scan}, {Method: "agentSessions.import", Value: result}, {Method: "server.listAcpRegistrySessions", Value: listed}, {Method: "server.importAcpRegistrySession", Value: selected}})
}
func TestNativeClaudeFilteringAndTruncation(t *testing.T) {
	m, config, project := nativeFixture(t)
	home := filepath.Join(m.config.BaseDir, "claude-fixture")
	config.NativeHomes["claude-local"] = home
	original := config.Instances
	config.Instances = func(ctx context.Context) (map[string]any, error) {
		v, e := original(ctx)
		v["claude-local"] = map[string]any{"driver": "claudeAgent", "config": map[string]any{"homePath": home}}
		return v, e
	}
	at := "2026-01-01T00:00:00Z"
	path := filepath.Join(home, "projects", "fixture", "session.jsonl")
	writeNativeFixture(t, path, map[string]any{"type": "user", "cwd": project.Path, "sessionId": "claude-fixture", "timestamp": at, "message": map[string]any{"content": "hello Claude fixture"}}, map[string]any{"type": "user", "sessionId": "claude-fixture", "timestamp": at, "isSidechain": true, "message": map[string]any{"content": "child private message"}}, map[string]any{"type": "assistant", "sessionId": "claude-fixture", "timestamp": at, "message": map[string]any{"model": "wrapper-model", "content": []any{map[string]any{"type": "thinking", "thinking": "not imported"}, map[string]any{"type": "text", "text": "answer"}}}})
	outside := filepath.Join(t.TempDir(), "outside.jsonl")
	writeNativeFixture(t, outside, map[string]any{"type": "user", "cwd": project.Path, "sessionId": "outside", "message": map[string]any{"content": "must not read"}})
	if err := os.Symlink(outside, filepath.Join(home, "projects", "fixture", "link.jsonl")); err != nil {
		t.Fatal(err)
	}
	histories, _, err := m.readNative(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(histories) != 2 {
		t.Fatalf("history count=%d", len(histories))
	}
	for _, history := range histories {
		if history.SessionID == "claude-fixture" && (len(history.Messages) != 2 || history.Model != "wrapper-model") {
			t.Fatalf("Claude history filtering failed: %#v", history)
		}
	}
	if err = os.WriteFile(filepath.Join(config.NativeHomes["local"], "sessions", "compressed.jsonl.zst"), []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	scan := dispatchControl(t, m, "agentSessions.scan", nil)
	if scan["truncated"] != true {
		t.Fatal("unsupported compressed history was not reported")
	}
}

type controlOracleFixture struct {
	Method  string           `json:"method"`
	Value   any              `json:"value,omitempty"`
	Initial []map[string]any `json:"initial,omitempty"`
	Error   map[string]any   `json:"error,omitempty"`
}

func runControlOracle(t *testing.T, fixtures []controlOracleFixture) {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	directory := filepath.Dir(file)
	path := filepath.Join(t.TempDir(), "fixtures.json")
	bytes, err := json.Marshal(fixtures)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, bytes, 0600); err != nil {
		t.Fatal(err)
	}
	command := exec.Command("node", filepath.Join(directory, "testdata", "control-oracle.mjs"), path)
	command.Dir = filepath.Clean(filepath.Join(directory, "../../..", "clients", "web"))
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("TS provider oracle: %v\n%s", err, output)
	}
}
func TestProviderControlAllRPCsAgainstTSOracle(t *testing.T) {
	m, config, _ := controlFixture(t, "codex")
	at := "2026-01-01T00:00:00Z"
	registration := map[string]any{"clientId": "oaiapp_fixture", "subject": "fixture-subject", "email": "fixture@example.invalid"}
	profile := map[string]any{"registration": registration, "credentials": map[string]any{"clientId": "oaiapp_fixture", "accessToken": "fixture-access", "refreshToken": nil, "idToken": "fixture-id", "issuer": "https://example.invalid", "expiresAt": 2000000000, "earliestRefreshAt": nil, "scopes": []any{"openid"}, "subject": "fixture-subject", "email": nil}}
	config.Operation = func(_ context.Context, method string, input, instance map[string]any) (map[string]any, error) {
		switch method {
		case "provider.uploadFeedback":
			return map[string]any{"feedbackId": "feedback-fixture"}, nil
		case "provider.mcpSignIn.start":
			return map[string]any{"authorizationUrl": "https://example.invalid/fixture", "signedInAt": nil}, nil
		case "provider.mcpSignIn.complete":
			return map[string]any{"signedInAt": at}, nil
		case "provider.consumeResetCredit":
			return map[string]any{"outcome": "nothingToReset"}, nil
		case "provider.chatgpt.reconnect-profile":
			return registration, nil
		}
		if strings.HasPrefix(method, "provider.auth.") || method == "provider.chatgpt.import-profile" {
			state := authState("local")
			state["phase"] = "succeeded"
			return state, nil
		}
		return nil, ErrControlUnhandled
	}
	config.Stream = func(_ context.Context, method string, input, instance map[string]any) (<-chan map[string]any, error) {
		if method != "provider.chatgpt.handoff.subscribe" {
			return nil, ErrControlUnhandled
		}
		channel := make(chan map[string]any, 2)
		channel <- map[string]any{"phase": "auth", "state": authState("local")}
		channel <- map[string]any{"phase": "finished", "profile": profile}
		close(channel)
		return channel, nil
	}
	fixtures := []controlOracleFixture{}
	for method := range controlUnary {
		if !strings.HasPrefix(method, "provider.") || strings.HasPrefix(method, "provider.install.") {
			continue
		}
		input := map[string]any{"instanceId": "local", "threadId": "fixture-thread", "server": "fixture-mcp", "profile": profile}
		value, handled, err := m.Dispatch(context.Background(), method, input)
		if !handled || err != nil {
			t.Fatalf("%s: %v", method, err)
		}
		fixtures = append(fixtures, controlOracleFixture{Method: method, Value: value})
	}
	ch, handled, err := m.Subscribe(context.Background(), "provider.chatgpt.handoff.subscribe", map[string]any{"instanceId": "local"})
	if !handled || err != nil {
		t.Fatal(err)
	}
	chunks := []map[string]any{}
	for value := range ch {
		chunks = append(chunks, value)
	}
	fixtures = append(fixtures, controlOracleFixture{Method: "provider.chatgpt.handoff.subscribe", Initial: chunks})
	config.Operation = nil
	config.Stream = nil
	for method := range controlUnary {
		if !strings.HasPrefix(method, "provider.") || method == "provider.install.start" {
			continue
		}
		_, _, err = m.Dispatch(context.Background(), method, map[string]any{"instanceId": "local", "threadId": "fixture-thread", "server": "fixture-mcp"})
		if err == nil {
			continue
		}
		var typed interface{ Wire() map[string]any }
		if !errors.As(err, &typed) {
			t.Fatalf("untyped %s: %v", method, err)
		}
		fixtures = append(fixtures, controlOracleFixture{Method: method, Error: typed.Wire()})
	}
	runControlOracle(t, fixtures)
}
