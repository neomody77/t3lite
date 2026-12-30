package provider

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func acpFixture(t *testing.T, scenario string) (*Manager, Request, string) {
	t.Helper()
	dir := t.TempDir()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir, "mock-acp")
	content := "#!/bin/sh\nexec '" + strings.ReplaceAll(binary, "'", "'\\''") + "' -test.run=^TestACPHelper$ -- \"$@\"\n"
	if err = os.WriteFile(script, []byte(content), 0o700); err != nil {
		t.Fatal(err)
	}
	m, err := New(Config{BaseDir: dir, ProbeTimeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	capture := filepath.Join(dir, "capture.jsonl")
	req := Request{
		RunID:              "acp-run-1",
		ThreadID:           "app-thread-acp",
		Cwd:                dir,
		Prompt:             "hello antigravity",
		ProviderInstanceID: "antigravity",
		Model:              "gemini-3-pro",
		RuntimeMode:        "approval-required",
		Instance: map[string]any{
			"driver":  "antigravity",
			"enabled": true,
			"config": map[string]any{
				"binaryPath": script,
			},
			"environment": []any{
				map[string]any{"name": "T3_ACP_TEST_SCENARIO", "value": scenario},
				map[string]any{"name": "T3_ACP_TEST_CAPTURE", "value": capture},
				map[string]any{"name": "GORACE", "value": "atexit_sleep_ms=0"},
			},
		},
	}
	return m, req, capture
}

func TestACPTurnStreamingResumeAndBounds(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "must-not-leak-to-antigravity")
	t.Setenv("OPENAI_API_KEY", "must-not-leak-to-antigravity")

	m, req, capture := acpFixture(t, "stream-bounds")
	req.RuntimeMode = "full-access"

	var events []Event
	if err := m.Run(context.Background(), req, func(e Event) { events = append(events, e) }); err != nil {
		t.Fatal(err)
	}

	var toolDeltaLen int
	var text strings.Builder
	var reasoning strings.Builder
	var gotStarted, gotTurnStarted, gotCompleted, gotUsage bool
	for _, ev := range events {
		switch ev.Type {
		case "session.started":
			gotStarted = ev.Data["resumeId"] == "acp-sess-1"
		case "turn.started":
			gotTurnStarted = ev.Data["nativeThreadId"] == "acp-sess-1"
		case "reasoning.delta":
			reasoning.WriteString(str(ev.Data["delta"]))
		case "text.delta":
			if !strings.HasPrefix(str(ev.Data["messageId"]), "msg:acp:") {
				t.Fatalf("expected segmented ACP messageId on text.delta, got %v", ev.Data["messageId"])
			}
			text.WriteString(str(ev.Data["delta"]))
		case "tool.delta":
			toolDeltaLen += len(str(ev.Data["delta"]))
		case "usage":
			gotUsage = true
		case "turn.completed":
			gotCompleted = true
		}
	}
	if !gotStarted || !gotTurnStarted || !gotCompleted || !gotUsage {
		t.Fatalf("missing turn lifecycle events: started=%v turnStarted=%v completed=%v usage=%v", gotStarted, gotTurnStarted, gotCompleted, gotUsage)
	}
	if reasoning.String() != "thinking step" {
		t.Fatalf("unexpected reasoning text %q", reasoning.String())
	}
	if text.String() != "final answer" {
		t.Fatalf("unexpected assistant text %q", text.String())
	}
	if toolDeltaLen > acpMaxToolOutputBytes {
		t.Fatalf("tool delta output exceeded %d bytes: got %d", acpMaxToolOutputBytes, toolDeltaLen)
	}

	frames := readCapture(t, capture)
	if len(frames) == 0 {
		t.Fatal("missing capture frames")
	}
	first := frames[0]
	argv := fmt.Sprint(first["argv"])
	if !strings.Contains(argv, "acp") || !strings.Contains(argv, "--gemini-dir") || !strings.Contains(argv, antigravityAppDataDirName) {
		t.Fatalf("unexpected antigravity CLI argv: %v", argv)
	}
	if first["leakedAnthropic"] != "" || first["leakedOpenai"] != "" {
		t.Fatalf("scrubbed provider env keys leaked: %#v", first)
	}
	if first["forceFileStorage"] != "1" || str(first["geminiHome"]) == "" || str(first["tmpdir"]) == "" {
		t.Fatalf("missing isolated ACP env: %#v", first)
	}
	var sawModeDefault, sawSetModel bool
	for _, f := range frames {
		if str(f["method"]) == "session/set_mode" {
			params := obj(f["params"])
			if str(params["modeId"]) == "yolo" || str(params["modeId"]) == "auto_edit" {
				t.Fatalf("forbidden mode sent to antigravity acp: %#v", params)
			}
			if str(params["modeId"]) == "default" {
				sawModeDefault = true
			}
		}
		if str(f["method"]) == "session/set_model" && str(obj(f["params"])["modelId"]) == "gemini-3-pro" {
			sawSetModel = true
		}
	}
	if !sawModeDefault || !sawSetModel {
		t.Fatalf("expected set_mode=default and set_model, got mode=%v model=%v", sawModeDefault, sawSetModel)
	}

	// Second turn in the same thread should resume and suppress history replay chunks.
	req2 := req
	req2.RunID = "acp-run-2"
	req2.Prompt = "follow up"
	var events2 []Event
	if err := m.Run(context.Background(), req2, func(e Event) { events2 = append(events2, e) }); err != nil {
		t.Fatal(err)
	}
	var resumedText strings.Builder
	for _, ev := range events2 {
		if ev.Type == "text.delta" {
			resumedText.WriteString(str(ev.Data["delta"]))
		}
	}
	if strings.Contains(resumedText.String(), "REPLAYED HISTORY") || resumedText.String() != "resumed reply" {
		t.Fatalf("expected replayed history suppressed and only resumed reply, got %q", resumedText.String())
	}
}

