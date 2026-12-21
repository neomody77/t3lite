package system

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"t3lite.local/server/internal/store"
)

func fixtureCommand(ctx context.Context, name string, args ...string) ([]byte, error) {
	switch name {
	case "ps":
		return []byte(fmt.Sprintf("%d 1 11 S 12.5 1024 4096 01:00 00:03 Sun Dec 13 10:00:00 2026 /fixture/t3lite\n%d %d 11 S 7.5 512 2048 00:10 00:01 Sun Dec 13 10:00:50 2026 /fixture/provider\n77777 1 22 S 90 9999 99999 00:30 00:29 Sun Dec 13 10:00:30 2026 /unrelated/process\n", os.Getpid(), os.Getpid()+1, os.Getpid())), nil
	case "sysctl":
		return []byte("17179869184\n"), nil
	case "vm_stat":
		return []byte("Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free: 100.\nPages inactive: 200.\nPages speculative: 20.\n"), nil
	}
	return nil, fmt.Errorf("unexpected fixture command: %s %v", name, args)
}
func testService(t *testing.T) *Service {
	t.Helper()
	s, e := New(Config{BaseDir: t.TempDir(), Cwd: "/fixture/project", Command: fixtureCommand, Environment: Object{"environmentId": "env-system-fixture", "label": "Fixture", "platform": Object{"os": "darwin", "arch": "arm64"}, "serverVersion": "0.1.0-go", "orchestrationProtocolVersion": 2, "capabilities": Object{"repositoryIdentity": false, "connectionProbe": true}}})
	if e != nil {
		t.Fatal(e)
	}
	return s
}
func dispatch(t *testing.T, s *Service, method string, p Object) any {
	t.Helper()
	v, h, e := s.Dispatch(context.Background(), method, p)
	if !h || e != nil {
		t.Fatalf("%s: handled=%v error=%v", method, h, e)
	}
	return v
}
func keyRules(v any) []any { return obj(v)["keybindings"].([]any) }
func rulesFor(v any, command string) []any {
	out := []any{}
	for _, r := range keyRules(v) {
		if obj(r)["command"] == command {
			out = append(out, r)
		}
	}
	return out
}
func writeFixture(t *testing.T, path string, b []byte) {
	t.Helper()
	if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(path, b, 0600); e != nil {
		t.Fatal(e)
	}
}

