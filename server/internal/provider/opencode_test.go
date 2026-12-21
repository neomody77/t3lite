package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func testOpenCodeServer(t *testing.T, v2 bool) (*httptest.Server, *[]string) {
	t.Helper()
	var mu sync.Mutex
	var calls []string
	var sseWriters []chan string
	broadcast := func(ev map[string]any) {
		b, _ := json.Marshal(ev)
		msg := fmt.Sprintf("data: %s\n\n", b)
		mu.Lock()
		for _, ch := range sseWriters {
			select {
			case ch <- msg:
			default:
			}
		}
		mu.Unlock()
	}
	record := func(s string) {
		mu.Lock()
		calls = append(calls, s)
		mu.Unlock()
	}

	healthPath := "/global/health"
	provPath := "/provider"
	cmdPath := "/command"
	eventPath := "/event"
	sessPath := "/session"
	if v2 {
		healthPath = "/api/health"
		provPath = "/api/provider"
		cmdPath = "/api/command"
		eventPath = "/api/event"
		sessPath = "/api/session"
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "opencode" || pass != "secret" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		record(r.Method + " " + r.URL.Path + "?" + r.URL.RawQuery)
		switch {
		case r.Method == http.MethodGet && r.URL.Path == healthPath:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"healthy":true,"version":"2.1.0"}`))
		case r.Method == http.MethodGet && r.URL.Path == provPath:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"all":[{"id":"anthropic","models":{"claude-sonnet":{"name":"Claude Sonnet","variants":{"high":{}}}}}]}`))
		case r.Method == http.MethodGet && r.URL.Path == cmdPath:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"name":"review","description":"Review diff"}]`))
		case r.Method == http.MethodGet && r.URL.Path == eventPath:
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			flusher := w.(http.Flusher)
			flusher.Flush()
			ch := make(chan string, 32)
			mu.Lock()
			sseWriters = append(sseWriters, ch)
			mu.Unlock()
			for {
				select {
				case <-r.Context().Done():
					return
				case msg := <-ch:
					_, _ = w.Write([]byte(msg))
					flusher.Flush()
				}
			}
		case r.Method == http.MethodPost && r.URL.Path == sessPath:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"oc-s1"}`))
		case r.Method == http.MethodPost && (r.URL.Path == "/session/oc-s1/prompt_async" || r.URL.Path == "/api/session/oc-s1/prompt"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			text := str(obj(body["parts"].([]any)[0])["text"])
			w.WriteHeader(http.StatusAccepted)
			go func() {
				if text == "start" {
					broadcast(map[string]any{"type": "message.part.updated", "properties": map[string]any{"part": map[string]any{"id": "p1", "sessionID": "oc-s1", "type": "reasoning", "text": "thinking"}}})
					broadcast(map[string]any{"type": "message.part.delta", "properties": map[string]any{"sessionID": "oc-s1", "partID": "p2", "delta": "hi-"}})
					broadcast(map[string]any{"type": "message.part.updated", "properties": map[string]any{"part": map[string]any{"id": "t1", "callID": "t1", "sessionID": "oc-s1", "type": "tool", "tool": "bash", "state": map[string]any{"status": "running", "input": map[string]any{"cmd": "ls"}}}}})
					broadcast(map[string]any{"type": "permission.asked", "properties": map[string]any{"id": "perm-1", "sessionID": "oc-s1", "permission": "bash"}})
				} else {
					broadcast(map[string]any{"type": "message.part.delta", "properties": map[string]any{"sessionID": "oc-s1", "partID": "p2", "delta": "steered"}})
					broadcast(map[string]any{"type": "message.part.updated", "properties": map[string]any{"part": map[string]any{"id": "t1", "callID": "t1", "sessionID": "oc-s1", "type": "tool", "tool": "bash", "state": map[string]any{"status": "completed", "output": "ok"}}}})
					broadcast(map[string]any{"type": "session.status", "properties": map[string]any{"sessionID": "oc-s1", "status": map[string]any{"type": "idle"}}})
				}
			}()
		case r.Method == http.MethodPost && (r.URL.Path == "/permission/perm-1/reply" || r.URL.Path == "/api/session/oc-s1/permission/perm-1/reply"):
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func TestOpenCodeV1AndV2External(t *testing.T) {
	for _, tc := range []struct {
		name string
		v2   bool
	}{
		{"v1", false},
		{"v2", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, calls := testOpenCodeServer(t, tc.v2)
			dir := t.TempDir()
			m, err := New(Config{BaseDir: dir, ProbeTimeout: 5 * time.Second})
			if err != nil {
				t.Fatal(err)
			}
			defer m.Close()

			inst := map[string]any{
				"driver":  "opencode",
				"enabled": true,
				"config":  map[string]any{"serverUrl": srv.URL, "serverPassword": "secret"},
			}
			snaps, err := m.Snapshot(context.Background(), map[string]any{"oc": inst})
			if err != nil {
				t.Fatal(err)
			}
			if snaps[0]["installed"] != true || snaps[0]["version"] != "2.1.0" {
				t.Fatalf("unexpected opencode snapshot: %#v", snaps)
			}
			if len(snaps[0]["slashCommands"].([]any)) != 1 {
				t.Fatalf("expected slash command in snapshot: %#v", snaps[0])
			}

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			events := make(chan Event, 32)
			errCh := make(chan error, 1)
			go func() {
				errCh <- m.Run(ctx, Request{
					RunID:              "r-oc-" + tc.name,
					ThreadID:           "t-oc-" + tc.name,
					ProviderInstanceID: "oc",
					Cwd:                dir,
					Prompt:             "start",
					Model:              "anthropic/claude-sonnet",
					RuntimeMode:        "approval-required",
					Instance:           inst,
				}, func(ev Event) { events <- ev })
			}()

			var sawApproval, sawText bool
			for !(sawApproval && sawText) {
				select {
				case ev := <-events:
					if ev.Type == "text.delta" && strings.Contains(str(ev.Data["delta"]), "hi-") {
						sawText = true
					}
					if ev.Type == "approval.requested" {
						sawApproval = true
						if err := m.Respond("r-oc-"+tc.name, str(ev.Data["requestId"]), map[string]any{"decision": "accept"}); err != nil {
							t.Fatal(err)
						}
					}
				case err := <-errCh:
					t.Fatalf("opencode run exited early: %v", err)
				case <-ctx.Done():
					t.Fatal("timed out waiting for opencode events")
				}
			}

			if err := m.Steer(ctx, "r-oc-"+tc.name, Request{Prompt: "followup"}); err != nil {
				t.Fatalf("opencode steer failed: %v", err)
			}
			if err := <-errCh; err != nil {
				t.Fatalf("opencode run failed: %v", err)
			}
			joined := strings.Join(*calls, "\n")
			if !strings.Contains(joined, "directory=") {
				t.Fatalf("missing directory query parameter:\n%s", joined)
			}
			if !strings.Contains(joined, "permission/perm-1/reply") {
				t.Fatalf("missing permission reply:\n%s", joined)
			}
		})
	}
}
