package host

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"t3lite.local/server/internal/mcpbridge"
	"t3lite.local/server/internal/orchestration"
	"t3lite.local/server/internal/provider"
)

const (
	defaultMCPWaitTimeout = 30 * time.Second
	maxMCPWaitTimeout     = 45 * time.Second
)

type mcpRunScope struct {
	ThreadID           string
	RunID              string
	Cwd                string
	RuntimeMode        string
	InteractionMode    string
	ProviderInstanceID string
	Model              string
}

func (s *Server) startInternalMCPServer() error {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	tokenBytes := make([]byte, 32)
	if _, err := rand.Read(tokenBytes); err != nil {
		_ = ln.Close()
		return err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /internal/mcp/v1/call", s.handleInternalMCPCall)
	mux.HandleFunc("POST /internal/plugin/v1/call", s.handleInternalPluginCall)
	mux.HandleFunc("POST /internal/plugin/v1/audit", s.handleInternalPluginAudit)
	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	s.mcpTokens = make(map[string]mcpRunScope)
	s.mcpURL = "http://" + ln.Addr().String() + "/internal/mcp/v1/call"
	s.pluginHostURL = "http://" + ln.Addr().String() + "/internal/plugin/v1/call"
	s.pluginAuditURL = "http://" + ln.Addr().String() + "/internal/plugin/v1/audit"
	s.pluginHostToken = hex.EncodeToString(tokenBytes)
	s.mcpServer = srv
	s.closers = append(s.closers, func() {
		_ = srv.Close()
		_ = ln.Close()
	})
	go func() {
		_ = srv.Serve(ln)
	}()
	return nil
}

func (s *Server) mcpBinaryPath() string {
	if s.Config.MCPBinary != "" {
		return s.Config.MCPBinary
	}
	exe, err := os.Executable()
	if err != nil || exe == "" {
		return ""
	}
	// Do not re-exec a `go test` binary unless tests explicitly configure Config.MCPBinary.
	if strings.HasSuffix(exe, ".test") {
		return ""
	}
	return exe
}

func (s *Server) mintMCPToken(scope mcpRunScope) string {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return ""
	}
	token := hex.EncodeToString(b)
	s.mcpMu.Lock()
	if s.mcpTokens == nil {
		s.mcpTokens = make(map[string]mcpRunScope)
	}
	s.mcpTokens[token] = scope
	s.mcpMu.Unlock()
	return token
}

func (s *Server) revokeMCPToken(token string) {
	if token == "" {
		return
	}
	s.mcpMu.Lock()
	delete(s.mcpTokens, token)
	s.mcpMu.Unlock()
}

func (s *Server) lookupMCPToken(token string) (mcpRunScope, bool) {
	s.mcpMu.Lock()
	scope, ok := s.mcpTokens[token]
	s.mcpMu.Unlock()
	return scope, ok
}

func (s *Server) orchestratorMCPServer(token string) (provider.MCPServer, bool) {
	bin := s.mcpBinaryPath()
	if s.mcpURL == "" || bin == "" || token == "" {
		return provider.MCPServer{}, false
	}
	return provider.MCPServer{
		Name:              "t3_code",
		Command:           bin,
		Args:              []string{mcpbridge.InternalMCPFlag},
		Env:               map[string]string{mcpbridge.EnvEndpoint: s.mcpURL, mcpbridge.EnvToken: token},
		PluginID:          "t3_code",
		PluginName:        "T3Lite Orchestrator",
		Description:       "Subagent orchestration tools (orchestrator_capabilities, delegate_task, task_status, task_cancel).",
		AgentInstructions: "Use `delegate_task` to spawn child subagent threads in this workspace (`mode: 'async'` by default; completion wakes this thread automatically). Inspect models with `orchestrator_capabilities`, check status with `task_status`, and stop running work with `task_cancel`.",
	}, true
}

