package mcpbridge

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunPanelCLI(t *testing.T) {
	var received struct {
		Auth string
		Body map[string]any
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received.Auth = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&received.Body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":       true,
			"kind":     "directory",
			"path":     received.Body["arguments"].(map[string]any)["path"],
			"sequence": 1,
		})
	}))
	defer srv.Close()

	t.Setenv(EnvOrchestratorEndpoint, srv.URL)
	t.Setenv(EnvOrchestratorSocket, "")
	t.Setenv(EnvOrchestratorToken, "tok-panel")

	var out bytes.Buffer
	if err := RunPanelCLI(context.Background(), []string{"open", "./docs", "--title", "Docs", "--no-focus"}, &out); err != nil {
		t.Fatal(err)
	}
	if received.Auth != "Bearer tok-panel" {
		t.Fatalf("unexpected auth header: %q", received.Auth)
	}
	if received.Body["tool"] != "panel_open" {
		t.Fatalf("unexpected tool: %v", received.Body["tool"])
	}
	args := received.Body["arguments"].(map[string]any)
	gotPath, _ := args["path"].(string)
	if !filepath.IsAbs(gotPath) || !strings.HasSuffix(gotPath, string(filepath.Separator)+"docs") {
		t.Fatalf("expected absolute resolved docs path, got %q", gotPath)
	}
	if args["title"] != "Docs" {
		t.Fatalf("unexpected title: %v", args["title"])
	}
	if args["focus"] != false {
		t.Fatalf("expected focus=false, got %v", args["focus"])
	}

	out.Reset()
	if err := RunPanelCLI(context.Background(), []string{"open", "--path", "~/notes"}, &out); err != nil {
		t.Fatal(err)
	}
	args = received.Body["arguments"].(map[string]any)
	if args["path"] != "~/notes" {
		t.Fatalf("expected ~/notes preserved for server expansion, got %v", args["path"])
	}
	if args["focus"] != true {
		t.Fatalf("expected focus=true by default, got %v", args["focus"])
	}

	if err := RunPanelCLI(context.Background(), []string{"open"}, &out); err == nil {
		t.Fatal("expected error when path is omitted")
	}
	if err := RunPanelCLI(context.Background(), []string{"bad"}, &out); err == nil {
		t.Fatal("expected error for unknown subcommand")
	}
}
