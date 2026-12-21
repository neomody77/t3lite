package system

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func advancedService(t *testing.T) *Service {
	t.Helper()
	s := testService(t)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rates":
			fmt.Fprint(w, `{"fixture-model":{"input_cost_per_token":0.000001,"output_cost_per_token":0.000002,"cache_read_input_token_cost":0.0000001}}`)
		case "/registry":
			fmt.Fprint(w, `{"version":"1.0.0","agents":[{"id":"fixture-agent","name":"Fixture Agent","version":"1.0.0","description":"Offline fixture","authors":["Fixture"],"distribution":{"npx":{"package":"fixture-agent@1.0.0"}}}]}`)
		case "/t3/latest":
			fmt.Fprint(w, `{"version":"1.2.3","t3code":{"databaseMigration":110}}`)
		case "/t3/4.5.6":
			w.WriteHeader(404)
		case "/otlp":
			w.WriteHeader(204)
		default:
			w.WriteHeader(500)
		}
	}))
	t.Cleanup(api.Close)
	s.config.RatesURL = api.URL + "/rates"
	s.config.RegistryURL = api.URL + "/registry"
	s.config.NpmRegistryURL = api.URL
	s.config.Command = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		switch name {
		case "git":
			return []byte("git version fixture\n"), nil
		case "gh":
			return []byte("gh version fixture\n"), nil
		case "npm":
			return []byte("11.0.0\n"), nil
		}
		return nil, fmt.Errorf("fixture executable %s is missing", name)
	}
	return s
}
func TestTraceDiagnosticsAggregatesRotationFailuresAndLogs(t *testing.T) {
	s := testService(t)
	path := filepath.Join(s.config.BaseDir, "userdata", "logs", "server.trace.ndjson")
	span := Object{"name": "fixture.operation", "traceId": "trace-1", "spanId": "span-1", "durationMs": 1250, "startTimeUnixNano": "1797163200000000000", "endTimeUnixNano": "1797163201250000000", "exit": Object{"_tag": "Failure", "cause": "fixture failure"}, "events": []Object{{"name": "fixture warning", "attributes": Object{"effect.logLevel": "Warning"}}}}
	b, _ := json.Marshal(span)
	writeFixture(t, path+".1", append(b, '\n'))
	span["spanId"] = "span-2"
	span["exit"] = Object{"_tag": "Interrupted"}
	b, _ = json.Marshal(span)
	writeFixture(t, path, append(append(b, '\n'), []byte("invalid-json\n")...))
	result := dispatch(t, s, "server.getTraceDiagnostics", nil).(Object)
	if number(result["recordCount"]) != 2 || number(result["parseErrorCount"]) != 1 || number(result["failureCount"]) != 1 || number(result["interruptionCount"]) != 1 || len(result["scannedFilePaths"].([]string)) != 2 {
		t.Fatalf("trace aggregation: %#v", result)
	}
	if len(result["commonFailures"].([]Object)) != 1 || len(result["latestWarningAndErrorLogs"].([]Object)) != 2 {
		t.Fatal("failures/logs lost")
	}
	s.config.TraceFilePath = filepath.Join(t.TempDir(), "outside.ndjson")
	result = dispatch(t, s, "server.getTraceDiagnostics", nil).(Object)
	if obj(result["error"])["_tag"] != "Some" {
		t.Fatal("outside trace path was accepted")
	}
}
func TestUsageRatesJournalCacheDedupeAndWindow(t *testing.T) {
	s := advancedService(t)
	pricing := dispatch(t, s, "server.refreshUsageRates", nil).(Object)
	if pricing["status"] != "fresh" || number(pricing["knownModels"]) != 1 {
		t.Fatalf("pricing refresh: %#v", pricing)
	}
	at := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC).UnixMilli()
	record := Object{"timestampMs": at, "provider": "codex", "model": "fixture-model", "sessionId": "session-1", "dedupeKey": "turn-1", "totals": Object{"uncachedInputTokens": 100, "cachedInputTokens": 50, "cacheCreationTokens": 0, "outputTokens": 20, "reasoningTokens": 5}}
	if e := s.RecordUsage(context.Background(), record); e != nil {
		t.Fatal(e)
	}
	if e := s.RecordUsage(context.Background(), record); e != nil {
		t.Fatal(e)
	}
	cache := Object{"version": 17, "models": []string{"fixture-model"}, "sessions": []string{"session-1"}, "files": Object{"/unopened/provider/transcript.jsonl": Object{"p": "codex", "r": []any{[]any{at, 0, 0, 100, 50, 0, 20, 5, "turn-1", nil, 0}}, "t": []any{}}}}
	b, _ := json.Marshal(cache)
	writeFixture(t, filepath.Join(s.config.BaseDir, "userdata", "usage-scan-cache-v17.json"), b)
	p := Object{"sinceDay": "2026-12-13", "untilDay": "2026-12-13", "timeZone": "UTC"}
	result := dispatch(t, s, "server.getUsageSummary", p).(Object)
	buckets := result["buckets"].([]Object)
	if len(buckets) != 1 || number(buckets[0]["records"]) != 1 || number(obj(buckets[0]["totals"])["uncachedInputTokens"]) != 100 {
		t.Fatalf("usage double-counted copies: %#v", buckets)
	}
	if number(buckets[0]["costUsd"]) < 0.000144 || number(buckets[0]["costUsd"]) > 0.000146 {
		t.Fatalf("wrong model cost: %#v", buckets[0])
	}
	p["modelFilter"] = Object{"exclude": []any{Object{"model": "fixture-model"}}}
	result = dispatch(t, s, "server.getUsageSummary", p).(Object)
	if len(result["buckets"].([]Object)) != 0 {
		t.Fatal("model filter not applied")
	}
	_, h, e := s.Dispatch(context.Background(), "server.getUsageSummary", Object{"sinceDay": "2026-12-14", "untilDay": "2026-12-13", "timeZone": "UTC"})
	if !h || e == nil {
		t.Fatal("invalid usage window accepted")
	}
}
func TestOTLPStatusRedirectAndConfiguredHeaderBoundary(t *testing.T) {
	s := testService(t)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/running":
			if r.Header.Get("Authorization") != "Bearer fixture" {
				t.Error("running exporter header missing")
			}
			var v Object
			if json.NewDecoder(r.Body).Decode(&v) != nil || v["resourceSpans"] == nil {
				t.Error("wrong OTLP export payload")
			}
			w.WriteHeader(204)
		case "/other":
			if r.Header.Get("Authorization") != "" {
				t.Error("exporter header leaked to edited URL")
			}
			w.WriteHeader(401)
		case "/redirect":
			w.Header().Set("Location", "/running")
			w.WriteHeader(307)
		}
	}))
	defer api.Close()
	s.config.OTLP = map[string]OTLPExport{"traces": {URL: api.URL + "/running", Protocol: "http/json", Headers: map[string]string{"Authorization": "Bearer fixture"}}}
	for path, want := range map[string]string{"/running": "Accepted", "/other": "Rejected", "/redirect": "Rejected"} {
		v := dispatch(t, s, "server.checkOtlpEndpoint", Object{"signal": "traces", "url": api.URL + path}).(Object)
		if v["_tag"] != want {
			t.Fatalf("%s: %#v", path, v)
		}
	}
}
func TestReleaseMetadataTriageAndRegistrySearch(t *testing.T) {
	s := advancedService(t)
	release := dispatch(t, s, "server.getNpmRelease", Object{"spec": "latest"}).(Object)
	if release["version"] != "1.2.3" || number(release["databaseMigration"]) != 110 {
		t.Fatalf("release metadata: %#v", release)
	}
	if v := dispatch(t, s, "server.getNpmRelease", Object{"spec": "4.5.6"}); v != nil {
		t.Fatal("404 release should be null")
	}
	result := dispatch(t, s, "server.searchAcpRegistry", Object{"query": "fixture", "limit": 10}).(Object)
	if len(result["agents"].([]Object)) != 1 {
		t.Fatalf("registry search: %#v", result)
	}
	triage := dispatch(t, s, "server.prepareTriage", Object{"client": Object{"label": "Fixture client"}}).(Object)
	if !strings.Contains(text(triage["prompt"]), "triage-playbook.md") {
		t.Fatal("no triage composer link")
	}
	files, e := filepath.Glob(filepath.Join(s.config.BaseDir, "userdata", "triage", "session-*", "context.md"))
	if e != nil || len(files) != 1 {
		t.Fatal("triage context missing")
	}
	b, e := os.ReadFile(files[0])
	if e != nil || !strings.Contains(string(b), "Source clone: unavailable") {
		t.Fatal("triage concealed unavailable source")
	}
}
func TestHookBoundariesNeverSignalUnownedOrPretendManagedSuccess(t *testing.T) {
	s := advancedService(t)
	p := Object{"pid": 123456, "startTimeMs": 1000, "signal": "SIGINT"}
	v := dispatch(t, s, "server.signalProcess", p).(Object)
	if v["signaled"] != false {
		t.Fatal("unowned process signaled")
	}
	calls := 0
	s.config.SignalOwnedProcess = func(ctx context.Context, pid int, start int64, signal string) (bool, error) {
		calls++
		return pid == 123456 && start == 1000 && signal == "SIGINT", nil
	}
	v = dispatch(t, s, "server.signalProcess", p).(Object)
	if v["signaled"] != true || calls != 1 {
		t.Fatal("owned process callback not used")
	}
	dispatch(t, s, "server.signalProcess", Object{"pid": os.Getpid(), "startTimeMs": 1000, "signal": "SIGKILL"})
	if calls != 1 {
		t.Fatal("server PID reached signal hook")
	}
	_, _, e := s.Dispatch(context.Background(), "server.updateServer", Object{"targetVersion": "1.2.3"})
	if e == nil || !strings.Contains(e.Error(), "background service") {
		t.Fatal("standalone update was not refused with canonical reason")
	}
	s.config.Operations = func(ctx context.Context, method string, p Object) (any, error) {
		calls++
		return nil, errors.New("fixture operation unavailable")
	}
	_, _, e = s.Dispatch(context.Background(), "server.updateServer", Object{"targetVersion": "1.2.3"})
	if e == nil || calls != 1 {
		t.Fatal("standalone install reached managed updater")
	}
	s.config.ReclaimDatabase = func(ctx context.Context, path string) error {
		if path != filepath.Join(s.config.BaseDir, "userdata", "go-state.sqlite") {
			t.Error("reclaim path escaped own database")
		}
		return nil
	}
	dispatch(t, s, "server.reclaimDatabaseSpace", nil)
	s.config.CheckSecret = func(context.Context, Object) (bool, error) { return true, nil }
	resolved := dispatch(t, s, "server.checkSecretSource", Object{"source": Object{"provider": "fixture", "reference": "key"}}).(Object)
	if resolved["_tag"] != "Resolved" || len(resolved) != 1 {
		t.Fatal("secret check leaked or did not use resolver")
	}
}
func additionalOracleFixtures(t *testing.T) []oracleFixture {
	s := advancedService(t)
	fixtures := []oracleFixture{}
	_ = s.RecordUsage(context.Background(), Object{"timestampMs": time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC).UnixMilli(), "provider": "codex", "model": "fixture-model", "sessionId": "s", "totals": Object{"uncachedInputTokens": 10, "outputTokens": 5}})
	for _, method := range additionalMethods {
		p := Object{"sinceDay": "2026-12-13", "untilDay": "2026-12-13", "timeZone": "UTC", "signal": "SIGINT", "pid": 123456, "startTimeMs": 1000, "provider": "codex", "targetVersion": "1.2.3", "spec": "latest", "query": "fixture", "agentId": "fixture-agent", "instanceId": "fixture", "source": Object{"provider": "fixture", "reference": "key"}, "client": Object{"label": "Fixture"}}
		if method == "server.checkOtlpEndpoint" {
			p["signal"] = "traces"
			p["url"] = strings.TrimSuffix(s.config.RatesURL, "/rates") + "/otlp"
		}
		fixture := oracleFixture{Method: method}
		if method == "server.updateServerWithProgress" {
			_, h, e := s.Subscribe(context.Background(), method, p)
			if !h || e == nil {
				t.Fatal("expected standalone progress subscription error")
			}
			fixture.Error = e.(*Error).Wire()
		} else {
			v, h, e := s.Dispatch(context.Background(), method, p)
			if !h {
				t.Fatalf("missing additional method %s", method)
			}
			fixture.Value = v
			if e != nil {
				var typed interface{ Wire() map[string]any }
				if !errors.As(e, &typed) {
					t.Fatalf("untyped %s: %v", method, e)
				}
				fixture.Error = typed.Wire()
			}
		}
		fixtures = append(fixtures, fixture)
	}
	// A managed installation without the launcher bridge must also fail honestly.
	s.config.InstallationKind = "desktop-managed"
	_, _, e := s.Dispatch(context.Background(), "server.updateServer", Object{"targetVersion": "1.2.3"})
	fixtures = append(fixtures, oracleFixture{Method: "server.updateServer", Error: e.(*Error).Wire()})
	if runtime.GOOS != "windows" {
		s.config.NpmRegistryURL = ""
		s.config.Command = func(context.Context, string, ...string) ([]byte, error) {
			return []byte(`{"version":"1.2.3","t3code":{"databaseMigration":110}}`), nil
		}
		fixtures = append(fixtures, oracleFixture{Method: "server.getNpmRelease", Value: dispatch(t, s, "server.getNpmRelease", Object{"spec": "1.2.3"})})
	}
	return fixtures
}