func (s *Server) handleInternalMCPCall(w http.ResponseWriter, r *http.Request) {
	authHeader := strings.TrimSpace(r.Header.Get("Authorization"))
	token := strings.TrimPrefix(authHeader, "Bearer ")
	if token == authHeader || token == "" {
		jsonResponse(w, http.StatusUnauthorized, Object{"error": "missing bearer token"})
		return
	}
	scope, ok := s.lookupMCPToken(token)
	if !ok {
		jsonResponse(w, http.StatusUnauthorized, Object{"error": "invalid or expired token"})
		return
	}
	var body struct {
		Tool      string         `json:"tool"`
		Arguments map[string]any `json:"arguments"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&body); err != nil {
		jsonResponse(w, http.StatusBadRequest, Object{"error": "invalid request body"})
		return
	}
	if body.Arguments == nil {
		body.Arguments = Object{}
	}
	result, err := s.callInternalMCPTool(r.Context(), scope, body.Tool, body.Arguments)
	if err != nil {
		jsonResponse(w, http.StatusBadRequest, Object{"error": err.Error()})
		return
	}
	jsonResponse(w, http.StatusOK, result)
}

func (s *Server) callInternalMCPTool(ctx context.Context, scope mcpRunScope, tool string, args Object) (any, error) {
	switch tool {
	case "orchestrator_capabilities":
		return s.mcpCapabilities(ctx, scope)
	case "delegate_task":
		return s.mcpDelegateTask(ctx, scope, args)
	case "task_status":
		taskID := strings.TrimSpace(orchestration.Text(args["taskId"]))
		if taskID == "" {
			return nil, errors.New("taskId is required")
		}
		return s.Engine.GetDelegatedTaskStatus(ctx, scope.ThreadID, taskID)
	case "task_cancel":
		taskID := strings.TrimSpace(orchestration.Text(args["taskId"]))
		if taskID == "" {
			return nil, errors.New("taskId is required")
		}
		return s.Engine.CancelDelegatedTask(ctx, scope.ThreadID, taskID, orchestration.Text(args["reason"]))
	default:
		return nil, errors.New("unknown orchestrator MCP tool: " + tool)
	}
}

func (s *Server) mcpCapabilities(ctx context.Context, scope mcpRunScope) (Object, error) {
	providers, err := s.Providers.Snapshot(ctx, s.providerInstances())
	if err != nil {
		return nil, err
	}
	entries := []any{}
	for _, raw := range providers {
		p := orchestration.Obj(raw)
		if p["enabled"] == false {
			continue
		}
		entries = append(entries, Object{
			"instanceId":            p["instanceId"],
			"driver":                p["driver"],
			"displayName":           p["displayName"],
			"status":                p["status"],
			"models":                p["models"],
			"supportedRuntimeModes": p["supportedRuntimeModes"],
		})
	}
	return Object{
		"caller": Object{
			"threadId":           scope.ThreadID,
			"runId":              scope.RunID,
			"providerInstanceId": scope.ProviderInstanceID,
			"model":              scope.Model,
			"runtimeMode":        scope.RuntimeMode,
			"interactionMode":    scope.InteractionMode,
		},
		"providers": entries,
	}, nil
}

func decodeTargetObject(raw any) Object {
	if raw == nil {
		return nil
	}
	if m, ok := raw.(map[string]any); ok {
		return m
	}
	if str, ok := raw.(string); ok {
		var parsed Object
		if err := json.Unmarshal([]byte(str), &parsed); err == nil {
			return parsed
		}
	}
	return nil
}

func (s *Server) mcpDelegateTask(ctx context.Context, scope mcpRunScope, args Object) (Object, error) {
	task := strings.TrimSpace(orchestration.Text(args["task"]))
	if task == "" {
		return nil, errors.New("task is required")
	}
	mode := orchestration.Text(args["mode"])
	if mode == "" {
		mode = "async"
	}
	if mode != "async" && mode != "wait" {
		return nil, errors.New("mode must be 'async' or 'wait'")
	}
	selection := Object{
		"instanceId": scope.ProviderInstanceID,
		"model":      scope.Model,
	}
	if target := decodeTargetObject(args["target"]); len(target) > 0 {
		if pid := strings.TrimSpace(orchestration.Text(target["providerInstanceId"])); pid != "" {
			selection["instanceId"] = pid
		}
		if model := strings.TrimSpace(orchestration.Text(target["model"])); model != "" {
			selection["model"] = model
		}
		if opts, ok := target["options"]; ok && opts != nil {
			selection["options"] = opts
		}
	}
	wakePolicy := "on_complete"
	if mode == "wait" {
		wakePolicy = "wait"
	}
	cmd := Object{
		"parentThreadId":  scope.ThreadID,
		"threadId":        scope.ThreadID,
		"task":            task,
		"title":           orchestration.Text(args["title"]),
		"role":            orchestration.Text(args["role"]),
		"modelSelection":  selection,
		"runtimeMode":     orchestration.Text(args["runtimeMode"]),
		"interactionMode": orchestration.Text(args["interactionMode"]),
		"wakePolicy":      wakePolicy,
	}
	if reqID := strings.TrimSpace(orchestration.Text(args["clientRequestId"])); reqID != "" {
		cmd["commandId"] = "mcp-delegate:" + scope.ThreadID + ":" + reqID
	}

	status, err := s.Engine.RequestDelegatedTask(ctx, cmd)
	if err != nil {
		return nil, err
	}
	if mode != "wait" {
		return status, nil
	}

	taskID := orchestration.Text(status["taskId"])
	waitDur := defaultMCPWaitTimeout
	if rawTimeout, ok := args["timeoutMs"].(float64); ok && rawTimeout > 0 {
		candidate := time.Duration(rawTimeout) * time.Millisecond
		if candidate > maxMCPWaitTimeout {
			candidate = maxMCPWaitTimeout
		}
		waitDur = candidate
	}
	timer := time.NewTimer(waitDur)
	defer timer.Stop()
	wake, unsub := s.Store.Subscribe()
	defer unsub()

	for {
		st := orchestration.Text(status["status"])
		if st == "completed" || st == "failed" || st == "cancelled" || st == "interrupted" || status["hasPendingQuestion"] == true || status["pendingApproval"] != nil {
			return status, nil
		}
		select {
		case <-ctx.Done():
			_ = s.Engine.SetDelegatedTaskWakePolicy(context.WithoutCancel(ctx), scope.ThreadID, taskID, "on_complete")
			status["waitTimedOut"] = true
			status["next"] = orchestration.DelegatedRunningTaskNextMsg
			return status, nil
		case <-timer.C:
			_ = s.Engine.SetDelegatedTaskWakePolicy(context.WithoutCancel(ctx), scope.ThreadID, taskID, "on_complete")
			status["waitTimedOut"] = true
			status["next"] = orchestration.DelegatedRunningTaskNextMsg
			return status, nil
		case <-wake:
			updated, getErr := s.Engine.GetDelegatedTaskStatus(ctx, scope.ThreadID, taskID)
			if getErr == nil {
				status = updated
			}
		}
	}
}
