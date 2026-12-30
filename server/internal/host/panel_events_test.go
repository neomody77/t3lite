package host

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"t3lite.local/server/internal/compat"
)

func TestPanelOpenAndSubscribePanelEvents(t *testing.T) {
	base := t.TempDir()
	watchDir := filepath.Join(base, "outputs")
	if err := os.MkdirAll(watchDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	app, err := New(ctx, Config{
		BaseDir:       base,
		Cwd:           base,
		EnvironmentID: "panel-fixture",
		BaseURL:       "http://fixture.invalid",
		RPCScopes:     compat.RPCScopes(),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()

	token := app.mintMCPToken(mcpRunScope{
		ThreadID:           "thread-panel",
		RunID:              "run-1",
		Cwd:                base,
		RuntimeMode:        "full-access",
		InteractionMode:    "default",
		ProviderInstanceID: "codex",
		Model:              "gpt-5",
	})
	defer app.revokeMCPToken(token)

	// Subscribe live without afterSequence.
	liveCtx, cancelLive := context.WithCancel(ctx)
	defer cancelLive()
	events := make(chan Object, 8)
	subErr := make(chan error, 1)
	go func() {
		subErr <- app.subscribePanelEvents(liveCtx, Object{}, func(v any) error {
			events <- v.(Object)
			return nil
		})
	}()

	select {
	case ready := <-events:
		if ready["type"] != "ready" {
			t.Fatalf("expected ready event, got %#v", ready)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for ready event")
	}

	// Call panel_open through /internal/mcp/v1/call with a relative path.
	body, _ := json.Marshal(map[string]any{
		"tool": "panel_open",
		"arguments": map[string]any{
			"path":  "outputs",
			"title": "Outputs",
			"focus": true,
		},
	})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, app.mcpURL, bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	var res map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		t.Fatal(err)
	}
	if res["ok"] != true || res["kind"] != "directory" {
		t.Fatalf("unexpected panel_open result: %#v", res)
	}

	select {
	case ev := <-events:
		if ev["type"] != "panel.open" || ev["threadId"] != "thread-panel" || ev["kind"] != "directory" || ev["title"] != "Outputs" {
			t.Fatalf("unexpected live event: %#v", ev)
		}
		realWatch, _ := filepath.EvalSymlinks(watchDir)
		if ev["path"] != realWatch && ev["path"] != watchDir {
			t.Fatalf("unexpected event path %v (want %v)", ev["path"], realWatch)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for live panel.open event")
	}
	cancelLive()
	<-subErr

	// Verify replay with afterSequence=0 delivers the published event before ready.
	replayCtx, cancelReplay := context.WithCancel(ctx)
	replayEvents := make(chan Object, 8)
	go func() {
		_ = app.subscribePanelEvents(replayCtx, Object{"afterSequence": float64(0)}, func(v any) error {
			replayEvents <- v.(Object)
			return nil
		})
	}()
	first := <-replayEvents
	second := <-replayEvents
	cancelReplay()
	if first["type"] != "panel.open" || second["type"] != "ready" {
		t.Fatalf("expected replay panel.open then ready, got %#v then %#v", first, second)
	}

	// Ensure skill file creation works.
	skillPath, err := app.ensurePanelSkillFile()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(skillPath); err != nil {
		t.Fatalf("expected skill file at %s: %v", skillPath, err)
	}
}
