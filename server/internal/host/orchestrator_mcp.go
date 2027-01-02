package host

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"t3lite.local/server/internal/mcpbridge"
	"t3lite.local/server/internal/orchestration"
	"t3lite.local/server/internal/provider"
	"t3lite.local/server/internal/runtimeipc"
	"t3lite.local/server/internal/store"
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

func loadOrCreateInternalSecret(baseDir string) (string, error) {
	dir := filepath.Join(baseDir, "runtime")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	_ = os.Chmod(dir, 0o700)
	secretPath := filepath.Join(dir, "internal-host.secret")
	if data, err := os.ReadFile(secretPath); err == nil {
		if existing := strings.TrimSpace(string(data)); len(existing) >= 32 {
			return existing, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	tokenBytes := make([]byte, 32)
	if _, err := rand.Read(tokenBytes); err != nil {
		return "", err
	}
	secret := hex.EncodeToString(tokenBytes)
	tmp, err := os.CreateTemp(dir, ".internal-secret-*")
	if err != nil {
		return "", err
	}
	tmpName := tmp.Name()
	if _, err = tmp.WriteString(secret + "\n"); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return "", err
	}
	if err = tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return "", err
	}
	if err = tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return "", err
	}
	if err = tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return "", err
	}
	if err = os.Rename(tmpName, secretPath); err != nil {
		_ = os.Remove(tmpName)
		return "", err
	}
	return secret, nil
}