func TestKeybindingsPersistenceReplaceAndNotifications(t *testing.T) {
	s := testService(t)
	initial := s.Keybindings()
	if len(keyRules(initial)) != len(bindingDefaults.Rules) {
		t.Fatalf("defaults missing: %d", len(keyRules(initial)))
	}
	changed, unsubscribe := s.SubscribeKeybindings()
	defer unsubscribe()
	p := Object{"key": "control+K", "command": "commandPalette.toggle", "when": "!terminalFocus", "replace": Object{"key": "mod+k", "command": "commandPalette.toggle", "when": "!terminalFocus"}}
	result := dispatch(t, s, "server.upsertKeybinding", p)
	<-changed
	rules := rulesFor(result, "commandPalette.toggle")
	if len(rules) != 1 || obj(obj(rules[0])["shortcut"])["ctrlKey"] != true {
		t.Fatalf("replace failed: %#v", rules)
	}
	reopened, e := New(s.config)
	if e != nil {
		t.Fatal(e)
	}
	if !reflect.DeepEqual(reopened.Keybindings(), result) {
		t.Fatal("keybindings did not survive service reconstruction")
	}
	result = dispatch(t, s, "server.removeKeybinding", Object{"key": "ctrl+k", "command": "commandPalette.toggle", "when": "!(terminalFocus)"})
	<-changed
	rules = rulesFor(result, "commandPalette.toggle")
	if len(rules) != 1 || obj(obj(rules[0])["shortcut"])["modKey"] != true {
		t.Fatalf("remove should restore inherited default: %#v", rules)
	}
	info, e := os.Stat(s.KeybindingsConfigPath())
	if e != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("private file mode: %v %v", info, e)
	}
}
func TestKeybindingsSiblingDefaultsAndMalformedFile(t *testing.T) {
	s := testService(t)
	// Replacing one default must keep a second inherited shortcut for that command.
	// An empty custom file distinguishes inherited defaults from an explicit default file.
	writeFixture(t, s.KeybindingsConfigPath(), []byte("[]"))
	result := dispatch(t, s, "server.upsertKeybinding", Object{"key": "mod+q", "command": "chat.new", "when": "!terminalFocus", "replace": Object{"key": "mod+n", "command": "chat.new", "when": "!terminalFocus"}})
	if len(rulesFor(result, "chat.new")) != 2 {
		t.Fatal("replacing one inherited shortcut lost its sibling")
	}
	writeFixture(t, s.KeybindingsConfigPath(), []byte("[ // comment\n{\"key\":\"mod++\",\"command\":\"preview.zoomIn\",\"when\":\"a&&(!b || c)\",}, {\"key\":\"mod\",\"command\":\"chat.new\"},]"))
	state := s.Keybindings()
	if len(state["issues"].([]any)) != 1 || len(rulesFor(state, "preview.zoomIn")) != 1 {
		t.Fatalf("lenient JSON/invalid rule handling failed: %#v", state["issues"])
	}
	writeFixture(t, s.KeybindingsConfigPath(), []byte("{broken"))
	before, _ := os.ReadFile(s.KeybindingsConfigPath())
	state = s.Keybindings()
	if len(state["issues"].([]any)) != 1 {
		t.Fatal("malformed file was not reported")
	}
	_, handled, e := s.Dispatch(context.Background(), "server.upsertKeybinding", Object{"key": "mod+x", "command": "chat.new"})
	if !handled || e == nil {
		t.Fatal("mutating malformed config should fail")
	}
	after, _ := os.ReadFile(s.KeybindingsConfigPath())
	if string(before) != string(after) {
		t.Fatal("malformed config was overwritten")
	}
	var typed interface{ Wire() map[string]any }
	if !errors.As(e, &typed) || typed.Wire()["_tag"] != "KeybindingsConfigParseError" {
		t.Fatal("missing typed keybindings error")
	}
}
func TestShortcutAndWhenGrammar(t *testing.T) {
	for _, key := range []string{"mod+", "++a", "ctrl", "a+b"} {
		if _, e := shortcut(key); e == nil {
			t.Fatalf("accepted invalid shortcut %q", key)
		}
	}
	for _, expr := range []string{"", "a &&", "a === b", strings.Repeat("!", 65) + "a", strings.Repeat("(", 66) + "a" + strings.Repeat(")", 66)} {
		if _, e := parseWhen(expr); e == nil {
			t.Fatalf("accepted invalid expression %q", expr)
		}
	}
	a, e := parseWhen("a || b && !c")
	if e != nil || a["type"] != "or" || obj(a["right"])["type"] != "and" {
		t.Fatalf("operator precedence: %#v, %v", a, e)
	}
	for _, pair := range [][2]string{{"cmd+esc", "meta+escape"}, {"option+space", "alt+space"}, {"control++", "ctrl++"}} {
		a, _ := shortcut(pair[0])
		b, _ := shortcut(pair[1])
		if !reflect.DeepEqual(a, b) {
			t.Fatalf("aliases differ: %v", pair)
		}
	}
}
func TestProcessObservationAndHistoryUseOnlyDescendants(t *testing.T) {
	s := testService(t)
	p := dispatch(t, s, "server.getProcessDiagnostics", nil).(Object)
	if p["processCount"] != 2 || p["totalRssBytes"] != float64(1536*1024) || p["totalCpuPercent"] != float64(20) {
		t.Fatalf("incorrect observed totals: %#v", p)
	}
	processes := p["processes"].([]Object)
	if number(processes[0]["pid"]) != float64(os.Getpid()) || number(processes[1]["depth"]) != 1 {
		t.Fatal("incorrect process tree")
	}
	for _, method := range []string{"server.getProcessResourceHistory", "server.getResourceTelemetryHistory"} {
		history := dispatch(t, s, method, Object{"windowMs": 60000, "bucketMs": 5000}).(Object)
		if number(history["retainedSampleCount"]) < 1 || len(history["topProcesses"].([]Object)) != 2 || len(history["buckets"].([]Object)) == 0 {
			t.Fatalf("empty measured history: %#v", history)
		}
	}
	s.config.Command = func(context.Context, string, ...string) ([]byte, error) {
		return nil, errors.New("fixture ps unavailable")
	}
	p = dispatch(t, s, "server.getProcessDiagnostics", nil).(Object)
	if obj(p["error"])["_tag"] != "Some" || p["processCount"] != 0 {
		t.Fatalf("failure was concealed: %#v", p)
	}
	snap := s.telemetry(context.Background())
	if obj(obj(snap["health"])["native"])["status"] != "unavailable" {
		t.Fatal("failed observer reported healthy telemetry")
	}
}
func TestStreamsHaveInitialEventsAndHonorCancellation(t *testing.T) {
	s := testService(t)
	for _, method := range []string{"subscribeServerLifecycle", "subscribeResourceTelemetry"} {
		ctx, cancel := context.WithCancel(context.Background())
		c, h, e := s.Subscribe(ctx, method, nil)
		if !h || e != nil {
			t.Fatalf("%s: %v", method, e)
		}
		first := <-c
		if first == nil {
			t.Fatal("no initial event")
		}
		if method == "subscribeServerLifecycle" {
			if first["type"] != "welcome" {
				t.Fatal("missing welcome")
			}
			if ready := <-c; ready["type"] != "ready" {
				t.Fatal("missing ready")
			}
		} else {
			if len(first["processes"].([]Object)) != 2 || number(obj(obj(first["groups"])["backend"])["currentRssBytes"]) == 0 {
				t.Fatal("telemetry did not carry measured process data")
			}
		}
		cancel()
		if _, open := <-c; open {
			t.Fatal("stream remained open after cancellation")
		}
	}
}
func TestCleanupHonorsRetentionAndCannotEscapeScratch(t *testing.T) {
	s := testService(t)
	_, e := s.config.Settings.Update(Object{"storageCleanup": Object{"logsAfterDays": 1, "browserArtifactsAfterDays": nil}}, nil)
	if e != nil {
		t.Fatal(e)
	}
	old := filepath.Join(s.ScratchDir(), "logs", "old.log")
	recent := filepath.Join(s.ScratchDir(), "logs", "recent.log")
	external := filepath.Join(t.TempDir(), "user.txt")
	browser := filepath.Join(s.ScratchDir(), "browser-artifacts", "kept.txt")
	for _, path := range []string{old, recent, external, browser} {
		writeFixture(t, path, []byte("keep-safe"))
	}
	past := time.Now().Add(-48 * time.Hour)
	for _, path := range []string{old, external, browser} {
		if e := os.Chtimes(path, past, past); e != nil {
			t.Fatal(e)
		}
	}
	symlink := filepath.Join(s.ScratchDir(), "logs", "linked.log")
	if e := os.Symlink(external, symlink); e != nil {
		t.Fatal(e)
	}
	result := dispatch(t, s, "server.runStorageCleanup", nil).(Object)
	if number(obj(result["counts"])["removed"]) != 1 || number(result["bytesFreed"]) != 9 {
		t.Fatalf("cleanup report incorrect: %#v", result)
	}
	if _, e := os.Stat(old); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("expired scratch log was retained")
	}
	for _, path := range []string{recent, external, browser, symlink} {
		if _, e := os.Lstat(path); e != nil {
			t.Fatalf("non-expired or external file touched: %s", path)
		}
	}
	saved := firstStream(t, s, "server.getStorageCleanupReport")
	if !reflect.DeepEqual(copyObject(result), saved) {
		t.Fatal("cleanup report not retained")
	}
}
func TestCleanupRefusesSymlinkedScratchRoot(t *testing.T) {
	s := testService(t)
	outside := t.TempDir()
	writeFixture(t, filepath.Join(outside, "logs", "user.log"), []byte("user"))
	if e := os.MkdirAll(filepath.Dir(s.ScratchDir()), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink(outside, s.ScratchDir()); e != nil {
		t.Fatal(e)
	}
	if _, _, e := s.Dispatch(context.Background(), "server.runStorageCleanup", nil); e == nil {
		t.Fatal("symlink root was accepted")
	}
	if _, e := os.Stat(filepath.Join(outside, "logs", "user.log")); e != nil {
		t.Fatal("user file removed")
	}
}
func TestDatabaseStorageReadsGoDatabaseWithoutCreatingMissingDatabase(t *testing.T) {
	s := testService(t)
	if v := firstStream(t, s, "server.getDatabaseStorage"); v != nil {
		t.Fatalf("missing database should be null: %#v", v)
	}
	db, e := store.Open(s.config.BaseDir)
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	v := firstStream(t, s, "server.getDatabaseStorage").(Object)
	if number(v["databaseBytes"]) <= 0 || v["canReclaim"] != false {
		t.Fatalf("incorrect observed DB storage: %#v", v)
	}
}

func TestTextGeneratorModelListsPaginationTestAndSecretIsolation(t *testing.T) {
	s := testService(t)
	var mu sync.Mutex
	requests := []string{}
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests = append(requests, r.URL.String())
		mu.Unlock()
		if r.Header.Get("x-api-key") != "saved-key" {
			t.Errorf("missing fixture key")
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/models":
			if r.URL.Query().Get("after_id") == "" {
				fmt.Fprint(w, `{"data":[{"id":"z","display_name":"Zed"}],"has_more":true,"last_id":"z"}`)
			} else {
				fmt.Fprint(w, `{"data":[{"id":"a-haiku","display_name":"Small"}],"has_more":false}`)
			}
		case "/v1/messages":
			var body Object
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["model"] != "a-haiku" {
				t.Errorf("unexpected model %v", body["model"])
			}
			fmt.Fprint(w, `{"stop_reason":"end_turn","content":[{"type":"text","text":"OK"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer fixture.Close()
	saved := Object{"kind": "anthropic", "baseUrl": fixture.URL + "/v1", "apiKey": "saved-key", "enabled": true}
	if _, e := s.config.Settings.Update(Object{"textGenerators": Object{"fixture": saved}}, nil); e != nil {
		t.Fatal(e)
	}
	result := dispatch(t, s, "server.listTextGeneratorModels", Object{"id": "fixture", "config": Object{"kind": "anthropic", "baseUrl": fixture.URL + "/v1", "apiKey": "••••••", "enabled": true}, "test": true}).(Object)
	if result["testedModel"] != "a-haiku" || len(result["models"].([]Object)) != 2 {
		t.Fatalf("model list/test result: %#v", result)
	}
	mu.Lock()
	if len(requests) != 3 {
		t.Errorf("expected paged models + actual test, got %v", requests)
	}
	mu.Unlock()
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("x-api-key") != "" {
			t.Error("saved credential leaked to a changed endpoint")
		}
		fmt.Fprint(w, `{"data":[{"id":"local","name":"Local"}]}`)
	}))
	defer other.Close()
	dispatch(t, s, "server.listTextGeneratorModels", Object{"id": "fixture", "config": Object{"kind": "openaiCompatible", "baseUrl": other.URL, "apiKey": "••••••", "enabled": true}})
}
func TestHostAndUnknownMethodsFallThrough(t *testing.T) {
	s := testService(t)
	for _, method := range []string{"server.getConfig", "server.probe", "server.getSettings", "server.updateSettings", "server.refreshProviders", "server.reportClientActivity", "server.futureMethod"} {
		if v, h, e := s.Dispatch(context.Background(), method, nil); v != nil || h || e != nil {
			t.Fatalf("live method %s was falsely intercepted", method)
		}
		if v, h, e := s.Subscribe(context.Background(), method, nil); v != nil || h || e != nil {
			t.Fatalf("live stream %s was falsely intercepted", method)
		}
	}
	if !sort.StringsAreSorted(Methods()) {
		t.Fatal("method registry is not sorted")
	}
}

type oracleFixture struct {
	Method  string   `json:"method"`
	Value   any      `json:"value,omitempty"`
	Error   any      `json:"error,omitempty"`
	Initial []Object `json:"initial,omitempty"`
}

func TestStorageReportStreamPublishesActualCleanupAndCancels(t *testing.T) {
	s := testService(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events, handled, e := s.Subscribe(ctx, "server.getStorageCleanupReport", nil)
	if !handled || e != nil {
		t.Fatal(e)
	}
	if initial := <-events; initial != nil {
		t.Fatal("first report before cleanup must be null")
	}
	report := dispatch(t, s, "server.runStorageCleanup", nil)
	updated := <-events
	if !reflect.DeepEqual(copyObject(obj(report)), updated) {
		t.Fatal("cleanup was not published")
	}
	cancel()
	for range events {
	}
}
func TestHistoryDistinguishesReusedProcessIDs(t *testing.T) {
	at := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	row := func(start int64) Object {
		return Object{"pid": 12345, "ppid": 1, "startTimeMs": start, "command": "fixture", "depth": 1, "rssBytes": 1234, "cpuPercent": 12.5, "cpuTimeMs": 1000}
	}
	_, processes := summarize([]resourceSample{{at: at, processes: []Object{row(1000)}}, {at: at.Add(time.Second), processes: []Object{row(2000)}}}, 5000, true)
	if len(processes) != 2 {
		t.Fatal("reused PID merged two process identities")
	}
}
func firstStream(t *testing.T, s *Service, method string) any {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c, h, e := s.Subscribe(ctx, method, nil)
	if !h || e != nil {
		t.Fatalf("%s stream: %v", method, e)
	}
	v := <-c
	if v == nil {
		return nil
	}
	return v
}

func TestTypeScriptContractOracle(t *testing.T) {
	if os.Getenv("T3LITE_TS_ORACLE") != "1" {
		t.Skip("set T3LITE_TS_ORACLE=1 for actual current TypeScript RPC schema decoding")
	}
	s := testService(t)
	fixtures := []oracleFixture{}
	for _, m := range []string{"server.getProcessDiagnostics", "server.getProcessResourceHistory", "server.getResourceTelemetryHistory", "server.retryResourceTelemetry", "server.runStorageCleanup", "server.upsertKeybinding", "server.removeKeybinding"} {
		p := Object{"windowMs": 60000, "bucketMs": 5000, "key": "ctrl+shift+x", "command": "chat.new", "when": "a && !b"}
		v := dispatch(t, s, m, p)
		fixtures = append(fixtures, oracleFixture{Method: m, Value: v})
	}
	if runtime.GOOS == "darwin" {
		fixtures = append(fixtures, oracleFixture{Method: "server.getHostResources", Value: dispatch(t, s, "server.getHostResources", nil)})
	}
	modelAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"data":[{"id":"local","name":"Fixture"}]}`)
	}))
	defer modelAPI.Close()
	fixtures = append(fixtures, oracleFixture{Method: "server.listTextGeneratorModels", Value: dispatch(t, s, "server.listTextGeneratorModels", Object{"id": "fixture", "config": Object{"kind": "openaiCompatible", "baseUrl": modelAPI.URL, "apiKey": "", "enabled": true}})})
	db, dbErr := store.Open(s.config.BaseDir)
	if dbErr != nil {
		t.Fatal(dbErr)
	}
	defer db.Close()
	fixtures = append(fixtures, oracleFixture{Method: "server.getDatabaseStorage", Initial: []Object{nil}})
	_, _, e := s.Dispatch(context.Background(), "server.listTextGeneratorModels", Object{"id": "missing"})
	var typed interface{ Wire() map[string]any }
	if !errors.As(e, &typed) {
		t.Fatal(e)
	}
	fixtures = append(fixtures, oracleFixture{Method: "server.listTextGeneratorModels", Error: typed.Wire()})
	writeFixture(t, s.KeybindingsConfigPath(), []byte("[invalid"))
	_, _, e = s.Dispatch(context.Background(), "server.upsertKeybinding", Object{"key": "ctrl+x", "command": "chat.new"})
	if !errors.As(e, &typed) {
		t.Fatal(e)
	}
	fixtures = append(fixtures, oracleFixture{Method: "server.upsertKeybinding", Error: typed.Wire()})
	for _, m := range []string{"server.getStorageCleanupReport", "server.getDatabaseStorage", "subscribeResourceTelemetry", "subscribeServerLifecycle"} {
		ctx, cancel := context.WithCancel(context.Background())
		c, h, e := s.Subscribe(ctx, m, nil)
		if !h || e != nil {
			t.Fatal(e)
		}
		initial := []Object{<-c}
		if m == "subscribeServerLifecycle" {
			initial = append(initial, <-c)
		}
		cancel()
		for range c {
		}
		fixtures = append(fixtures, oracleFixture{Method: m, Initial: initial})
	}
	fixtures = append(fixtures, additionalOracleFixtures(t)...)
	fixtures = append(fixtures, managedOracleFixtures(t)...)
	_, source, _, _ := runtime.Caller(0)
	directory := filepath.Dir(source)
	server := filepath.Clean(filepath.Join(directory, "..", "..", "..", "clients", "web"))
	path := filepath.Join(t.TempDir(), "system-fixtures.json")
	b, _ := json.Marshal(fixtures)
	writeFixture(t, path, b)
	command := exec.Command("node", filepath.Join(directory, "testdata", "oracle.mjs"), path)
	command.Dir = server
	output, e := command.CombinedOutput()
	if e != nil {
		t.Fatalf("TS oracle: %v\n%s", e, output)
	}
	t.Log(strings.TrimSpace(string(output)))
	// The generated snapshot must track the actual shared TS defaults and command set.
	exported := filepath.Join(t.TempDir(), "defaults.json")
	command = exec.Command("node", filepath.Join(directory, "testdata", "export-keybindings.mjs"), exported)
	command.Dir = server
	if out, e := command.CombinedOutput(); e != nil {
		t.Fatalf("default export: %v\n%s", e, out)
	}
	b, e = os.ReadFile(exported)
	if e != nil {
		t.Fatal(e)
	}
	var actual, embedded any
	_ = json.Unmarshal(b, &actual)
	_ = json.Unmarshal(defaultKeybindingsJSON, &embedded)
	if !reflect.DeepEqual(actual, embedded) {
		t.Fatal("embedded keybinding defaults have drifted from shared TS source")
	}
}
