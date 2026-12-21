package provider

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The mock executable is this test binary behind a temporary argv-only wrapper.
// Every test subprocess is local and no installed provider CLI is invoked.
func fixture(t *testing.T, driver, scenario string) (*Manager, Request, string) {
	t.Helper()
	dir := t.TempDir()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir, "mock-cli")
	content := "#!/bin/sh\nexec '" + strings.ReplaceAll(binary, "'", "'\\''") + "' -test.run=^TestCLIHelper$ -- \"$@\"\n"
	if err = os.WriteFile(script, []byte(content), 0700); err != nil {
		t.Fatal(err)
	}
	m, err := New(Config{BaseDir: dir, ProbeTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	capture := filepath.Join(dir, "capture.jsonl")
	req := Request{RunID: "run-1", ThreadID: "app-thread", Cwd: dir, Prompt: "你好，测试", ProviderInstanceID: "account-a", Model: "synthetic-model", Instance: map[string]any{"driver": driver, "config": map[string]any{"binaryPath": script, "homePath": filepath.Join(dir, "account-home"), "launchArgs": "--profile 'local mock'"}, "environment": []any{map[string]any{"name": "T3_PROVIDER_TEST_SCENARIO", "value": scenario}, map[string]any{"name": "T3_PROVIDER_TEST_CAPTURE", "value": capture}, map[string]any{"name": "GORACE", "value": "atexit_sleep_ms=0"}}}}
	return m, req, capture
}
func readCapture(t *testing.T, path string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var value map[string]any
		if err = json.Unmarshal([]byte(line), &value); err != nil {
			t.Fatal(err)
		}
		out = append(out, value)
	}
	return out
}
func TestCodexBoundedFork(t *testing.T) {
	for _, suffix := range []string{"ok", "later", "parent", "incomplete", "missing", "unsupported", "turn-failure"} {
		t.Run(suffix, func(t *testing.T) {
			m, req, capture := fixture(t, "codex", "codex-fork-"+suffix)
			req.ResumeID = "parent"
			req.Prompt = "portable history and prompt"
			req.Fork = &ForkSource{SessionID: "parent", TurnID: "boundary", NativePrompt: "prompt"}
			err := m.Run(t.Context(), req, func(e Event) {
				if strings.Contains(fmt.Sprint(e.Data), "later-private") {
					t.Errorf("unverified history exposed: %v", e)
				}
			})
			if (err != nil) != (suffix == "turn-failure") {
				t.Fatalf("unexpected result: %v", err)
			}
			wantMethods, wantPrompt := []string{"thread/fork", "turn/start"}, "prompt"
			if suffix != "ok" && suffix != "turn-failure" {
				wantMethods, wantPrompt = []string{"thread/fork", "thread/start", "turn/start"}, req.Prompt
			}
			var methods []string
			for _, msg := range readCapture(t, capture) {
				method, params := str(msg["method"]), obj(msg["params"])
				switch method {
				case "thread/fork":
					if params["threadId"] != "parent" || params["lastTurnId"] != "boundary" {
						t.Fatalf("unbounded fork: %v", params)
					}
				case "thread/start", "thread/resume":
					if params["threadId"] != nil || params["lastTurnId"] != nil {
						t.Fatalf("unexpected parent identifiers: %v", params)
					}
				case "turn/start":
					if params["threadId"] != "native-thread" || obj(params["input"].([]any)[0])["text"] != wantPrompt {
						t.Fatalf("wrong fork input: %v", params)
					}
				default:
					continue
				}
				methods = append(methods, method)
			}
			if !reflect.DeepEqual(methods, wantMethods) {
				t.Fatalf("got %v, want %v", methods, wantMethods)
			}
		})
	}
}