func TestACPResumeAlwaysAppliesModel(t *testing.T) {
	m, req, capture := acpFixture(t, "resume-model-stale")
	req.ResumeID = "acp-sess-1"
	req.Model = "gemini-3-pro"
	if err := m.Run(context.Background(), req, func(Event) {}); err != nil {
		t.Fatal(err)
	}
	var sawLoad, sawSetModel bool
	for _, f := range readCapture(t, capture) {
		switch str(f["method"]) {
		case "session/load":
			sawLoad = true
		case "session/set_model":
			if str(obj(f["params"])["modelId"]) == "gemini-3-pro" {
				sawSetModel = true
			}
		}
	}
	if !sawLoad || !sawSetModel {
		t.Fatalf("expected session/load and session/set_model on resume even when currentModelId matches, got load=%v setModel=%v", sawLoad, sawSetModel)
	}
}

func TestACPMessageIdentityAcrossTool(t *testing.T) {
	for _, tc := range []struct {
		name, nextID string
		want         []string
	}{
		{"same", "a", []string{"prefix", "next"}},
		{"different", "b", []string{"pre", "fix", "next"}},
		{"missing", "", []string{"pre", "fixnext"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var completed, tools []string
			texts := map[string]string{}
			s := &acpSession{
				tools:       map[string]map[string]any{},
				toolOutputs: map[string]*acpBoundedText{},
				emit: func(kind string, data map[string]any) {
					id := str(data["messageId"])
					switch kind {
					case "text.delta":
						texts[id] += str(data["delta"])
					case "text.completed":
						completed = append(completed, texts[id])
					case "tool.started", "tool.completed":
						tools = append(tools, kind+":"+str(data["itemId"]))
					}
				},
			}
			for _, update := range []map[string]any{
				{"sessionUpdate": "agent_message_chunk", "messageId": "a", "content": map[string]any{"type": "text", "text": "pre"}},
				{"sessionUpdate": "tool_call", "toolCallId": "git", "title": "git status"},
				{"sessionUpdate": "tool_call_update", "toolCallId": "git", "status": "completed"},
				{"sessionUpdate": "agent_message_chunk", "messageId": tc.nextID, "content": map[string]any{"type": "text", "text": "fix"}},
				{"sessionUpdate": "agent_message_chunk", "messageId": "c", "content": map[string]any{"type": "text", "text": "next"}},
			} {
				if err := s.handleSessionUpdate(map[string]any{"update": update}); err != nil {
					t.Fatal(err)
				}
			}
			s.finishMessage()
			if len(texts) != len(tc.want) || !slices.Equal(completed, tc.want) {
				t.Fatalf("got %q across %d IDs, want %q", completed, len(texts), tc.want)
			}
			if strings.Join(tools, ",") != "tool.started:git,tool.completed:git" {
				t.Fatalf("unexpected tools %v", tools)
			}
		})
	}
}

func TestACPMessageSegmentationOnToolThoughtAndSteer(t *testing.T) {
	var events []Event
	s := &acpSession{
		turnID:    "run-1",
		sessionID: "sess-1",
		emit: func(eventType string, data map[string]any) {
			events = append(events, Event{Type: eventType, Data: data})
		},
		tools:       map[string]map[string]any{},
		toolOutputs: map[string]*acpBoundedText{},
	}
	update := func(u map[string]any) {
		if err := s.handleSessionUpdate(map[string]any{"update": u}); err != nil {
			t.Fatal(err)
		}
	}
	update(map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "before tool "}})
	update(map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "part 2"}})
	update(map[string]any{"sessionUpdate": "tool_call", "toolCallId": "tool-1", "title": "run"})
	update(map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "after tool"}})
	update(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "tool-1", "status": "completed"})
	update(map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": " still after tool"}})
	s.finishMessage() // steer boundary
	update(map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "after steer"}})
	update(map[string]any{"sessionUpdate": "agent_thought_chunk", "content": map[string]any{"type": "text", "text": "thinking"}})
	update(map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "after thought"}})
	s.finishMessage()

	var completed []string
	grouped := map[string]string{}
	for _, ev := range events {
		switch ev.Type {
		case "text.delta":
			id := str(ev.Data["messageId"])
			grouped[id] += str(ev.Data["delta"])
		case "text.completed":
			completed = append(completed, str(ev.Data["messageId"]))
		}
	}
	if len(completed) != 4 {
		t.Fatalf("expected 4 completed message segments, got %d: %v", len(completed), events)
	}
	wantTexts := []string{"before tool part 2", "after tool still after tool", "after steer", "after thought"}
	seen := map[string]bool{}
	for i, id := range completed {
		if id == "" || seen[id] {
			t.Fatalf("invalid or duplicate messageId at %d: %q", i, id)
		}
		seen[id] = true
		if grouped[id] != wantTexts[i] {
			t.Fatalf("segment %d: got %q, want %q", i, grouped[id], wantTexts[i])
		}
	}
}

