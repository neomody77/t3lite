package mcpbridge

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunTaskCLIUnixSocket(t *testing.T) {
	sockDir := t.TempDir()
	if len(sockDir) > 70 {
		var err error
		sockDir, err = os.MkdirTemp("/tmp", "t3t-*")
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(sockDir)
	}
	sockPath := filepath.Join(sockDir, "orch.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	var lastTool string
	var lastArgs map[string]any
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-tok" {
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		var req struct {
			Tool      string         `json:"tool"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		lastTool = req.Tool
		lastArgs = req.Arguments
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "tool": req.Tool})
	})}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	t.Setenv(EnvOrchestratorSocket, sockPath)
	t.Setenv(EnvOrchestratorToken, "test-tok")
	t.Setenv(EnvOrchestratorEndpoint, "")
	t.Setenv(EnvEndpoint, "")
	t.Setenv(EnvSocket, "")
	t.Setenv(EnvToken, "")

	for _, tc := range []struct {
		args []string
		tool string
		want func() bool
	}{
		{[]string{"capabilities"}, "orchestrator_capabilities", func() bool { return true }},
		{[]string{"delegate", "--prompt", "check tests", "--title", "Tests", "--provider", "codex", "--model", "o3"}, "delegate_task", func() bool {
			target, _ := lastArgs["target"].(map[string]any)
			return lastArgs["task"] == "check tests" && lastArgs["mode"] == "async" && target["providerInstanceId"] == "codex" && target["model"] == "o3"
		}},
		{[]string{"status", "task-123"}, "task_status", func() bool { return lastArgs["taskId"] == "task-123" }},
		{[]string{"cancel", "task-123", "--reason", "done"}, "task_cancel", func() bool { return lastArgs["taskId"] == "task-123" && lastArgs["reason"] == "done" }},
	} {
		var out bytes.Buffer
		if err := RunTaskCLI(context.Background(), tc.args, &out); err != nil {
			t.Fatalf("%v failed: %v", tc.args, err)
		}
		if lastTool != tc.tool || !tc.want() || !strings.Contains(out.String(), `"ok": true`) {
			t.Fatalf("args=%v tool=%s argsMap=%+v out=%s", tc.args, lastTool, lastArgs, out.String())
		}
	}
}