func TestCodexStreamResumeAndIsolation(t *testing.T) {
	m, req, capture := fixture(t, "codex", "codex")
	var events []Event
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for i, fresh := range []bool{false, true, false} {
		req.FreshContext = fresh
		req.RunID = fmt.Sprintf("run-%d", i)
		if err := m.Run(ctx, req, func(e Event) { events = append(events, e) }); err != nil {
			t.Fatal(err)
		}
	}
	text := ""
	complete := 0
	for _, e := range events {
		if e.Data["providerInstanceId"] != "account-a" || e.Data["threadId"] != "app-thread" {
			t.Fatalf("unscoped event: %#v", e)
		}
		if e.Type == "text.delta" {
			text += str(e.Data["delta"])
		}
		if e.Type == "turn.completed" {
			complete++
		}
	}
	if text != strings.Repeat("你好🌎", 3) || complete != 3 {
		t.Fatalf("text=%q completed=%d", text, complete)
	}
	frames := readCapture(t, capture)
	var methods []string
	for _, frame := range frames {
		switch str(frame["method"]) {
		case "thread/start":
			methods = append(methods, "thread/start")
		case "thread/resume":
			methods = append(methods, "thread/resume")
			if obj(frame["params"])["threadId"] != "native-thread" {
				t.Fatal(frame)
			}
		case "turn/start":
			p := obj(frame["params"])
			if p["approvalPolicy"] != "untrusted" || obj(p["sandboxPolicy"])["type"] != "readOnly" {
				t.Fatalf("unsafe default policy: %#v", p)
			}
		}
	}
	if !reflect.DeepEqual(methods, []string{"thread/start", "thread/start", "thread/resume"}) {
		t.Fatalf("session methods = %v", methods)
	}
	// A different instance with the same app thread may not reuse account A's ID.
	req.ProviderInstanceID = "account-b"
	req.RunID = "other-account"
	if err := m.Run(ctx, req, nil); err != nil {
		t.Fatal(err)
	}
	frames = readCapture(t, capture)
	starts := 0
	for _, frame := range frames {
		if frame["method"] == "thread/start" {
			starts++
		}
	}
	if starts != 3 {
		t.Fatalf("native resume leaked across accounts: starts=%d", starts)
	}
}
func TestNativeApprovalResponses(t *testing.T) {
	for _, driver := range []string{"codex", "claudeAgent"} {
		t.Run(driver, func(t *testing.T) {
			m, req, capture := fixture(t, driver, driver+"-approval")
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			approvals, tools := 0, 0
			err := m.Run(ctx, req, func(e Event) {
				if e.Type == "approval.requested" {
					approvals++
					result := map[string]any{"decision": "accept"}
					if driver == "claudeAgent" {
						result = map[string]any{"behavior": "allow", "updatedInput": e.Data["input"]}
					}
					if err := m.Respond(req.RunID, str(e.Data["requestId"]), result); err != nil {
						t.Error(err)
					}
				}
				if e.Type == "tool.completed" {
					tools++
				}
			})
			if err != nil || approvals != 1 || tools != 1 {
				t.Fatalf("err=%v approvals=%d completedTools=%d", err, approvals, tools)
			}
			frames := readCapture(t, capture)
			found := false
			for _, frame := range frames {
				if frame["id"] == "approval-native" && obj(frame["result"])["decision"] == "accept" {
					found = true
				}
				if obj(frame["response"])["request_id"] == "approval-native" && obj(obj(frame["response"])["response"])["behavior"] == "allow" {
					found = true
				}
			}
			if !found {
				t.Fatal("native approval result was not sent")
			}
		})
	}
}
func TestForkSourceNeverResumesAnotherDriver(t *testing.T) {
	m, req, capture := fixture(t, "claudeAgent", "claudeAgent")
	if err := m.Run(t.Context(), req, nil); err != nil {
		t.Fatal(err)
	}
	req.RunID = "portable-fork"
	req.Fork = &ForkSource{SessionID: "parent-id", TurnID: "boundary-id", NativePrompt: "native-only"}
	req.Prompt = "portable-only"
	if err := m.Run(t.Context(), req, nil); err != nil {
		t.Fatal(err)
	}
	frames := fmt.Sprint(readCapture(t, capture))
	for _, forbidden := range []string{"--resume", "--fork-session", "parent-id", "boundary-id", "native-only", "native-session"} {
		if strings.Contains(frames, forbidden) {
			t.Fatalf("unexpected %q in portable fork", forbidden)
		}
	}
	if !strings.Contains(frames, "portable-only") {
		t.Fatal("missing portable prompt")
	}
}

func TestClaudeStreamedAgentReportsExecutionModeOnce(t *testing.T) {
	m, req, _ := fixture(t, "claudeAgent", "claude-agent-mode")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	starts, modes, ends := map[string]int{}, map[string]int{}, map[string]string{}
	err := m.Run(ctx, req, func(e Event) {
		id := str(e.Data["id"])
		switch e.Type {
		case "subagent.started":
			starts[id]++
		case "subagent.progress":
			modes[id]++
			if e.Data["background"] != (id == "background") || e.Data["prompt"] != "child-canary" {
				t.Error("unexpected Agent execution metadata")
			}
		case "subagent.completed":
			ends[id] = str(e.Data["status"])
		case "tool.started", "tool.delta", "tool.completed":
			t.Error("duplicate ordinary Agent tool event")
		}
	})
	if err != nil || starts["foreground"] != 1 || starts["background"] != 1 || modes["foreground"] != 1 || modes["background"] != 1 || ends["foreground"] != "completed" || ends["background"] != "interrupted" {
		t.Fatalf("starts=%v ends=%v err=%v", starts, ends, err)
	}
}

