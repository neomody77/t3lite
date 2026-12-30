package host

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"t3lite.local/server/internal/mcpbridge"
	"t3lite.local/server/internal/orchestration"
	"t3lite.local/server/internal/provider"
	"t3lite.local/server/internal/store"
	"t3lite.local/server/internal/terminal"
	"t3lite.local/server/internal/turnrunner"
)

type handoffFakeBackend struct {
	respCh chan map[string]any
}

func (f *handoffFakeBackend) Run(ctx context.Context, req provider.Request, emit func(provider.Event)) error {
	emit(provider.Event{Type: "turn.started", Data: map[string]any{"nativeTurnId": "t-" + req.RunID}})
	emit(provider.Event{Type: "text.delta", Data: map[string]any{"delta": "before-swap:"}})
	emit(provider.Event{Type: "approval.requested", Data: map[string]any{"requestId": "req-swap"}})
	select {
	case resp := <-f.respCh:
		emit(provider.Event{Type: "text.delta", Data: map[string]any{"delta": "after-swap:" + fmt.Sprint(resp["decision"])}})
		emit(provider.Event{Type: "turn.completed", Data: map[string]any{}})
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (f *handoffFakeBackend) Respond(_ string, _ string, result map[string]any) error {
	f.respCh <- result
	return nil
}

func (f *handoffFakeBackend) Steer(context.Context, string, provider.Request) error { return nil }
func (f *handoffFakeBackend) StopSubagent(context.Context, string, string) error    { return nil }
func (f *handoffFakeBackend) Interrupt(string) error                                { return nil }
func (f *handoffFakeBackend) Close() error                                          { return nil }

func TestMain(m *testing.M) {
	if len(os.Args) >= 2 && os.Args[1] == terminal.InternalPTYRunnerFlag {
		if err := terminal.RunPTYRunner(context.Background(), os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	if len(os.Args) >= 2 && os.Args[1] == turnrunner.InternalTurnRunnerFlag {
		err := turnrunner.RunTurnRunnerWithBackend(context.Background(), os.Args[2:], func(string) (turnrunner.Backend, error) {
			return &handoffFakeBackend{respCh: make(chan map[string]any, 1)}, nil
		})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestHostHandoffRefusesBusyStoreAndReleasesGates(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	s, err := New(t.Context(), Config{BaseDir: base, Cwd: base, EnvironmentID: "busy-store", RunnerBinary: exe})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := s.Engine.WaitForEffectScan(ctx); err != nil {
		t.Fatal(err)
	}
	// View holds the same store mutex as the worker's outbox scan.
	if err := s.Store.View(ctx, func(*store.Tx) error {
		resume, err := s.TryDrain()
		if resume != nil || err == nil || err.Error() != "store is busy" {
			return fmt.Errorf("drain with store locked: resume=%t, err=%v", resume != nil, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	resume, err := s.TryDrain()
	if err != nil {
		t.Fatal(err)
	}
	resume()
}

func TestHostInstantHandoffKeepsTurnPTYAndMCPAlive(t *testing.T) {
	base := t.TempDir()
	workspace := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	cfg := Config{
		BaseDir:       base,
		EnvironmentID: "env-handoff-test",
		Cwd:           workspace,
		Label:         "handoff-test",
		RunnerBinary:  exe,
		MCPBinary:     exe,
	}
	s1, err := New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s1.Engine.MutateProject(ctx, Object{"type": "project.create", "commandId": "proj", "projectId": "proj", "workspaceRoot": workspace, "title": "Proj"}); err != nil {
		s1.Close()
		t.Fatal(err)
	}
	if _, err := s1.Engine.Dispatch(ctx, Object{"type": "thread.create", "commandId": "thr", "threadId": "thr", "projectId": "proj", "title": "Thr", "modelSelection": Object{"instanceId": "codex", "model": "test"}}); err != nil {
		s1.Close()
		t.Fatal(err)
	}
	openedPTY, err := s1.Terminal.Dispatch(ctx, "terminal.open", Object{"threadId": "thr", "terminalId": "term-1", "cwd": workspace, "cols": 80, "rows": 24})
	if err != nil {
		s1.Close()
		t.Fatal(err)
	}
	ptyPID := int(openedPTY.(map[string]any)["pid"].(int))
	if _, err := s1.Terminal.Dispatch(ctx, "terminal.write", Object{"threadId": "thr", "terminalId": "term-1", "data": "echo PTY_SURVIVES\n"}); err != nil {
		s1.Close()
		t.Fatal(err)
	}
	if _, err := s1.Engine.Dispatch(ctx, Object{
		"type":         "message.dispatch",
		"commandId":    "turn-1",
		"threadId":     "thr",
		"messageId":    "msg-1",
		"text":         "hold-for-handoff",
		"attachments":  []any{},
		"dispatchMode": Object{"type": "queue_after_active"},
	}); err != nil {
		s1.Close()
		t.Fatal(err)
	}

	var runID, requestID string
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		detail, dErr := s1.Engine.GetThread(ctx, "thr")
		if dErr == nil {
			proj := orchestration.Obj(detail["projection"])
			runs := orchestration.Arr(proj["runs"])
			reqs := orchestration.Arr(proj["runtimeRequests"])
			if len(runs) > 0 && len(reqs) > 0 {
				runID = orchestration.Text(orchestration.Obj(runs[0])["id"])
				requestID = orchestration.Text(orchestration.Obj(reqs[0])["id"])
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	if runID == "" || requestID == "" {
		s1.Close()
		t.Fatalf("turn did not reach approval.requested (runID=%q reqID=%q)", runID, requestID)
	}

	// Mint an MCP token using s1 so we can prove it still validates on s2 over the Unix socket.
	mcpToken := s1.mintMCPToken(mcpRunScope{
		ThreadID:           "thr",
		RunID:              runID,
		Cwd:                workspace,
		RuntimeMode:        "full-access",
		InteractionMode:    "default",
		ProviderInstanceID: "codex",
		Model:              "test",
	})
	sockPath := s1.internalSockPath

	// Seeing the approval in the projection precedes completion of its outbox scan.
	scanCtx, cancelScan := context.WithDeadline(ctx, deadline)
	defer cancelScan()
	if err := s1.Engine.WaitForEffectScan(scanCtx); err != nil {
		s1.Close()
		t.Fatal(err)
	}
	if _, err := s1.TryDrain(); err != nil {
		s1.Close()
		t.Fatalf("expected instant TryDrain while turn and PTY are active: %v", err)
	}
	if err := s1.CloseForUpgrade(); err != nil {
		t.Fatal(err)
	}

	if err := syscall.Kill(ptyPID, 0); err != nil {
		t.Fatalf("PTY pid %d died during CloseForUpgrade: %v", ptyPID, err)
	}

	s2, err := New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()

	// Verify PTY recovered with the same shell PID and buffered history.
	snapRaw, err := s2.Terminal.Dispatch(ctx, "terminal.getSnapshot", Object{"threadId": "thr", "terminalId": "term-1"})
	if err != nil {
		t.Fatal(err)
	}
	snap := snapRaw.(map[string]any)
	if snap["pid"].(int) != ptyPID {
		t.Fatalf("expected recovered PTY pid %d, got %v", ptyPID, snap["pid"])
	}

	// Verify the MCP token issued on s1 still validates against s2 via the Unix socket!
	in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"orchestrator_capabilities","arguments":{}}}` + "\n")
	var out bytes.Buffer
	if err := mcpbridge.ServeStdioWithSocket(ctx, in, &out, sockPath, mcpToken); err != nil {
		t.Fatalf("mcpbridge over Unix socket failed after upgrade: %v", err)
	}
	var rpcResp struct {
		Result map[string]any `json:"result"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &rpcResp); err != nil {
		t.Fatalf("invalid mcp response %q: %v", out.String(), err)
	}
	if rpcResp.Result["isError"] == true {
		t.Fatalf("expected mcp call to succeed on s2, got %+v", rpcResp.Result)
	}

	// Respond to the pending approval on s2 and confirm the re-attached turn completes.
	if _, err := s2.Engine.Dispatch(ctx, Object{
		"type":      "runtime-request.respond",
		"commandId": "approve-1",
		"threadId":  "thr",
		"requestId": requestID,
		"decision":  "accept",
	}); err != nil {
		t.Fatal(err)
	}

	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		detail, dErr := s2.Engine.GetThread(ctx, "thr")
		if dErr == nil {
			proj := orchestration.Obj(detail["projection"])
			runs := orchestration.Arr(proj["runs"])
			if len(runs) > 0 && orchestration.Text(orchestration.Obj(runs[0])["status"]) == "completed" {
				text := ""
				for _, raw := range orchestration.Arr(proj["messages"]) {
					m := orchestration.Obj(raw)
					if m["role"] == "assistant" {
						text += orchestration.Text(m["text"])
					}
				}
				if !strings.Contains(text, "before-swap:") || !strings.Contains(text, "after-swap:") {
					t.Fatalf("unexpected assistant output across handoff: %q", text)
				}
				return
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	detail, _ := s2.Engine.GetThread(ctx, "thr")
	t.Fatalf("timed out waiting for re-attached turn to complete: %+v", detail)
}