func TestACPPermissionsQuestionsAndUnknownRequest(t *testing.T) {
	m, req, capture := acpFixture(t, "permissions-and-question")
	req.RuntimeMode = "approval-required"

	var mu sync.Mutex
	var events []Event
	errCh := make(chan error, 1)
	go func() {
		errCh <- m.Run(context.Background(), req, func(e Event) {
			mu.Lock()
			events = append(events, e)
			mu.Unlock()
			switch e.Type {
			case "approval.requested":
				go func(reqID string) {
					_ = m.Respond(req.RunID, reqID, map[string]any{"decision": "accept"})
				}(str(e.Data["requestId"]))
			case "question.requested":
				go func(reqID, qID string) {
					_ = m.Respond(req.RunID, reqID, map[string]any{
						"answers": map[string]any{
							qID: map[string]any{"answers": []any{"Option B"}},
						},
					})
				}(str(e.Data["requestId"]), str(e.Data["toolCallId"]))
			}
		})
	}()
	if err := <-errCh; err != nil {
		t.Fatal(err)
	}

	var sawApproval, sawQuestion bool
	for _, e := range events {
		if e.Type == "approval.requested" {
			sawApproval = true
		}
		if e.Type == "question.requested" {
			sawQuestion = true
		}
	}
	if !sawApproval || !sawQuestion {
		t.Fatalf("expected approval.requested and question.requested, got approval=%v question=%v", sawApproval, sawQuestion)
	}

	frames := readCapture(t, capture)
	var sawUnknownReject, sawAcceptReply, sawQuestionReply bool
	for _, f := range frames {
		switch fmt.Sprint(f["id"]) {
		case "99":
			if e := obj(f["error"]); e != nil {
				if code, ok := asInt(e["code"]); ok && code == -32601 {
					sawUnknownReject = true
				}
			}
		case "101":
			if out := obj(obj(f["result"])["outcome"]); str(out["optionId"]) == "opt-allow-once" {
				sawAcceptReply = true
			}
		case "102":
			if out := obj(obj(f["result"])["outcome"]); str(out["optionId"]) == "opt-b" {
				sawQuestionReply = true
			}
		}
	}
	if !sawUnknownReject || !sawAcceptReply || !sawQuestionReply {
		t.Fatalf("missing expected ACP responses: unknown=%v accept=%v question=%v", sawUnknownReject, sawAcceptReply, sawQuestionReply)
	}

	// Verify auto-accept-edits auto-approves edit tool calls silently.
	m2, req2, _ := acpFixture(t, "auto-edit-only")
	req2.RuntimeMode = "auto-accept-edits"
	var sawInteractiveApproval bool
	if err := m2.Run(context.Background(), req2, func(e Event) {
		if e.Type == "approval.requested" {
			sawInteractiveApproval = true
		}
	}); err != nil {
		t.Fatal(err)
	}
	if sawInteractiveApproval {
		t.Fatal("expected edit tool call to auto-approve under auto-accept-edits")
	}
}

func TestACPAntigravitySteeringVersion(t *testing.T) {
	for version, want := range map[string]bool{
		"": false, "unknown": false, "1.5": false, "1.4.99": false, "1.5.0-rc.1": false,
		"1.5.0": true, "v1.5.0+build.2": true, "1.10.0": true, "2.0.0": true,
	} {
		if got := antigravityPromptSteering(version); got != want {
			t.Errorf("version %q: steering = %v, want %v", version, got, want)
		}
	}
}