func TestClaudeNoTurnDoesNotSilentlyComplete(t *testing.T) {
	for _, scenario := range []string{"claude-no-turn", "claude-stale-first", "claude-result-only", "claude-empty-first", "claude-empty-stream"} {
		t.Run(scenario, func(t *testing.T) {
			m, req, _ := fixture(t, "claudeAgent", scenario)
			req.ResumeID = "previous-session"
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			var text string
			done := 0
			err := m.Run(ctx, req, func(e Event) {
				if e.Type == "session.started" && e.Data["resumeId"] == "wrong-session" || e.Type == "usage" {
					t.Error("provisional result affected current session or billing")
				}
				if e.Type == "text.delta" {
					text += str(e.Data["delta"])
				}
				if e.Type == "turn.completed" {
					done++
				}
			})
			if scenario == "claude-no-turn" {
				if err == nil || !strings.Contains(err.Error(), "no reply") || done != 0 || text != "" {
					t.Fatalf("false success: %v, done=%d", err, done)
				}
			} else if err != nil || text != "actual answer" || done != 1 {
				t.Fatalf("incorrect result: %v text=%q done=%d", err, text, done)
			}
		})
	}
}
func TestClaudePartialMessagesAndOptions(t *testing.T) {
	m, req, capture := fixture(t, "claudeAgent", "claudeAgent")
	req.RuntimeMode = "auto-accept-edits"
	req.ResumeID = "previous-session"
	req.Options = map[string]any{"effort": "medium"}
	text, reasoning := "", ""
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := m.Run(ctx, req, func(e Event) {
		if e.Type == "text.delta" {
			text += str(e.Data["delta"])
		}
		if e.Type == "reasoning.delta" {
			reasoning += str(e.Data["delta"])
		}
	}); err != nil {
		t.Fatal(err)
	}
	if text != "你好🌎" || reasoning != "想一下" {
		t.Fatalf("duplicated/lost partial output: text=%q reasoning=%q", text, reasoning)
	}
	frames := readCapture(t, capture)
	args := frames[0]["argv"].([]any)
	join := fmt.Sprint(args)
	for _, value := range []string{"--permission-mode acceptEdits", "--resume previous-session", "--effort medium", "--profile local mock"} {
		if !strings.Contains(join, value) {
			t.Fatalf("missing %q in %s", value, join)
		}
	}
	if frames[0]["configHome"] != filepath.Join(req.Cwd, "account-home") {
		t.Fatal("custom Claude home was not used")
	}
}
func TestCancellationSendsNativeInterrupt(t *testing.T) {
	for _, driver := range []string{"codex", "claudeAgent"} {
		t.Run(driver, func(t *testing.T) {
			m, req, capture := fixture(t, driver, driver+"-hang")
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			unrelated := exec.Command("/bin/sh", "-c", "read line")
			input, err := unrelated.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err = unrelated.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() { input.Close(); _ = unrelated.Wait() }()
			err = m.Run(ctx, req, func(e Event) {
				if e.Type == "turn.started" {
					cancel()
				}
			})
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("unexpected cancellation: %v", err)
			}
			if err = unrelated.Process.Signal(syscall.Signal(0)); err != nil {
				t.Fatalf("unrelated process was killed: %v", err)
			}
			frames := readCapture(t, capture)
			found := false
			for _, frame := range frames {
				if frame["method"] == "turn/interrupt" || obj(frame["request"])["subtype"] == "interrupt" {
					found = true
				}
			}
			if !found {
				t.Fatal("native interrupt not received")
			}
		})
	}
}
func TestProviderFailuresDoNotSucceed(t *testing.T) {
	for _, scenario := range []string{"codex-error", "codex-exit", "codex-malformed", "claudeAgent-error", "claudeAgent-exit"} {
		t.Run(scenario, func(t *testing.T) {
			driver := "codex"
			if strings.HasPrefix(scenario, "claude") {
				driver = "claudeAgent"
			}
			m, req, _ := fixture(t, driver, scenario)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			completed := false
			err := m.Run(ctx, req, func(e Event) {
				if e.Type == "turn.completed" {
					completed = true
				}
			})
			if err == nil || completed {
				t.Fatalf("failure returned success: %v complete=%v", err, completed)
			}
		})
	}
}
func TestDisabledUnsupportedAndSecrets(t *testing.T) {
	m, req, _ := fixture(t, "codex", "codex")
	req.Instance["enabled"] = false
	if err := m.Run(context.Background(), req, nil); err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Fatal(err)
	}
	req.Instance["enabled"] = true
	req.Instance["driver"] = "unsupported"
	if err := m.Run(context.Background(), req, nil); err == nil || !strings.Contains(err.Error(), "unsupported") {
		t.Fatal(err)
	}
	req.Instance["driver"] = "claudeAgent"
	for _, disallowed := range []string{"agy-cli/gemini-4-neon", "antigravity/claude-opus-5-5"} {
		req.Model = disallowed
		if err := m.Run(context.Background(), req, nil); err == nil || !strings.Contains(err.Error(), "not supported") {
			t.Fatalf("expected disallowed model error for %s, got %v", disallowed, err)
		}
	}
	req.Model = ""
	req.Instance["driver"] = "codex"
	req.Instance["environment"] = []any{map[string]any{"name": "TOKEN", "value": map[string]any{"secretId": "unresolved"}}}
	if err := m.Run(context.Background(), req, nil); err == nil {
		t.Fatal("unresolved secret accepted")
	}
	t.Setenv("ANTHROPIC_API_KEY", "must-not-inherit")
	t.Setenv("OPENAI_API_KEY", "must-not-inherit")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "host-session")
	cfg, err := m.resolve("codex", map[string]any{"driver": "codex"})
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range cfg.env {
		if strings.HasPrefix(v, "ANTHROPIC_API_KEY=") || strings.HasPrefix(v, "OPENAI_API_KEY=") || strings.HasPrefix(v, "CLAUDE_CODE_SESSION_ID=") {
			t.Fatalf("host identity inherited: %s", strings.SplitN(v, "=", 2)[0])
		}
	}
}
func TestSnapshotPassiveAndModels(t *testing.T) {
	m, req, capture := fixture(t, "claudeAgent", "claudeAgent")
	config := obj(req.Instance["config"])
	config["customModels"] = []any{
		"agy-cli/gemini-4-neon",
		map[string]any{"slug": "agy-cli/claude-opus-5-5", "name": "Disallowed"},
		"deepseek-local",
		map[string]any{"slug": "claude-opus-5-5", "name": "Local label", "capabilities": map[string]any{"customFuture": true}},
	}
	instances := map[string]any{"local": req.Instance, "unsupported": map[string]any{"driver": "unknown"}, "disabled": map[string]any{"driver": "codex", "enabled": false}}
	instances["old-google-account"] = map[string]any{"driver": "antigravity", "enabled": true, "config": map[string]any{"binaryPath": filepath.Join(filepath.Dir(capture), "missing-antigravity"), "customModels": []any{"agy-cli/banned", "gemini-3-pro"}}}
	if models := Models("antigravity", nil); len(models) != 0 {
		t.Fatalf("expected empty default models for unconfigured antigravity, got %#v", models)
	}
	if models := Models("antigravity", map[string]any{"models": []any{"gemini-3-pro"}, "customModels": []any{"agy-cli/banned", "antigravity/banned", "custom-model"}}); len(models) != 2 {
		t.Fatalf("expected only allowed antigravity models, got %#v", models)
	}
	snapshots, err := m.Snapshot(context.Background(), instances)
	if err != nil {
		t.Fatal(err)
	}
	sawAntigravity := false
	for _, snapshot := range snapshots {
		if snapshot["driver"] == "antigravity" {
			sawAntigravity = true
			if obj(snapshot["setup"])["canAuthenticate"] != true || obj(snapshot["setup"])["canInstall"] != true {
				t.Fatalf("expected antigravity setup capabilities, got %#v", snapshot["setup"])
			}
			for _, model := range snapshot["models"].([]map[string]any) {
				if IsDisallowedModelSlug(str(model["slug"])) {
					t.Fatalf("disallowed model leaked into antigravity snapshot: %v", model["slug"])
				}
			}
		}
		if snapshot["instanceId"] != "local" {
			continue
		}
		if snapshot["status"] != "ready" || obj(snapshot["auth"])["status"] != "authenticated" {
			t.Fatalf("snapshot status=%v auth=%v message=%v", snapshot["status"], snapshot["auth"], snapshot["message"])
		}
		found := false
		for _, model := range snapshot["models"].([]map[string]any) {
			if IsDisallowedModelSlug(str(model["slug"])) {
				t.Fatalf("disallowed agy-cli/antigravity model leaked into snapshot: %v", model["slug"])
			}
			if model["slug"] == "deepseek-local" {
				found = model["isCustom"] == true
			}
			if model["slug"] == "claude-opus-5-5" {
				caps := obj(model["capabilities"])
				if model["name"] != "Local label" || caps["customFuture"] != true || caps["optionDescriptors"] == nil {
					t.Fatalf("capabilities lost: %#v", model)
				}
			}
		}
		if !found {
			t.Fatal("custom model missing")
		}
	}
	if !sawAntigravity {
		t.Fatal("native antigravity missing from Snapshot")
	}
	frames := readCapture(t, capture)
	if len(frames) != 2 {
		t.Fatalf("non-passive subprocesses ran: %#v", frames)
	}
	for _, frame := range frames {
		argv := fmt.Sprint(frame["argv"])
		if !strings.Contains(argv, "--version") && !strings.Contains(argv, "auth status --json") {
			t.Fatal(frame)
		}
	}
}
func TestMergeModelsPreservesFields(t *testing.T) {
	base := []map[string]any{{"slug": "synthetic", "name": "Original", "isCustom": false, "future": map[string]any{"a": true}, "capabilities": map[string]any{"optionDescriptors": []any{map[string]any{"id": "effort"}}, "extra": true}}}
	got := MergeModels(base, []any{map[string]any{"slug": "synthetic", "name": "Custom label", "capabilities": map[string]any{"another": true}}, "new-model"})
	if len(got) != 2 || got[0]["isCustom"] != false || obj(got[0]["capabilities"])["extra"] != true || obj(got[0]["capabilities"])["optionDescriptors"] == nil || got[1]["capabilities"] != nil {
		t.Fatal(got)
	}
	obj(got[0]["future"])["a"] = false
	if obj(base[0]["future"])["a"] != true {
		t.Fatal("model merge mutates original")
	}
}
func TestArgvAndPermissionMapping(t *testing.T) {
	args, err := splitArgs(`-c 'key="a b"' --empty "" $(literal) '中文'`)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"-c", `key="a b"`, "--empty", "", "$(literal)", "中文"}
	if !reflect.DeepEqual(args, want) {
		t.Fatalf("%#v", args)
	}
	if _, err = splitArgs(`"unfinished`); err == nil {
		t.Fatal("bad argv accepted")
	}
	for mode, want := range map[string]string{"approval-required": "default", "auto-accept-edits": "acceptEdits", "auto": "auto", "full-access": "bypassPermissions"} {
		got, err := claudePermission(Request{RuntimeMode: mode}, instanceConfig{})
		if err != nil || got != want {
			t.Fatalf("%s: %s %v", mode, got, err)
		}
	}
	if _, err = claudePermission(Request{}, instanceConfig{args: []string{"--dangerously-skip-permissions"}}); err == nil {
		t.Fatal("unexpected permission bypass")
	}
}