func (s *Server) startInternalMCPServer() error {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	secret, err := loadOrCreateInternalSecret(s.Config.BaseDir)
	if err != nil {
		_ = ln.Close()
		return err
	}
	sockPath, err := runtimeipc.InternalHTTPSocket(s.Config.BaseDir)
	if err != nil {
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
	s.mcpRevoked = make(map[string]struct{})
	s.mcpURL = "http://" + ln.Addr().String() + "/internal/mcp/v1/call"
	s.pluginHostURL = "http://" + ln.Addr().String() + "/internal/plugin/v1/call"
	s.pluginAuditURL = "http://" + ln.Addr().String() + "/internal/plugin/v1/audit"
	s.internalSockPath = sockPath
	s.pluginHostToken = secret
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

func (s *Server) startInternalUnixSocket() error {
	if s.internalSockPath == "" || s.mcpServer == nil {
		return nil
	}
	unixLn, err := runtimeipc.ListenUnix(s.internalSockPath)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.internalUnixLn = unixLn
	s.mu.Unlock()
	go func() {
		_ = s.mcpServer.Serve(unixLn)
	}()
	return nil
}

func (s *Server) closeInternalUnixSocket(removeSocket bool) {
	s.mu.Lock()
	unixLn := s.internalUnixLn
	s.internalUnixLn = nil
	sockPath := s.internalSockPath
	s.mu.Unlock()
	if unixLn != nil {
		_ = unixLn.Close()
	}
	if removeSocket && sockPath != "" {
		_ = os.Remove(sockPath)
	}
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

func (s *Server) signMCPPayload(payload string) string {
	mac := hmac.New(sha256.New, []byte(s.pluginHostToken))
	mac.Write([]byte("t3lite-mcp-v1:" + payload))
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *Server) mintMCPToken(scope mcpRunScope) string {
	var token string
	if s.pluginHostToken != "" {
		raw, err := json.Marshal(scope)
		if err == nil {
			payload := base64.RawURLEncoding.EncodeToString(raw)
			token = "v1." + payload + "." + s.signMCPPayload(payload)
		}
	}
	if token == "" {
		b := make([]byte, 24)
		if _, err := rand.Read(b); err != nil {
			return ""
		}
		token = hex.EncodeToString(b)
	}
	s.mcpMu.Lock()
	if s.mcpTokens == nil {
		s.mcpTokens = make(map[string]mcpRunScope)
	}
	delete(s.mcpRevoked, token)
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
	if s.mcpRevoked == nil {
		s.mcpRevoked = make(map[string]struct{})
	}
	s.mcpRevoked[token] = struct{}{}
	s.mcpMu.Unlock()
}

func (s *Server) isRunLive(threadID, runID string) bool {
	if s.Engine == nil || threadID == "" || runID == "" {
		return false
	}
	detail, err := s.Engine.GetThread(s.ctx, threadID)
	if err != nil {
		return false
	}
	proj := orchestration.Obj(detail["projection"])
	for _, raw := range orchestration.Arr(proj["runs"]) {
		r := orchestration.Obj(raw)
		if orchestration.Text(r["id"]) == runID {
			if r["forceStopped"] == true {
				return false
			}
			switch orchestration.Text(r["status"]) {
			case "queued", "starting", "running", "waiting":
				return true
			}
			return false
		}
	}
	return false
}

func (s *Server) lookupMCPToken(token string) (mcpRunScope, bool) {
	s.mcpMu.Lock()
	if scope, ok := s.mcpTokens[token]; ok {
		s.mcpMu.Unlock()
		return scope, true
	}
	if _, revoked := s.mcpRevoked[token]; revoked {
		s.mcpMu.Unlock()
		return mcpRunScope{}, false
	}
	s.mcpMu.Unlock()
	if s.pluginHostToken == "" || !strings.HasPrefix(token, "v1.") {
		return mcpRunScope{}, false
	}
	rest := strings.TrimPrefix(token, "v1.")
	payload, sig, ok := strings.Cut(rest, ".")
	if !ok || payload == "" || sig == "" {
		return mcpRunScope{}, false
	}
	expected := s.signMCPPayload(payload)
	if subtle.ConstantTimeCompare([]byte(sig), []byte(expected)) != 1 {
		return mcpRunScope{}, false
	}
	decoded, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return mcpRunScope{}, false
	}
	var scope mcpRunScope
	if err := json.Unmarshal(decoded, &scope); err != nil {
		return mcpRunScope{}, false
	}
	if !s.isRunLive(scope.ThreadID, scope.RunID) {
		return mcpRunScope{}, false
	}
	return scope, true
}

const orchestratorSkillMarkdown = `---
name: t3lite-tasks
description: Delegate async child subagent threads (including cross-agent calls such as Codex -> Claude, Claude -> Codex, or any enabled provider to another) via the t3lite task CLI.
---

# T3Lite Subagent Tasks

Use ` + "`$T3LITE_BIN task`" + ` (credentials are pre-injected via ` + "`T3LITE_ORCHESTRATOR_SOCKET`" + ` / ` + "`T3LITE_ORCHESTRATOR_ENDPOINT`" + ` / ` + "`T3LITE_ORCHESTRATOR_TOKEN`" + `).

## Commands

- Inspect available agents/providers, their default model, and visible models:
  ` + "`\"$T3LITE_BIN\" task capabilities`" + `
- Delegate an async child thread to any enabled agent (default; completion wakes this thread automatically — never poll):
  ` + "`\"$T3LITE_BIN\" task delegate --prompt \"<instructions>\" --title \"<short title>\" [--role implementation|research|review|design|test|general] [--provider <instanceId|driver|displayName|alias>] [--model <slug>] [--runtime-mode <mode>] [--interaction-mode default|plan]`" + `
  Omit ` + "`--model`" + ` when switching ` + "`--provider`" + ` to auto-select the target agent's preferred default model. Common provider aliases such as ` + "`claude`" + `, ` + "`codex`" + `, ` + "`gemini`" + `, and ` + "`antigravity`" + ` are resolved automatically.
- Examples (any agent can delegate to any other enabled agent):
  - Codex -> Claude: ` + "`\"$T3LITE_BIN\" task delegate --provider claude --role implementation --title \"Implement feature\" --prompt \"<spec>\"`" + `
  - Claude -> Codex: ` + "`\"$T3LITE_BIN\" task delegate --provider codex --role review --title \"Review diff\" --prompt \"<review instructions>\"`" + `
- Wait briefly when this turn immediately needs the result (up to 45s):
  ` + "`\"$T3LITE_BIN\" task delegate --prompt \"<instructions>\" --mode wait --wait-sec 30`" + `
- Check status of a delegated task:
  ` + "`\"$T3LITE_BIN\" task status <taskId>`" + `
- Cancel a running or queued delegated task:
  ` + "`\"$T3LITE_BIN\" task cancel <taskId> [--reason \"<reason>\"]`" + `
- Read a referenced thread's recent messages (bounded summary):
  ` + "`\"$T3LITE_BIN\" thread read <threadId> [--limit 20] [--max-bytes 65536]`" + `
- Post or read the shared team board for this thread (cross-agent @mention collaboration):
  ` + "`\"$T3LITE_BIN\" board post --sender <name> [--mention <agent>] [--group <g>] --text \"<msg>\"`" + `
  ` + "`\"$T3LITE_BIN\" board read [--after-seq <n>] [--limit 50]`" + `

## Cross-Agent Workflows (Plan -> Implement -> Review)

1. Run ` + "`\"$T3LITE_BIN\" task capabilities`" + ` to see all enabled providers/agents and their preferred visible models.
2. Delegate bounded child thread(s) with ` + "`--provider <agent>`" + ` (for example, ` + "`codex`" + ` delegating implementation to ` + "`claude`" + `, or ` + "`claude`" + ` delegating review/verification to ` + "`codex`" + `) and end your turn (` + "`mode=async`" + ` wakes this parent thread automatically on completion without polling).
3. When the child thread completes, inspect its result or ` + "`git diff`" + ` and run verification tests before accepting (or delegate a targeted follow-up).
`

func (s *Server) orchestratorUsesMCP() bool {
	if s.Settings == nil {
		return false
	}
	raw := strings.ToLower(strings.TrimSpace(orchestration.Text(s.Settings.Get()["orchestratorAgentMode"])))
	return raw == "mcp"
}

func (s *Server) ensureOrchestratorSkillFile() (string, error) {
	dir := filepath.Join(s.Config.BaseDir, "runtime", "skills", "t3lite-tasks")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	skillPath := filepath.Join(dir, "SKILL.md")
	existing, err := os.ReadFile(skillPath)
	if err == nil && string(existing) == orchestratorSkillMarkdown {
		return skillPath, nil
	}
	if err := os.WriteFile(skillPath, []byte(orchestratorSkillMarkdown), 0o600); err != nil {
		return "", err
	}
	return skillPath, nil
}

const panelSkillMarkdown = `---
name: t3lite-panel
description: Open a directory or file in the current thread's right sidebar (with live auto-refresh) via the t3lite panel CLI.
---

# T3Lite Sidebar Panel

Use ` + "`$T3LITE_BIN panel`" + ` to show an updated directory or file in this thread's right sidebar (credentials are pre-injected via ` + "`T3LITE_ORCHESTRATOR_SOCKET`" + ` / ` + "`T3LITE_ORCHESTRATOR_ENDPOINT`" + ` / ` + "`T3LITE_ORCHESTRATOR_TOKEN`" + `).

## Commands

- Open a directory (or file) in the right sidebar and focus it:
  ` + "`\"$T3LITE_BIN\" panel open <path> [--title \"<short label>\"] [--no-focus]`" + `

## When to use

- After generating, downloading, or updating files in a directory that the user may want to browse live in the thread sidebar.
- Works for both workspace paths and external directories (relative paths resolve against the current working directory).
`

func (s *Server) ensurePanelSkillFile() (string, error) {
	dir := filepath.Join(s.Config.BaseDir, "runtime", "skills", "t3lite-panel")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	skillPath := filepath.Join(dir, "SKILL.md")
	existing, err := os.ReadFile(skillPath)
	if err == nil && string(existing) == panelSkillMarkdown {
		return skillPath, nil
	}
	if err := os.WriteFile(skillPath, []byte(panelSkillMarkdown), 0o600); err != nil {
		return "", err
	}
	return skillPath, nil
}

func (s *Server) orchestratorMCPServer(token string) (provider.MCPServer, bool) {
	bin := s.mcpBinaryPath()
	if (s.mcpURL == "" && s.internalSockPath == "") || bin == "" || token == "" {
		return provider.MCPServer{}, false
	}
	env := map[string]string{
		mcpbridge.EnvEndpoint: s.mcpURL,
		mcpbridge.EnvToken:    token,
	}
	if s.internalSockPath != "" {
		env[mcpbridge.EnvSocket] = s.internalSockPath
	}
	return provider.MCPServer{
		Name:              "t3_code",
		Command:           bin,
		Args:              []string{mcpbridge.InternalMCPFlag},
		Env:               env,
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
	case "panel_open":
		return s.mcpPanelOpen(scope, args)
	case "thread_read":
		return s.mcpReadThread(ctx, args)
	case "board_post":
		return s.mcpBoardPost(ctx, scope, args)
	case "board_read":
		return s.mcpBoardRead(ctx, scope, args)
	default:
		return nil, errors.New("unknown orchestrator MCP tool: " + tool)
	}
}

func (s *Server) mcpBoardPost(ctx context.Context, scope mcpRunScope, args Object) (Object, error) {
	threadID := strings.TrimSpace(orchestration.Text(args["threadId"]))
	if threadID == "" {
		threadID = scope.ThreadID
	}
	sender := strings.TrimSpace(orchestration.Text(args["sender"]))
	if sender == "" {
		sender = scope.RunID
	}
	text := strings.TrimSpace(orchestration.Text(args["text"]))
	if threadID == "" || sender == "" || text == "" {
		return nil, errors.New("sender and text are required")
	}
	var mentions []string
	if raw, ok := args["mentions"].([]any); ok {
		for _, v := range raw {
			if m := strings.TrimSpace(orchestration.Text(v)); m != "" {
				mentions = append(mentions, m)
			}
		}
	}
	msg, err := s.Store.AppendBoardMessage(ctx, store.BoardMessage{
		ThreadID: threadID,
		Sender:   sender,
		Mentions: mentions,
		Text:     text,
		Group:    strings.TrimSpace(orchestration.Text(args["group"])),
	})
	if err != nil {
		return nil, err
	}
	return Object{"message": msg}, nil
}

func (s *Server) mcpBoardRead(ctx context.Context, scope mcpRunScope, args Object) (Object, error) {
	threadID := strings.TrimSpace(orchestration.Text(args["threadId"]))
	if threadID == "" {
		threadID = scope.ThreadID
	}
	var afterSeq int64
	if raw, ok := args["afterSeq"].(float64); ok && raw >= 0 {
		afterSeq = int64(raw)
	}
	limit := 50
	if raw, ok := args["limit"].(float64); ok && raw > 0 {
		limit = int(raw)
	}
	msgs, err := s.Store.ListBoardMessages(ctx, threadID, afterSeq, limit)
	if err != nil {
		return nil, err
	}
	return Object{"threadId": threadID, "messages": msgs}, nil
}

func (s *Server) mcpReadThread(ctx context.Context, args Object) (Object, error) {
	threadID := strings.TrimSpace(orchestration.Text(args["threadId"]))
	if threadID == "" {
		return nil, errors.New("threadId is required")
	}
	limit := 20
	if raw, ok := args["limit"].(float64); ok && raw > 0 {
		limit = int(raw)
	}
	if limit > 100 {
		limit = 100
	}
	maxBytes := 65536
	if raw, ok := args["maxBytes"].(float64); ok && raw > 0 {
		maxBytes = int(raw)
	}
	if maxBytes < 1024 {
		maxBytes = 1024
	}
	if maxBytes > 262144 {
		maxBytes = 262144
	}
	snap, err := s.Engine.GetBoundedThread(ctx, threadID, orchestration.BoundedThreadOptions{
		MaxUserTurns:    limit,
		MaxEncodedBytes: maxBytes,
		DeferWork:       true,
	})
	if err != nil {
		return nil, err
	}
	proj := orchestration.Obj(snap["projection"])
	thread := orchestration.Obj(proj["thread"])
	allMsgs := orchestration.Arr(proj["messages"])
	start := 0
	truncated := len(allMsgs) > limit
	if truncated {
		start = len(allMsgs) - limit
	}
	messages := make([]Object, 0, len(allMsgs)-start)
	usedBytes := 0
	for _, raw := range allMsgs[start:] {
		m := orchestration.Obj(raw)
		if m == nil {
			continue
		}
		text := orchestration.Text(m["text"])
		if usedBytes+len(text) > maxBytes {
			remaining := maxBytes - usedBytes
			if remaining <= 0 {
				truncated = true
				break
			}
			text = text[:remaining]
			truncated = true
		}
		usedBytes += len(text)
		messages = append(messages, Object{
			"id":        m["id"],
			"role":      m["role"],
			"text":      text,
			"createdAt": m["createdAt"],
		})
	}
	return Object{
		"thread": Object{
			"id":              thread["id"],
			"title":           thread["title"],
			"projectId":       thread["projectId"],
			"latestRunStatus": thread["latestRunStatus"],
			"updatedAt":       thread["updatedAt"],
		},
		"messages":      messages,
		"totalReturned": len(messages),
		"truncated":     truncated,
	}, nil
}

func expandPanelHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		if h, err := os.UserHomeDir(); err == nil {
			if p == "~" {
				return h
			}
			rest := strings.TrimPrefix(strings.TrimPrefix(p, "~/"), `~\`)
			return filepath.Join(h, rest)
		}
	}
	return p
}

func (s *Server) mcpPanelOpen(scope mcpRunScope, args Object) (Object, error) {
	rawPath := strings.TrimSpace(orchestration.Text(args["path"]))
	if rawPath == "" || strings.ContainsRune(rawPath, 0) {
		return nil, errors.New("path is required")
	}
	target := expandPanelHome(rawPath)
	if !filepath.IsAbs(target) {
		base := scope.Cwd
		if base == "" {
			base = s.Config.Cwd
		}
		target = filepath.Join(base, target)
	}
	target = filepath.Clean(target)
	if real, err := filepath.EvalSymlinks(target); err == nil {
		target = real
	}
	st, err := os.Stat(target)
	if err != nil {
		return nil, err
	}
	kind := ""
	if st.IsDir() {
		kind = "directory"
	} else if st.Mode().IsRegular() {
		kind = "file"
	} else {
		return nil, errors.New("path must be a directory or regular file")
	}
	focus := true
	if rawFocus, ok := args["focus"].(bool); ok {
		focus = rawFocus
	}
	title := strings.TrimSpace(orchestration.Text(args["title"]))
	if s.panelEvents == nil {
		return nil, errors.New("panel event hub is unavailable")
	}
	event := s.panelEvents.Publish(scope.ThreadID, target, kind, title, focus)
	return Object{
		"ok":       true,
		"threadId": scope.ThreadID,
		"path":     target,
		"kind":     kind,
		"sequence": event["sequence"],
	}, nil
}

func canonicalProviderDriver(raw string) string {
	key := strings.ToLower(strings.NewReplacer("-", "", "_", "", " ", "").Replace(strings.TrimSpace(raw)))
	switch key {
	case "claude", "claudecode", "claudeagent", "anthropic":
		return "claudeAgent"
	case "codex", "codexcli", "openai":
		return "codex"
	case "antigravity", "agy", "gemini":
		return "antigravity"
	case "cursor":
		return "cursor"
	case "opencode":
		return "opencode"
	case "pi", "piagent":
		return "pi"
	case "grok":
		return "grok"
	case "kiro":
		return "kiro"
	case "muse", "musecode":
		return "muse"
	case "fx":
		return "fx"
	default:
		return ""
	}
}

func modelEntrySlug(entry Object) string {
	if entry == nil {
		return ""
	}
	if slug := strings.TrimSpace(orchestration.Text(entry["slug"])); slug != "" {
		return slug
	}
	return strings.TrimSpace(orchestration.Text(entry["id"]))
}

func (s *Server) preferredProviderModels(instanceID string, p Object) ([]Object, string) {
	var candidates []Object
	switch list := p["models"].(type) {
	case []Object:
		candidates = append(candidates, list...)
	case []any:
		for _, raw := range list {
			if obj := orchestration.Obj(raw); obj != nil {
				candidates = append(candidates, obj)
			}
		}
	}

	hiddenSet := map[string]bool{}
	var modelOrder []string
	var settingsDefaultModel string
	if s.Settings != nil {
		all := s.Settings.Get()
		if def := orchestration.Obj(all["defaultModelSelection"]); def != nil && orchestration.Text(def["instanceId"]) == instanceID {
			settingsDefaultModel = strings.TrimSpace(orchestration.Text(def["model"]))
		}
		if prefsMap := orchestration.Obj(all["providerModelPreferences"]); prefsMap != nil {
			if prefs := orchestration.Obj(prefsMap[instanceID]); prefs != nil {
				for _, raw := range orchestration.Arr(prefs["hiddenModels"]) {
					if slug := strings.TrimSpace(orchestration.Text(raw)); slug != "" {
						hiddenSet[slug] = true
					}
				}
				for _, raw := range orchestration.Arr(prefs["modelOrder"]) {
					if slug := strings.TrimSpace(orchestration.Text(raw)); slug != "" {
						modelOrder = append(modelOrder, slug)
					}
				}
			}
		}
	}

	visible := make([]Object, 0, len(candidates))
	for _, entry := range candidates {
		slug := modelEntrySlug(entry)
		if slug != "" && hiddenSet[slug] {
			continue
		}
		visible = append(visible, entry)
	}
	if len(visible) == 0 && len(candidates) > 0 {
		visible = append(visible, candidates...)
	}

	if len(modelOrder) > 0 {
		bySlug := make(map[string]Object, len(visible))
		for _, entry := range visible {
			if slug := modelEntrySlug(entry); slug != "" {
				if _, exists := bySlug[slug]; !exists {
					bySlug[slug] = entry
				}
			}
		}
		ordered := make([]Object, 0, len(visible)+len(modelOrder))
		seen := map[string]bool{}
		for _, slug := range modelOrder {
			if hiddenSet[slug] || seen[slug] {
				continue
			}
			seen[slug] = true
			if entry, ok := bySlug[slug]; ok {
				ordered = append(ordered, entry)
			} else {
				ordered = append(ordered, Object{"slug": slug, "name": slug})
			}
		}
		for _, entry := range visible {
			slug := modelEntrySlug(entry)
			if slug != "" && seen[slug] {
				continue
			}
			if slug != "" {
				seen[slug] = true
			}
			ordered = append(ordered, entry)
		}
		visible = ordered
	}

	defaultModel := ""
	if settingsDefaultModel != "" && !hiddenSet[settingsDefaultModel] {
		defaultModel = settingsDefaultModel
	}
	if defaultModel == "" {
		if raw := strings.TrimSpace(orchestration.Text(p["defaultModel"])); raw != "" && !hiddenSet[raw] {
			defaultModel = raw
		}
	}
	if defaultModel == "" {
		for _, slug := range modelOrder {
			if !hiddenSet[slug] {
				defaultModel = slug
				break
			}
		}
	}
	if defaultModel == "" {
		for _, entry := range visible {
			if entry["isDefault"] == true {
				if slug := modelEntrySlug(entry); slug != "" {
					defaultModel = slug
					break
				}
			}
		}
	}
	if defaultModel == "" {
		for _, entry := range visible {
			if slug := modelEntrySlug(entry); slug != "" {
				defaultModel = slug
				break
			}
		}
	}
	return visible, defaultModel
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
		instanceID := orchestration.Text(p["instanceId"])
		visibleModels, defaultModel := s.preferredProviderModels(instanceID, p)
		entries = append(entries, Object{
			"instanceId":            instanceID,
			"driver":                p["driver"],
			"displayName":           p["displayName"],
			"status":                p["status"],
			"defaultModel":          defaultModel,
			"models":                visibleModels,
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

func modelTokenKey(raw string) string {
	fields := strings.FieldsFunc(strings.ToLower(strings.TrimSpace(raw)), func(r rune) bool {
		return r == '/' || r == '-' || r == '_' || r == ' '
	})
	if len(fields) == 0 {
		return ""
	}
	sort.Strings(fields)
	return strings.Join(fields, "|")
}

func modelCandidateSlugs(entries []Object) []string {
	out := make([]string, 0, len(entries))
	seen := map[string]bool{}
	for _, entry := range entries {
		slug := modelEntrySlug(entry)
		if slug == "" || seen[slug] {
			continue
		}
		seen[slug] = true
		out = append(out, slug)
	}
	return out
}

func resolveProviderModelSlug(rawModel string, visible []Object, all []Object) string {
	query := strings.TrimSpace(rawModel)
	if query == "" {
		return ""
	}
	queryLower := strings.ToLower(query)
	visibleSlugs := modelCandidateSlugs(visible)
	for _, slug := range visibleSlugs {
		if slug == query {
			return slug
		}
	}
	for _, slug := range visibleSlugs {
		if strings.EqualFold(slug, query) {
			return slug
		}
	}
	suffix := "/" + queryLower
	var suffixMatches []string
	for _, slug := range visibleSlugs {
		if strings.HasSuffix(strings.ToLower(slug), suffix) {
			suffixMatches = append(suffixMatches, slug)
		}
	}
	if len(suffixMatches) == 1 {
		return suffixMatches[0]
	}
	if qk := modelTokenKey(query); qk != "" {
		var tokenMatches []string
		for _, slug := range visibleSlugs {
			tail := slug
			if idx := strings.LastIndex(slug, "/"); idx >= 0 {
				tail = slug[idx+1:]
			}
			if modelTokenKey(tail) == qk || modelTokenKey(slug) == qk {
				tokenMatches = append(tokenMatches, slug)
			}
		}
		if len(tokenMatches) == 1 {
			return tokenMatches[0]
		}
	}
	allSlugs := modelCandidateSlugs(all)
	for _, slug := range allSlugs {
		if slug == query {
			return slug
		}
	}
	for _, slug := range allSlugs {
		if strings.EqualFold(slug, query) {
			return slug
		}
	}
	return query
}

func extractModelObjects(raw any) []Object {
	var out []Object
	switch list := raw.(type) {
	case []Object:
		out = append(out, list...)
	case []any:
		for _, item := range list {
			if obj := orchestration.Obj(item); obj != nil {
				out = append(out, obj)
			}
		}
	}
	return out
}

func (s *Server) resolveDelegatedModelSelection(ctx context.Context, scope mcpRunScope, target Object) Object {
	instanceID := scope.ProviderInstanceID
	model := scope.Model
	hasExplicitOptions := false
	var options any

	if len(target) > 0 {
		rawProvider := strings.TrimSpace(orchestration.Text(target["providerInstanceId"]))
		rawModel := strings.TrimSpace(orchestration.Text(target["model"]))
		aliasDriver := canonicalProviderDriver(rawProvider)
		var matchedProvider Object
		if rawProvider != "" {
			if providers, err := s.Providers.Snapshot(ctx, s.providerInstances()); err == nil {
				enabled := make([]Object, 0, len(providers))
				for _, raw := range providers {
					p := orchestration.Obj(raw)
					if p != nil && p["enabled"] != false {
						enabled = append(enabled, p)
					}
				}
				pick := func(match func(Object) bool) Object {
					for _, p := range enabled {
						if match(p) {
							return p
						}
					}
					return nil
				}
				matchedProvider = pick(func(p Object) bool {
					return orchestration.Text(p["instanceId"]) == rawProvider
				})
				if matchedProvider == nil {
					matchedProvider = pick(func(p Object) bool {
						return strings.EqualFold(orchestration.Text(p["instanceId"]), rawProvider)
					})
				}
				if matchedProvider == nil {
					matchedProvider = pick(func(p Object) bool {
						return strings.EqualFold(orchestration.Text(p["displayName"]), rawProvider)
					})
				}
				if matchedProvider == nil {
					targetDriver := aliasDriver
					if targetDriver == "" {
						targetDriver = rawProvider
					}
					if aliasDriver != "" {
						matchedProvider = pick(func(p Object) bool {
							return strings.EqualFold(orchestration.Text(p["instanceId"]), aliasDriver) &&
								orchestration.Text(p["status"]) == "ready"
						})
					}
					if matchedProvider == nil {
						matchedProvider = pick(func(p Object) bool {
							return strings.EqualFold(orchestration.Text(p["instanceId"]), rawProvider) &&
								orchestration.Text(p["status"]) == "ready"
						})
					}
					if matchedProvider == nil && aliasDriver != "" {
						matchedProvider = pick(func(p Object) bool {
							return strings.EqualFold(orchestration.Text(p["instanceId"]), aliasDriver)
						})
					}
					if matchedProvider == nil {
						matchedProvider = pick(func(p Object) bool {
							return strings.EqualFold(orchestration.Text(p["driver"]), targetDriver) &&
								orchestration.Text(p["status"]) == "ready"
						})
					}
					if matchedProvider == nil {
						matchedProvider = pick(func(p Object) bool {
							return strings.EqualFold(orchestration.Text(p["driver"]), targetDriver)
						})
					}
				}
				if matchedProvider == nil {
					prefix := strings.ToLower(rawProvider) + " "
					matchedProvider = pick(func(p Object) bool {
						return strings.HasPrefix(strings.ToLower(orchestration.Text(p["displayName"])), prefix) ||
							strings.HasPrefix(strings.ToLower(orchestration.Text(p["instanceId"])), prefix)
					})
				}
			}
			if matchedProvider != nil {
				instanceID = orchestration.Text(matchedProvider["instanceId"])
			} else if aliasDriver != "" {
				instanceID = aliasDriver
			} else {
				instanceID = rawProvider
			}
		}

		if instanceID != scope.ProviderInstanceID {
			hasExplicitOptions = true
			options = nil
			if rawModel != "" {
				if matchedProvider != nil {
					visibleModels, _ := s.preferredProviderModels(instanceID, matchedProvider)
					model = resolveProviderModelSlug(rawModel, visibleModels, extractModelObjects(matchedProvider["models"]))
				} else {
					model = rawModel
				}
			} else if matchedProvider != nil {
				_, model = s.preferredProviderModels(instanceID, matchedProvider)
			} else {
				model = ""
			}
		} else if rawModel != "" {
			if matchedProvider != nil {
				visibleModels, _ := s.preferredProviderModels(instanceID, matchedProvider)
				model = resolveProviderModelSlug(rawModel, visibleModels, extractModelObjects(matchedProvider["models"]))
			} else {
				model = rawModel
			}
		}

		if opts, ok := target["options"]; ok && opts != nil {
			hasExplicitOptions = true
			options = opts
		}
	}

	sel := Object{
		"instanceId": instanceID,
		"model":      model,
	}
	if hasExplicitOptions {
		sel["options"] = options
	}
	return sel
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
	selection := s.resolveDelegatedModelSelection(ctx, scope, decodeTargetObject(args["target"]))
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