func TestACPSteer(t *testing.T) {
	for _, scenario := range []string{"steer-old", "steer-first", "steer-last", "steer-supersede-cancel", "steer-reject", "steer-late-reject", "steer-invalid", "steer-stop"} {
		t.Run(scenario, func(t *testing.T) {
			m, req, capture := acpFixture(t, scenario)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			steerCtx, cancelSteer := context.WithCancel(ctx)
			defer cancelSteer()
			started := make(chan struct{})
			done := make(chan error, 1)
			var events []string
			var reason string
			go func() {
				done <- m.Run(ctx, req, func(e Event) {
					switch e.Type {
					case "session.started":
						if supported := obj(obj(e.Data["capabilities"])["turns"])["supportsActiveSteering"]; supported != (scenario != "steer-old") {
							t.Errorf("unexpected steering capability: %v", supported)
						}
						if accepts := obj(obj(e.Data["capabilities"])["turns"])["activeSteeringAcceptsAttachments"]; accepts != (scenario != "steer-old") {
							t.Errorf("unexpected steering attachment capability: %v", accepts)
						}
						if m.Steer(ctx, req.RunID, Request{Prompt: "early"}) == nil {
							t.Error("accepted steer before original prompt")
						}
					case "turn.started":
						close(started)
					case "text.delta":
						events = append(events, str(e.Data["delta"]))
						if scenario == "steer-stop" {
							cancelSteer()
						}
					case "turn.completed":
						events = append(events, e.Type)
						reason = str(e.Data["stopReason"])
					}
				})
			}()
			select {
			case <-started:
			case err := <-done:
				if scenario != "steer-old" || err != nil {
					t.Fatalf("run ended before steer: %v", err)
				}
				return
			}
			err := m.Steer(steerCtx, req.RunID, Request{Prompt: "change course"})
			switch scenario {
			case "steer-old":
				if err == nil {
					t.Fatal("steered pre-1.5 agent")
				}
			case "steer-reject", "steer-late-reject":
				if err == nil || !strings.Contains(err.Error(), "rejected") {
					t.Fatalf("steer rejection: %v", err)
				}
			case "steer-stop", "steer-invalid":
				if !errors.Is(err, ErrSteerUnconfirmed) {
					t.Fatalf("unconfirmed steer: %v", err)
				}
			default:
				if err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "steer-stop" {
				if err := m.Interrupt(req.RunID); err != nil {
					t.Fatalf("caller cancellation ended the live run: %v", err)
				}
			}
			runErr := <-done
			if scenario == "steer-stop" {
				if !errors.Is(runErr, context.Canceled) || !slices.Equal(events, []string{"still live"}) {
					t.Fatalf("stop: %v %v", runErr, events)
				}
			} else if runErr != nil {
				t.Fatal(runErr)
			} else if scenario == "steer-old" {
				return
			} else if scenario == "steer-supersede-cancel" {
				if !slices.Equal(events, []string{"steered chunk", "turn.completed"}) {
					t.Fatalf("unexpected supersede events: %v", events)
				}
				if reason != "end_turn" {
					t.Fatalf("expected end_turn from newer prompt, got %q", reason)
				}
			} else if !slices.Equal(events, []string{"still live", "turn.completed"}) {
				t.Fatalf("unexpected events: %v", events)
			} else if err == nil && reason != "max_tokens" {
				t.Fatalf("expected latest prompt result, got %q", reason)
			}
			var prompts []map[string]any
			cancels := 0
			for _, frame := range readCapture(t, capture) {
				switch frame["method"] {
				case "session/cancel":
					cancels++
				case "session/prompt":
					prompts = append(prompts, frame)
				}
			}
			if (scenario == "steer-stop" && cancels != 1) || (scenario != "steer-stop" && cancels != 0) || len(prompts) != 2 || prompts[0]["id"] == prompts[1]["id"] {
				t.Fatalf("prompts: %v cancels: %d", prompts, cancels)
			}
			params := obj(prompts[1]["params"])
			if blocks := objSlice(params["prompt"]); params["sessionId"] != "acp-sess-1" || len(blocks) != 1 || blocks[0]["text"] != "change course" {
				t.Fatalf("steer params: %v", params)
			}
		})
	}
}

func TestACPSteerWithAttachment(t *testing.T) {
	m, req, capture := acpFixture(t, "steer-first")
	attachPath := filepath.Join(t.TempDir(), "note.txt")
	if err := os.WriteFile(attachPath, []byte("hello attachment"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- m.Run(ctx, req, func(e Event) {
			if e.Type == "turn.started" {
				close(started)
			}
		})
	}()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("run ended before steer: %v", err)
	}
	if err := m.Steer(ctx, req.RunID, Request{
		Prompt: "check attached file",
		Attachments: []any{map[string]any{
			"path":     attachPath,
			"name":     "note.txt",
			"mimeType": "text/plain",
		}},
	}); err != nil {
		t.Fatalf("expected attachment steer to succeed: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var prompts []map[string]any
	for _, frame := range readCapture(t, capture) {
		if frame["method"] == "session/prompt" {
			prompts = append(prompts, frame)
		}
	}
	if len(prompts) != 2 {
		t.Fatalf("expected 2 session/prompt frames, got %d", len(prompts))
	}
	blocks := objSlice(obj(prompts[1]["params"])["prompt"])
	if len(blocks) != 1 || !strings.Contains(str(blocks[0]["text"]), "note.txt") || !strings.Contains(str(blocks[0]["text"]), "file://") {
		t.Fatalf("expected attachment URI in steer prompt, got %v", blocks)
	}
}

func TestACPCancellationSendsSessionCancel(t *testing.T) {
	m, req, capture := acpFixture(t, "cancel-wait")
	started := make(chan struct{})
	errCh := make(chan error, 1)
	go func() {
		errCh <- m.Run(context.Background(), req, func(e Event) {
			if e.Type == "turn.started" {
				close(started)
			}
		})
	}()
	<-started
	if err := m.Interrupt(req.RunID); err != nil {
		t.Fatal(err)
	}
	if err := <-errCh; err == nil {
		t.Fatal("expected cancelled run to return error")
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		raw, _ := os.ReadFile(capture)
		if strings.Contains(string(raw), `"session/cancel"`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected session/cancel notification in capture, got %s", string(raw))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestAntigravityProbeModelsCacheAndRefreshSnapshot(t *testing.T) {
	m, req, capture := acpFixture(t, "probe-models")
	cfg, err := m.resolve("antigravity", req.Instance)
	if err != nil {
		t.Fatal(err)
	}
	profile := antigravityProfileDir(m.config.BaseDir, "antigravity", cfg.home)
	if err := ensureAntigravityProfile(profile); err != nil {
		t.Fatal(err)
	}
	// Passive auth checks only existence/size of acp_token.json, never content.
	if err := os.WriteFile(antigravityTokenPath(profile), []byte("invalid-json-unparsed-by-design"), 0o600); err != nil {
		t.Fatal(err)
	}

	instances := map[string]any{"antigravity": req.Instance}
	snaps, err := m.RefreshSnapshot(context.Background(), instances)
	if err != nil {
		t.Fatal(err)
	}
	if len(snaps) != 1 {
		t.Fatalf("expected 1 snapshot, got %d", len(snaps))
	}
	snap := snaps[0]
	if snap["status"] != "ready" || obj(snap["auth"])["status"] != "authenticated" || obj(snap["auth"])["type"] != "oauth-personal" {
		t.Fatalf("unexpected live snapshot: %#v", snap)
	}
	models := snap["models"].([]map[string]any)
	if len(models) != 1 || models[0]["slug"] != "gemini-3-pro" {
		t.Fatalf("expected only allowed live model gemini-3-pro, got %#v", models)
	}
	if _, statErr := os.Stat(antigravityModelsCachePath(profile)); statErr != nil {
		t.Fatalf("expected models-cache.json to exist: %v", statErr)
	}

	// Passive Snapshot must read models-cache.json without running session/new again.
	beforeFrames := len(readCapture(t, capture))
	passiveSnaps, err := m.Snapshot(context.Background(), instances)
	if err != nil {
		t.Fatal(err)
	}
	afterFrames := len(readCapture(t, capture))
	if afterFrames != beforeFrames+1 {
		t.Fatalf("expected passive Snapshot to run only --version (1 call), got %d extra calls", afterFrames-beforeFrames)
	}
	passiveModels := passiveSnaps[0]["models"].([]map[string]any)
	if len(passiveModels) != 1 || passiveModels[0]["slug"] != "gemini-3-pro" {
		t.Fatalf("expected cached model from passive Snapshot, got %#v", passiveModels)
	}
}

func makeTestTarGz(t *testing.T, entries []struct {
	name     string
	typeflag byte
	body     []byte
	mode     int64
}) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, entry := range entries {
		mode := entry.mode
		if mode == 0 {
			mode = 0o755
		}
		hdr := &tar.Header{
			Name:     entry.name,
			Typeflag: entry.typeflag,
			Mode:     mode,
			Size:     int64(len(entry.body)),
		}
		if entry.typeflag == tar.TypeSymlink || entry.typeflag == tar.TypeLink {
			hdr.Linkname = "/etc/passwd"
			hdr.Size = 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if len(entry.body) > 0 && entry.typeflag == tar.TypeReg {
			if _, err := tw.Write(entry.body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	sum := sha512.Sum512(buf.Bytes())
	return buf.Bytes(), hex.EncodeToString(sum[:])
}

func TestAntigravityInstallSHA512AndSafety(t *testing.T) {
	origManifestBase := antigravityManifestBase
	origPrefix := antigravityDownloadPrefix
	origVersion := antigravityVersionOverride
	t.Cleanup(func() {
		antigravityManifestBase = origManifestBase
		antigravityDownloadPrefix = origPrefix
		antigravityVersionOverride = origVersion
	})

	goodArchive, goodSum := makeTestTarGz(t, []struct {
		name     string
		typeflag byte
		body     []byte
		mode     int64
	}{
		{name: "bundle/antigravity", typeflag: tar.TypeReg, body: []byte("#!/bin/sh\necho 'antigravity 1.5.30'\n"), mode: 0o755},
		{name: "bundle/helper.dat", typeflag: tar.TypeReg, body: []byte("sibling"), mode: 0o644},
	})
	symlinkArchive, symlinkSum := makeTestTarGz(t, []struct {
		name     string
		typeflag byte
		body     []byte
		mode     int64
	}{
		{name: "evil-link", typeflag: tar.TypeSymlink},
	})
	traversalArchive, traversalSum := makeTestTarGz(t, []struct {
		name     string
		typeflag byte
		body     []byte
		mode     int64
	}{
		{name: "../escape/antigravity", typeflag: tar.TypeReg, body: []byte("x"), mode: 0o755},
	})

	mode := "good"
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifests/test_arch.json":
			m := map[string]string{
				"version": "1.5.30",
				"url":     srv.URL + "/downloads/" + mode + ".tar.gz",
				"sha512":  goodSum,
			}
			switch mode {
			case "bad-sum":
				m["url"] = srv.URL + "/downloads/good.tar.gz"
				m["sha512"] = strings.Repeat("0", 128)
			case "bad-host":
				m["url"] = "https://evil.example.com/antigravity.tar.gz"
			case "symlink":
				m["sha512"] = symlinkSum
			case "traversal":
				m["sha512"] = traversalSum
			}
			_ = json.NewEncoder(w).Encode(m)
		case "/downloads/good.tar.gz":
			_, _ = w.Write(goodArchive)
		case "/downloads/symlink.tar.gz":
			_, _ = w.Write(symlinkArchive)
		case "/downloads/traversal.tar.gz":
			_, _ = w.Write(traversalArchive)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	antigravityManifestBase = srv.URL + "/manifests"
	antigravityDownloadPrefix = srv.URL + "/downloads/"
	antigravityVersionOverride = func() (string, string, bool, error) {
		return "test_arch", "antigravity", true, nil
	}

	dir := t.TempDir()
	m, err := New(Config{BaseDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	binDir := filepath.Join(m.managedRoot(), "installations", "antigravity", "op-1", "bin")
	installed, err := m.installAntigravityIntoDir(context.Background(), binDir, nil)
	if err != nil {
		t.Fatalf("expected good install to succeed, got %v", err)
	}
	if _, statErr := os.Stat(installed); statErr != nil {
		t.Fatalf("missing installed binary: %v", statErr)
	}
	if data, readErr := os.ReadFile(filepath.Join(binDir, "helper.dat")); readErr != nil || string(data) != "sibling" {
		t.Fatalf("expected sibling file preserved alongside binary, got %q (%v)", string(data), readErr)
	}

	for _, badMode := range []string{"bad-sum", "bad-host", "symlink", "traversal"} {
		mode = badMode
		badDir := filepath.Join(m.managedRoot(), "installations", "antigravity", "op-"+badMode, "bin")
		if _, err := m.installAntigravityIntoDir(context.Background(), badDir, nil); err == nil {
			t.Fatalf("expected install mode %q to fail", badMode)
		}
	}
}

func TestAntigravityAuthLoginCredentialsAndLogout(t *testing.T) {
	dir := t.TempDir()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir, "mock-agy-login")
	content := "#!/bin/sh\nexec '" + strings.ReplaceAll(binary, "'", "'\\''") + "' -test.run=^TestACPHelper$ -- \"$@\"\n"
	if err = os.WriteFile(script, []byte(content), 0o700); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	instances := map[string]any{
		"antigravity": map[string]any{
			"driver":  "antigravity",
			"enabled": true,
			"config":  map[string]any{"binaryPath": script},
			"environment": []any{
				map[string]any{"name": "T3_ACP_TEST_SCENARIO", "value": "login"},
				map[string]any{"name": "KEEP_ENV", "value": "still-here"},
			},
		},
	}
	var storedSecrets map[string]string
	m, err := New(Config{
		BaseDir:      dir,
		ProbeTimeout: 2 * time.Second,
		Control: &ControlConfig{
			Instances: func(context.Context) (map[string]any, error) {
				mu.Lock()
				defer mu.Unlock()
				return deepMerge(nil, instances), nil
			},
			UpdateInstance: func(_ context.Context, id string, instance map[string]any) error {
				mu.Lock()
				defer mu.Unlock()
				instances[id] = deepMerge(nil, instance)
				return nil
			},
			StoreCredentials: func(_ context.Context, id string, values map[string]string) error {
				mu.Lock()
				defer mu.Unlock()
				storedSecrets = values
				inst := deepMerge(nil, obj(instances[id]))
				env := slices.Clone(objSlice(inst["environment"]))
				for k, v := range values {
					env = append(env, map[string]any{"name": k, "value": v, "sensitive": true})
				}
				inst["environment"] = toAnySlice(env)
				instances[id] = inst
				return nil
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	// 1. OAuth --login flow with Google URL + code extracted from callback URL.
	sub, ok, err := m.Subscribe(context.Background(), "provider.auth.subscribe", map[string]any{"instanceId": "antigravity"})
	if !ok || err != nil {
		t.Fatalf("subscribeAuth failed: ok=%v err=%v", ok, err)
	}
	started := dispatchControl(t, m, "provider.auth.start", map[string]any{"instanceId": "antigravity", "methodId": "oauth-personal"})
	flowID := str(started["flowId"])
	if flowID == "" {
		t.Fatal("missing flowId")
	}
	var waitingState map[string]any
	deadline := time.After(5 * time.Second)
	for waitingState == nil {
		select {
		case msg := <-sub:
			if str(msg["authorizationUrl"]) != "" && str(obj(msg["interaction"])["type"]) == "credentials" {
				waitingState = msg
			}
		case <-deadline:
			t.Fatal("timed out waiting for antigravity OAuth URL & credentials interaction")
		}
	}
	if !strings.HasPrefix(str(waitingState["authorizationUrl"]), "https://accounts.google.com/o/oauth2/auth") {
		t.Fatalf("unexpected authorizationUrl: %v", waitingState["authorizationUrl"])
	}
	_ = dispatchControl(t, m, "provider.auth.respond", map[string]any{
		"instanceId":    "antigravity",
		"flowId":        flowID,
		"interactionId": str(obj(waitingState["interaction"])["id"]),
		"response": map[string]any{
			"type":   "credentials",
			"values": map[string]any{"code": "https://antigravity.google/oauth-callback?code=auth-code-123&scope=email"},
		},
	})
	nextControl(t, sub, "succeeded")

	mu.Lock()
	savedInst := deepMerge(nil, obj(instances["antigravity"]))
	mu.Unlock()
	if str(obj(savedInst["config"])["authMethod"]) != "oauth-personal" {
		t.Fatalf("expected authMethod oauth-personal persisted, got %#v", savedInst["config"])
	}
	profile := str(obj(savedInst["config"])["homePath"])
	if !antigravityHasStoredToken(profile) {
		t.Fatal("expected acp_token.json written by login flow")
	}

	// 2. Gemini API key flow should preserve existing environment and store GEMINI_API_KEY.
	keyStarted := dispatchControl(t, m, "provider.auth.start", map[string]any{"instanceId": "antigravity", "methodId": "gemini-api-key"})
	_ = dispatchControl(t, m, "provider.auth.respond", map[string]any{
		"instanceId":    "antigravity",
		"flowId":        str(keyStarted["flowId"]),
		"interactionId": str(obj(keyStarted["interaction"])["id"]),
		"response": map[string]any{
			"type":   "credentials",
			"values": map[string]any{"apiKey": "gem-test-key"},
		},
	})
	if storedSecrets["GEMINI_API_KEY"] != "gem-test-key" {
		t.Fatalf("expected GEMINI_API_KEY stored, got %#v", storedSecrets)
	}
	mu.Lock()
	afterKey := deepMerge(nil, obj(instances["antigravity"]))
	mu.Unlock()
	if str(obj(afterKey["config"])["authMethod"]) != "gemini-api-key" {
		t.Fatalf("expected authMethod gemini-api-key, got %#v", afterKey["config"])
	}

	// 3. Logout removes acp_token.json, models-cache.json, GEMINI_API_KEY, authMethod, and preserves KEEP_ENV.
	_ = dispatchControl(t, m, "provider.auth.logout", map[string]any{"instanceId": "antigravity"})
	if antigravityHasStoredToken(profile) {
		t.Fatal("expected acp_token.json removed on logout")
	}
	mu.Lock()
	afterLogout := deepMerge(nil, obj(instances["antigravity"]))
	mu.Unlock()
	if _, hasMethod := obj(afterLogout["config"])["authMethod"]; hasMethod {
		t.Fatalf("expected authMethod deleted on logout, got %#v", afterLogout["config"])
	}
	envList, _ := afterLogout["environment"].([]any)
	var sawKeep, sawKey bool
	for _, entry := range envList {
		name := str(obj(entry)["name"])
		if name == "KEEP_ENV" {
			sawKeep = true
		}
		if name == "GEMINI_API_KEY" {
			sawKey = true
		}
	}
	if !sawKeep || sawKey {
		t.Fatalf("expected KEEP_ENV kept and GEMINI_API_KEY removed on logout, got %#v", envList)
	}
}

func objSlice(v any) []map[string]any {
	list, _ := v.([]any)
	out := make([]map[string]any, 0, len(list))
	for _, entry := range list {
		if m := obj(entry); m != nil {
			out = append(out, m)
		}
	}
	return out
}

func toAnySlice(in []map[string]any) []any {
	out := make([]any, len(in))
	for i, m := range in {
		out[i] = m
	}
	return out
}

func TestACPHelper(t *testing.T) {
	scenario := os.Getenv("T3_ACP_TEST_SCENARIO")
	if scenario == "" {
		return
	}
	capturePath := os.Getenv("T3_ACP_TEST_CAPTURE")
	capture := func(v any) {
		if capturePath == "" {
			return
		}
		f, err := os.OpenFile(capturePath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			os.Exit(21)
		}
		_ = json.NewEncoder(f).Encode(v)
		_ = f.Close()
	}

	argv := []string{}
	for i, arg := range os.Args {
		if arg == "--" {
			argv = os.Args[i+1:]
			break
		}
	}

	if scenario == "login" && slices.Contains(argv, "--login") {
		profile := ""
		appData := ""
		for i := 0; i < len(argv)-1; i++ {
			if argv[i] == "--gemini-dir" {
				profile = argv[i+1]
			}
			if argv[i] == "--app-data-dir" {
				appData = argv[i+1]
			}
		}
		fmt.Println("Please visit https://accounts.google.com/o/oauth2/auth?client_id=test&redirect_uri=https://antigravity.google/oauth-callback")
		scanner := bufio.NewScanner(os.Stdin)
		if !scanner.Scan() {
			os.Exit(1)
		}
		if strings.TrimSpace(scanner.Text()) != "auth-code-123" {
			os.Exit(2)
		}
		if profile != "" && appData != "" {
			_ = os.MkdirAll(filepath.Join(profile, appData), 0o700)
			_ = os.WriteFile(filepath.Join(profile, appData, "acp_token.json"), []byte(`{"access_token":"ok"}`), 0o600)
		}
		os.Exit(0)
	}

	capture(map[string]any{
		"argv":             argv,
		"geminiHome":       os.Getenv("GEMINI_HOME"),
		"tmpdir":           os.Getenv("TMPDIR"),
		"forceFileStorage": os.Getenv("AGY_ACP_FORCE_FILE_STORAGE"),
		"leakedAnthropic":  os.Getenv("ANTHROPIC_API_KEY"),
		"leakedOpenai":     os.Getenv("OPENAI_API_KEY"),
	})

	if slices.Contains(argv, "--version") {
		fmt.Println("antigravity 1.5.30")
		os.Exit(0)
	}

	send := func(v any) {
		b, _ := json.Marshal(v)
		_, _ = os.Stdout.Write(append(b, '\n'))
	}
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 0, 64<<10), 4<<20)
	var original any
	var steers []any
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var msg map[string]any
		if err := json.Unmarshal(line, &msg); err != nil {
			continue
		}
		capture(msg)
		id := msg["id"]
		method := str(msg["method"])
		params := obj(msg["params"])

		switch method {
		case "initialize":
			if strings.HasPrefix(scenario, "steer-") {
				version := "1.5.0"
				if scenario == "steer-old" {
					version = "1.4.99"
				}
				send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"protocolVersion": 1, "agentInfo": map[string]any{"version": version}}})
				continue
			}
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      id,
				"result": map[string]any{
					"protocolVersion": 1,
					"authMethods": []any{
						map[string]any{"id": "oauth-personal", "name": "Google"},
						map[string]any{"id": "gemini-api-key", "name": "API Key"},
					},
				},
			})
		case "session/new":
			if scenario == "login-required" || scenario == "status-transient" {
				code := -32000
				if scenario == "status-transient" {
					code = -32603
				}
				send(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": "fixture"}})
				continue
			}
			if scenario == "keyring-only" && (os.Getenv("SSH_CONNECTION") == "" || os.Getenv("GEMINI_API_KEY") != "") {
				os.Exit(34)
			}
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      id,
				"result": map[string]any{
					"sessionId": "acp-sess-1",
					"models": map[string]any{
						"currentModelId": "gemini-2.5-pro",
						"availableModels": []any{
							map[string]any{"modelId": "gemini-3-pro", "name": "Gemini 3 Pro"},
							map[string]any{"modelId": "agy-cli/claude-banned", "name": "Banned"},
							map[string]any{"modelId": "antigravity/banned", "name": "Banned2"},
						},
					},
					"modes": map[string]any{
						"currentModeId": "ask",
						"availableModes": []any{
							map[string]any{"id": "ask", "name": "Ask"},
							map[string]any{"id": "default", "name": "Default"},
						},
					},
				},
			})
		case "session/resume":
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      id,
				"error": map[string]any{
					"code":    -32601,
					"message": "Method not found",
				},
			})
		case "session/load":
			// Emit historical replay before responding to test suppression.
			send(map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/update",
				"params": map[string]any{
					"sessionId": str(params["sessionId"]),
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": "REPLAYED HISTORY"},
					},
				},
			})
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      id,
				"result": map[string]any{
					"sessionId": str(params["sessionId"]),
					"models": map[string]any{
						"currentModelId": func() string {
							if scenario == "resume-model-stale" {
								return "gemini-3-pro"
							}
							return "gemini-2.5-pro"
						}(),
						"availableModels": []any{
							map[string]any{"modelId": "gemini-3-pro", "name": "Gemini 3 Pro"},
						},
					},
				},
			})
		case "session/set_model", "session/set_mode", "authenticate":
			send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{}})
		case "session/cancel":
			os.Exit(0)
		case "session/prompt":
			if strings.HasPrefix(scenario, "steer-") {
				finish := func(promptID any, reason string) {
					send(map[string]any{"jsonrpc": "2.0", "id": promptID, "result": map[string]any{"stopReason": reason}})
				}
				if scenario == "steer-old" {
					finish(id, "end_turn")
					continue
				}
				if original == nil {
					original = id
					continue
				}
				if scenario == "steer-multi" {
					steers = append(steers, id)
					if len(steers) == 3 {
						finish(steers[2], "max_tokens")
						finish(original, "end_turn")
						send(map[string]any{"jsonrpc": "2.0", "id": steers[1], "error": map[string]any{"message": "rejected"}})
						finish(steers[0], "end_turn")
					}
					continue
				}
				if scenario == "steer-supersede-cancel" {
					finish(original, "cancelled")
					send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{
						"sessionId": "acp-sess-1", "update": map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "steered chunk"}},
					}})
					finish(id, "end_turn")
					continue
				}
				if scenario == "steer-first" {
					finish(id, "max_tokens")
				} else if scenario != "steer-reject" {
					finish(original, "end_turn")
				}
				send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{
					"sessionId": "acp-sess-1", "update": map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "still live"}},
				}})
				switch scenario {
				case "steer-stop":
				case "steer-reject", "steer-late-reject":
					send(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": -32602, "message": "rejected"}})
					if scenario == "steer-reject" {
						finish(original, "end_turn")
					}
				case "steer-invalid":
					send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{}})
				case "steer-first":
					finish(original, "end_turn")
				default:
					finish(id, "max_tokens")
				}
				continue
			}
			if scenario == "cancel-wait" {
				for scanner.Scan() {
					var inner map[string]any
					if json.Unmarshal(scanner.Bytes(), &inner) == nil {
						capture(inner)
						if str(inner["method"]) == "session/cancel" {
							send(map[string]any{
								"jsonrpc": "2.0",
								"id":      id,
								"result":  map[string]any{"stopReason": "cancelled"},
							})
							break
						}
					}
				}
				os.Exit(0)
			}
			if scenario == "permissions-and-question" {
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      99,
					"method":  "fs/read_text_file",
					"params":  map[string]any{"path": "/etc/passwd"},
				})
				if scanner.Scan() {
					var r map[string]any
					_ = json.Unmarshal(scanner.Bytes(), &r)
					capture(r)
				}
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      101,
					"method":  "session/request_permission",
					"params": map[string]any{
						"sessionId": "acp-sess-1",
						"toolCall": map[string]any{
							"toolCallId": "tc-1",
							"kind":       "execute",
							"title":      "Run command",
						},
						"options": []any{
							map[string]any{"optionId": "opt-allow-once", "name": "Allow", "kind": "allow_once"},
							map[string]any{"optionId": "opt-reject", "name": "Deny", "kind": "reject_once"},
						},
					},
				})
				if scanner.Scan() {
					var r map[string]any
					_ = json.Unmarshal(scanner.Bytes(), &r)
					capture(r)
				}
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      102,
					"method":  "session/request_permission",
					"params": map[string]any{
						"sessionId": "acp-sess-1",
						"toolCall": map[string]any{
							"toolCallId": "interaction_choice_1",
							"kind":       "question",
							"title":      "Pick option",
						},
						"options": []any{
							map[string]any{"optionId": "opt-a", "name": "Option A", "kind": "allow_once"},
							map[string]any{"optionId": "opt-b", "name": "Option B", "kind": "allow_once"},
						},
					},
				})
				if scanner.Scan() {
					var r map[string]any
					_ = json.Unmarshal(scanner.Bytes(), &r)
					capture(r)
				}
				send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": "end_turn"}})
				continue
			}
			if scenario == "auto-edit-only" {
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      201,
					"method":  "session/request_permission",
					"params": map[string]any{
						"sessionId": "acp-sess-1",
						"toolCall": map[string]any{
							"toolCallId": "tc-edit-1",
							"kind":       "edit",
							"title":      "Edit file",
						},
						"options": []any{
							map[string]any{"optionId": "opt-allow-edit", "name": "Allow Edit", "kind": "allow_once"},
						},
					},
				})
				if scanner.Scan() {
					var r map[string]any
					_ = json.Unmarshal(scanner.Bytes(), &r)
					capture(r)
				}
				send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": "end_turn"}})
				continue
			}
			promptTextOut := ""
			if list, ok := params["prompt"].([]any); ok && len(list) > 0 {
				promptTextOut = str(obj(list[0])["text"])
			}
			if strings.Contains(promptTextOut, "follow up") {
				send(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": "resumed reply"},
						},
					},
				})
				send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": "end_turn"}})
				continue
			}
			send(map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/update",
				"params": map[string]any{
					"update": map[string]any{
						"sessionUpdate": "agent_thought_chunk",
						"content":       map[string]any{"type": "text", "text": "thinking step"},
					},
				},
			})
			send(map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/update",
				"params": map[string]any{
					"update": map[string]any{
						"sessionUpdate": "tool_call",
						"toolCallId":    "tc-long",
						"title":         "Dump log",
						"kind":          "execute",
						"status":        "in_progress",
					},
				},
			})
			big := strings.Repeat("x", 6000)
			for range 2 {
				send(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"update": map[string]any{
							"sessionUpdate": "tool_call_update",
							"toolCallId":    "tc-long",
							"content": []any{
								map[string]any{"type": "content", "content": map[string]any{"type": "text", "text": big}},
							},
						},
					},
				})
			}
			send(map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/update",
				"params": map[string]any{
					"update": map[string]any{
						"sessionUpdate": "tool_call_update",
						"toolCallId":    "tc-long",
						"status":        "completed",
						"rawOutput":     "done",
					},
				},
			})
			send(map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/update",
				"params": map[string]any{
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": "final answer"},
					},
				},
			})
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      id,
				"result": map[string]any{
					"stopReason": "end_turn",
					"usage":      map[string]any{"inputTokens": 10, "outputTokens": 5},
				},
			})
		}
	}
}