func TestCloseReleasesActiveRun(t *testing.T) {
	m, req, _ := fixture(t, "codex", "codex-hang")
	started := make(chan struct{})
	done := make(chan error, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	go func() {
		done <- m.Run(ctx, req, func(e Event) {
			if e.Type == "turn.started" {
				close(started)
			}
		})
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("provider did not start")
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("close returned run error %v", err)
	}
	if !m.Closed() {
		t.Fatal("manager did not close")
	}
	if _, err := m.Snapshot(context.Background(), nil); err == nil {
		t.Fatal("snapshot accepted after close")
	}
}

func TestCapabilitiesAndSelection(t *testing.T) {
	for _, driver := range []string{"codex", "claudeAgent", "antigravity", "unknown"} {
		caps := Capabilities(driver)
		if len(caps) != 12 {
			t.Fatalf("capability groups=%d", len(caps))
		}
		for _, value := range obj(caps["checkpointing"]) {
			if value != false {
				t.Fatalf("unimplemented checkpoints advertised: %s", driver)
			}
		}
		if obj(caps["threads"])["canRollbackThread"] != false {
			t.Fatal("unimplemented capability")
		}
		wantSteer := driver == "codex" || driver == "claudeAgent"
		for key, value := range obj(caps["subagents"]) {
			want := (key == "supportsSubagents" || key == "emitsSubagentLifecycle") && wantSteer || key == "canCloseSubagents" && driver == "claudeAgent"
			if value != want {
				t.Fatalf("%s %s=%v", driver, key, value)
			}
		}
		if obj(caps["turns"])["supportsActiveSteering"] != wantSteer {
			t.Fatalf("unexpected steering support for %s", driver)
		}
		obj(caps["turns"])["supportsActiveSteering"] = !wantSteer
		if obj(Capabilities(driver)["turns"])["supportsActiveSteering"] != wantSteer {
			t.Fatal("capabilities share mutable maps")
		}
	}
	req := Request{Model: "claude-opus-5-5", Prompt: "work", Options: map[string]any{"effort": "ultracode", "fastMode": true}}
	got, args, err := compileClaudeSelection(req, instanceConfig{})
	if err != nil || got.Options["effort"] != "xhigh" {
		t.Fatalf("effort not normalized: %#v %v", got.Options, err)
	}
	if !strings.Contains(fmt.Sprint(args), `"fastMode":true`) {
		t.Fatal(args)
	}
	if req.Options["effort"] != "ultracode" {
		t.Fatal("mutated caller options")
	}
	req.Model = "claude-sonnet-4-6"
	req.Options = map[string]any{"contextWindow": "1m", "effort": "ultrathink"}
	got, _, err = compileClaudeSelection(req, instanceConfig{})
	if err != nil || got.Model != "claude-sonnet-4-6[1m]" || got.Options["effort"] != nil || !strings.Contains(got.Prompt, "ultrathink") {
		t.Fatalf("catalog controls not compiled: %#v %v", got, err)
	}
}
func TestProcessOutputClosureAndBlockedInput(t *testing.T) {
	for _, scenario := range []string{"closed-stdout", "blocked-stdin"} {
		t.Run(scenario, func(t *testing.T) {
			m, req, _ := fixture(t, "codex", scenario)
			cfg, err := m.resolve(req.ProviderInstanceID, req.Instance)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
			defer cancel()
			p, err := startProcess(ctx, cfg, req.Cwd, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer p.close()
			if scenario == "blocked-stdin" {
				if err = p.write(map[string]any{"large": strings.Repeat("x", 4<<20)}); err == nil {
					t.Fatal("blocked input succeeded")
				}
				if ctx.Err() == nil {
					t.Fatal("blocked write ended before cancellation")
				}
			} else {
				select {
				case _, ok := <-p.frames:
					if ok {
						t.Fatal("unexpected frame")
					}
				case <-ctx.Done():
					t.Fatal("stdout EOF did not arrive")
				}
				if err = p.exitError(ctx); err == nil {
					t.Fatal("output closure reported success")
				}
			}
		})
	}
}
func TestUnresolvedAttachmentIsNotDropped(t *testing.T) {
	m, req, _ := fixture(t, "codex", "codex")
	req.Attachments = []any{map[string]any{"type": "image", "id": "unresolved-asset", "name": "test image"}}
	if err := m.Run(context.Background(), req, nil); err == nil || !strings.Contains(err.Error(), "resolved local path") {
		t.Fatalf("unresolved attachment ignored: %v", err)
	}
}

func TestCLIHelper(t *testing.T) {
	scenario := os.Getenv("T3_PROVIDER_TEST_SCENARIO")
	if scenario == "" {
		return
	}
	capture := func(value any) {
		f, err := os.OpenFile(os.Getenv("T3_PROVIDER_TEST_CAPTURE"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			os.Exit(20)
		}
		_ = json.NewEncoder(f).Encode(value)
		_ = f.Close()
	}
	argv := []string{}
	for i, arg := range os.Args {
		if arg == "--" {
			argv = os.Args[i+1:]
			break
		}
	}
	capture(map[string]any{"argv": argv, "configHome": os.Getenv("CLAUDE_CONFIG_DIR"), "codexHome": os.Getenv("CODEX_HOME")})
	for _, arg := range argv {
		if arg == "--version" {
			fmt.Println("mock-cli 9.8.7")
			os.Exit(0)
		}
	}
	if len(argv) > 1 && argv[0] == "auth" && argv[1] == "status" {
		fmt.Println(`{"loggedIn":true,"authMethod":"api_key"}`)
		os.Exit(0)
	}
	if len(argv) > 1 && argv[0] == "login" && argv[1] == "status" {
		fmt.Println("Logged in using local fixture")
		os.Exit(0)
	}
	send := func(value any) {
		b, _ := json.Marshal(value)
		b = append(b, '\n')
		for len(b) > 0 {
			n := 3
			if n > len(b) {
				n = len(b)
			}
			_, _ = os.Stdout.Write(b[:n])
			b = b[n:]
		}
	}
	// Fill stderr beyond a pipe's capacity to prove it is always drained.
	_, _ = os.Stderr.WriteString(strings.Repeat("local fixture diagnostics\n", 20000))
	if scenario == "blocked-stdin" || scenario == "closed-stdout" {
		if scenario == "closed-stdout" {
			_ = os.Stdout.Close()
		}
		signals := make(chan os.Signal, 1)
		signal.Notify(signals, syscall.SIGTERM)
		<-signals
		os.Exit(0)
	}
	reader := bufio.NewScanner(os.Stdin)
	reader.Buffer(make([]byte, 4096), 16<<20)
	read := func() map[string]any {
		if !reader.Scan() {
			os.Exit(21)
		}
		var value map[string]any
		if json.Unmarshal(reader.Bytes(), &value) != nil {
			os.Exit(22)
		}
		capture(value)
		return value
	}
	if strings.HasPrefix(scenario, "codex") {
		for {
			msg := read()
			method := str(msg["method"])
			result := map[string]any{}
			switch method {
			case "initialize":
				if strings.HasSuffix(scenario, "-error") {
					send(map[string]any{"id": msg["id"], "error": map[string]any{"code": -1, "message": "synthetic refusal"}})
					os.Exit(0)
				}
				if strings.HasSuffix(scenario, "-exit") {
					os.Exit(7)
				}
				if strings.HasSuffix(scenario, "-malformed") {
					fmt.Println("not-json")
					os.Exit(0)
				}
			case "initialized":
				continue
			case "thread/start", "thread/resume":
				result = map[string]any{"thread": map[string]any{"id": "native-thread"}}
			case "thread/fork":
				turn := map[string]any{"id": "boundary", "status": "completed"}
				thread := map[string]any{"id": "native-thread", "forkedFromId": "parent", "turns": []any{turn}}
				switch scenario {
				case "codex-fork-unsupported":
					send(map[string]any{"id": msg["id"], "error": map[string]any{"code": -32601, "message": "unsupported"}})
					continue
				case "codex-fork-later":
					thread["turns"] = []any{turn, map[string]any{"id": "later-private", "status": "completed"}}
				case "codex-fork-parent":
					thread["id"] = "parent"
				case "codex-fork-incomplete":
					turn["status"] = "inProgress"
				case "codex-fork-missing":
					delete(thread, "turns")
				}
				result = map[string]any{"thread": thread}
				send(map[string]any{"method": "thread/started", "params": result})
			case "turn/start":
				if scenario == "codex-fork-turn-failure" {
					send(map[string]any{"id": msg["id"], "error": map[string]any{"code": -1, "message": "turn failed"}})
					os.Exit(0)
				}
				send(map[string]any{"id": msg["id"], "result": map[string]any{"turn": map[string]any{"id": "native-turn"}}})
				notify := func(method string, p map[string]any) {
					p["threadId"] = "native-thread"
					p["turnId"] = "native-turn"
					send(map[string]any{"method": method, "params": p})
				}
				notify("turn/started", map[string]any{"turn": map[string]any{"id": "native-turn"}})
				if scenario == "codex-children" {
					codexChildrenFixture(send, notify)
				}
				if scenario == "codex-blocked-steer" {
					// Consume one byte, then finish without draining the oversized frame.
					if _, err := os.Stdin.Read(make([]byte, 1)); err != nil {
						os.Exit(25)
					}
					notify("turn/completed", map[string]any{"turn": map[string]any{"id": "native-turn", "status": "completed"}})
					signals := make(chan os.Signal, 1)
					signal.Notify(signals, syscall.SIGTERM)
					<-signals
					os.Exit(0)
				}
				if strings.HasPrefix(scenario, "codex-multi") {
					first, second := read(), read()
					if scenario == "codex-multi-cancel" {
						notify("item/agentMessage/delta", map[string]any{"itemId": "progress", "delta": "received"})
					}
					third := read()
					if scenario == "codex-multi-quit" {
						os.Exit(7)
					}
					send(map[string]any{"id": third["id"], "result": map[string]any{"turnId": "native-turn"}})
					send(map[string]any{"id": second["id"], "error": map[string]any{"message": "rejected"}})
					send(map[string]any{"id": second["id"], "result": map[string]any{"turnId": "native-turn"}})
					send(map[string]any{"id": first["id"], "result": map[string]any{"turnId": "native-turn"}})
				}
				if scenario == "codex-steer" {
					first := read()
					send(map[string]any{"id": "other", "result": map[string]any{"turnId": "native-turn"}})
					send(map[string]any{"id": first["id"], "error": map[string]any{"message": "steer rejected"}})
					second := read()
					send(map[string]any{"id": first["id"], "error": map[string]any{"message": "late"}})
					send(map[string]any{"id": second["id"], "result": map[string]any{"turnId": "native-turn"}})
				}
				if scenario == "codex-cancel-steer" {
					first := read()
					notify("item/agentMessage/delta", map[string]any{"itemId": "progress", "delta": "received"})
					second := read()
					send(map[string]any{"id": first["id"], "result": map[string]any{"turnId": "native-turn"}})
					send(map[string]any{"id": second["id"], "result": map[string]any{"turnId": "wrong-turn"}})
				}
				if strings.HasSuffix(scenario, "-hang") {
					for {
						msg = read()
						if msg["method"] == "turn/interrupt" {
							os.Exit(0)
						}
					}
				}
				if strings.HasSuffix(scenario, "-approval") {
					notify("item/started", map[string]any{"item": map[string]any{"id": "native-tool", "type": "commandExecution", "command": "pwd"}})
					send(map[string]any{"id": "approval-native", "method": "item/commandExecution/requestApproval", "params": map[string]any{"threadId": "native-thread", "turnId": "native-turn", "itemId": "native-tool"}})
					reply := read()
					if obj(reply["result"])["decision"] != "accept" {
						os.Exit(23)
					}
					notify("item/completed", map[string]any{"item": map[string]any{"id": "native-tool", "type": "commandExecution", "status": "completed"}})
				}
				notify("item/agentMessage/delta", map[string]any{"itemId": "native-message", "delta": "你好🌎"})
				// A child's completed turn must never settle its parent.
				send(map[string]any{"method": "turn/completed", "params": map[string]any{"threadId": "child-thread", "turn": map[string]any{"id": "child-turn", "status": "completed"}}})
				notify("turn/completed", map[string]any{"turn": map[string]any{"id": "native-turn", "status": "completed"}})
				os.Exit(0)
			}
			send(map[string]any{"id": msg["id"], "result": result})
		}
	}
	initial := read()
	if strings.HasSuffix(scenario, "-exit") {
		os.Exit(7)
	}
	if strings.HasSuffix(scenario, "-error") {
		send(map[string]any{"type": "result", "subtype": "error_during_execution", "is_error": true, "errors": []any{"synthetic failure"}})
		os.Exit(0)
	}
	send(map[string]any{"type": "system", "subtype": "init", "session_id": "native-session"})
	switch scenario {
	case "claude-no-turn":
		send(map[string]any{"type": "result", "subtype": "success", "result": "", "num_turns": 0})
		os.Exit(0)
	case "claude-empty-stream", "claude-empty-first", "claude-empty-rejected", "claude-empty-hang":
		send(map[string]any{"type": "result", "subtype": "success", "session_id": "wrong-session", "result": "  ", "num_turns": 0, "usage": map[string]any{"input_tokens": 12345}})
		time.Sleep(50 * time.Millisecond)
		switch scenario {
		case "claude-empty-hang":
			read()
			os.Exit(25)
		case "claude-empty-rejected":
			send(map[string]any{"type": "result", "subtype": "error_during_execution", "is_error": true, "result": "synthetic failure"})
		case "claude-empty-stream":
			send(map[string]any{"type": "assistant", "user_message_uuid": "old-id", "message": map[string]any{"id": "previous", "content": []any{map[string]any{"type": "text", "text": "stale"}}}})
			send(map[string]any{"type": "assistant", "user_message_uuid": initial["uuid"], "message": map[string]any{"id": "actual", "content": []any{map[string]any{"type": "text", "text": "actual answer"}}}})
			send(map[string]any{"type": "result", "subtype": "success"})
		case "claude-empty-first":
			send(map[string]any{"type": "result", "subtype": "success", "user_message_uuid": initial["uuid"], "result": "actual answer"})
		}
		os.Exit(0)
	case "claude-stale-first":
		send(map[string]any{"type": "result", "subtype": "success", "result": "stale", "user_message_uuid": "previous-id"})
		fallthrough
	case "claude-result-only":
		send(map[string]any{"type": "result", "subtype": "success", "result": "actual answer", "user_message_uuid": initial["uuid"]})
		os.Exit(0)
	}
	stream := func(event map[string]any) {
		send(map[string]any{"type": "stream_event", "session_id": "native-session", "event": event})
	}
	stream(map[string]any{"type": "message_start", "message": map[string]any{"id": "message-native"}})
	if strings.HasPrefix(scenario, "claude-children") {
		claudeChildrenFixture(scenario, send, read)
	}
	if scenario == "claude-agent-mode" {
		for i, id := range []string{"foreground", "background"} {
			block := map[string]any{"type": "tool_use", "id": id, "name": "Agent", "input": map[string]any{}}
			stream(map[string]any{"type": "content_block_start", "index": i, "content_block": block})
			stream(map[string]any{"type": "content_block_delta", "index": i, "delta": map[string]any{"type": "input_json_delta", "partial_json": "child-canary"}})
			input := map[string]any{"prompt": "child-canary"}
			if i == 1 {
				input["run_in_background"] = true
			}
			block["input"] = input
			full := map[string]any{"type": "assistant", "message": map[string]any{"id": "message-native", "content": []any{block}}}
			send(full)
			send(full)
			send(map[string]any{"type": "user", "message": map[string]any{"content": []any{map[string]any{"type": "tool_result", "tool_use_id": id, "content": "OK"}}}})
			send(full)
		}
	}
	if scenario == "claude-multi" {
		first, second, third := read(), read(), read()
		send(map[string]any{"type": "result", "subtype": "success", "user_message_uuid": initial["uuid"]})
		send(map[string]any{"type": "result", "subtype": "success", "num_turns": 0, "user_message_uuid": second["uuid"]})
		send(map[string]any{"type": "result", "subtype": "success", "user_message_uuids": []any{third["uuid"], first["uuid"]}})
		os.Exit(0)
	}
	if scenario == "claude-steer" {
		first := read()
		send(map[string]any{"type": "assistant", "user_message_uuid": first["uuid"], "message": map[string]any{"content": []any{}}})
		second := read()
		send(map[string]any{"type": "result", "subtype": "success", "user_message_uuid": initial["uuid"]})
		send(map[string]any{"type": "assistant", "user_message_uuids": []any{second["uuid"]}, "message": map[string]any{"content": []any{}}})
	}
	if strings.HasSuffix(scenario, "-hang") {
		for {
			msg := read()
			if obj(msg["request"])["subtype"] == "interrupt" {
				os.Exit(0)
			}
		}
	}
	if scenario == "claudeAgent-question" {
		input := map[string]any{"questions": []any{
			map[string]any{"question": "Which city?"},
			map[string]any{"question": "Which colors?", "multiSelect": true},
		}}
		send(map[string]any{"type": "control_request", "request_id": "ask", "request": map[string]any{"subtype": "can_use_tool", "tool_name": "AskUserQuestion", "input": input}})
		read()
	}
	if strings.HasSuffix(scenario, "-approval") {
		stream(map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "tool_use", "id": "native-tool", "name": "Bash", "input": map[string]any{"command": "pwd"}}})
		send(map[string]any{"type": "control_request", "request_id": "approval-native", "request": map[string]any{"subtype": "can_use_tool", "tool_name": "Bash", "input": map[string]any{"command": "pwd"}}})
		reply := read()
		if obj(obj(reply["response"])["response"])["behavior"] != "allow" {
			os.Exit(23)
		}
		send(map[string]any{"type": "user", "message": map[string]any{"content": []any{map[string]any{"type": "tool_result", "tool_use_id": "native-tool", "content": "/mock"}}}})
	}
	stream(map[string]any{"type": "content_block_delta", "index": 1, "delta": map[string]any{"type": "text_delta", "text": "你好🌎"}})
	stream(map[string]any{"type": "content_block_delta", "index": 2, "delta": map[string]any{"type": "thinking_delta", "thinking": "想一下"}})
	send(map[string]any{"type": "assistant", "message": map[string]any{"id": "message-native", "content": []any{map[string]any{"type": "text", "text": "你好🌎"}, map[string]any{"type": "thinking", "thinking": "想一下"}}}})
	send(map[string]any{"type": "result", "subtype": "success", "is_error": false, "session_id": "native-session", "result": "你好🌎", "usage": map[string]any{"input_tokens": 1, "output_tokens": 2}})
	os.Exit(0)
}
