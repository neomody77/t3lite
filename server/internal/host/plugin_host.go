package host

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"t3lite.local/server/internal/orchestration"
	"t3lite.local/server/internal/plugins"
	"t3lite.local/server/internal/provider"
)

const (
	maxPluginAssistantExcerptBytes = 4096
	maxPluginKVBytes               = 4 << 20
	maxPluginKVKeyBytes            = 256
)

func pluginMethodCapability(method string) string {
	switch method {
	case "core.workspace.listProjects", "core.workspace.listProviders", "core.workspace.getEnvironment",
		"host.listProjects", "host.listProviders", "host.getProviderLimits":
		return "workspace.read"
	case "core.workspace.addProject", "host.addProject":
		return "workspace.write"
	case "core.threads.list", "core.threads.get", "host.getThreadStatus":
		return "threads.read"
	case "core.threads.create", "core.threads.sendMessage", "core.threads.stop", "host.launchAgent":
		return "threads.write"
	case "core.telemetry.queryUsageRecords", "core.telemetry.getPricingCatalog",
		"host.getUsageSummary", "host.refreshUsageRates":
		return "telemetry.read"
	case "core.storage.get", "core.storage.set", "core.storage.delete", "core.storage.list":
		return "storage.kv"
	case "core.plugins.list", "core.plugins.call":
		return "plugins.call"
	default:
		return ""
	}
}

var hostPluginIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

func (s *Server) pluginTokenFor(pluginID string) string {
	id := strings.TrimSpace(pluginID)
	if id == "" || s.pluginHostToken == "" {
		return s.pluginHostToken
	}
	mac := hmac.New(sha256.New, []byte(s.pluginHostToken))
	mac.Write([]byte("t3lite-plugin:" + id))
	return id + "." + hex.EncodeToString(mac.Sum(nil))
}

func (s *Server) authenticatePluginRequest(r *http.Request) (pluginID string, verifiedPlugin bool, ok bool) {
	if s.pluginHostToken == "" {
		return "", false, false
	}
	authHeader := strings.TrimSpace(r.Header.Get("Authorization"))
	token := strings.TrimPrefix(authHeader, "Bearer ")
	if token == authHeader || token == "" {
		return "", false, false
	}
	if left, _, hasDot := strings.Cut(token, "."); hasDot && hostPluginIDPattern.MatchString(left) {
		expected := s.pluginTokenFor(left)
		if subtle.ConstantTimeCompare([]byte(token), []byte(expected)) == 1 {
			return left, true, true
		}
		return "", false, false
	}
	if subtle.ConstantTimeCompare([]byte(token), []byte(s.pluginHostToken)) == 1 {
		return strings.TrimSpace(r.Header.Get("X-T3Lite-Plugin-Id")), false, true
	}
	return "", false, false
}

func extractThreadIDFromHost(params Object, result any) string {
	if id := strings.TrimSpace(orchestration.Text(params["threadId"])); id != "" {
		return id
	}
	if obj := orchestration.Obj(result); obj != nil {
		if id := strings.TrimSpace(orchestration.Text(obj["threadId"])); id != "" {
			return id
		}
	}
	return ""
}

func (s *Server) handleInternalPluginCall(w http.ResponseWriter, r *http.Request) {
	if s.pluginHostToken == "" {
		jsonResponse(w, http.StatusUnauthorized, Object{"error": "plugin host bridge unavailable"})
		return
	}
	pluginID, verifiedPlugin, ok := s.authenticatePluginRequest(r)
	if !ok {
		jsonResponse(w, http.StatusUnauthorized, Object{"error": "invalid or missing bearer token"})
		return
	}
	var body struct {
		Method string         `json:"method"`
		Params map[string]any `json:"params"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&body); err != nil {
		jsonResponse(w, http.StatusBadRequest, Object{"error": "invalid request body"})
		return
	}
	if body.Params == nil {
		body.Params = Object{}
	}
	if requiredCap := pluginMethodCapability(body.Method); verifiedPlugin && requiredCap != "" && s.Plugins != nil {
		allowed, known := s.Plugins.HasCapability(pluginID, requiredCap)
		if !known || !allowed {
			errMsg := fmt.Sprintf("plugin %q lacks required capability %q", pluginID, requiredCap)
			s.Plugins.RecordAudit(plugins.AuditRecord{
				PluginID:      pluginID,
				Channel:       "host",
				Action:        body.Method,
				Status:        "denied",
				ActorType:     "plugin",
				ActorID:       pluginID,
				ThreadID:      extractThreadIDFromHost(body.Params, nil),
				ParamsSummary: body.Params,
				Error:         errMsg,
			})
			jsonResponse(w, http.StatusForbidden, Object{"error": errMsg, "requiredCapability": requiredCap})
			return
		}
	}
	started := time.Now()
	result, err := s.callInternalPluginMethod(r.Context(), pluginID, body.Method, body.Params)
	if s.Plugins != nil {
		status := "ok"
		errText := ""
		if err != nil {
			status = "error"
			errText = err.Error()
		}
		s.Plugins.RecordAudit(plugins.AuditRecord{
			PluginID:      pluginID,
			Channel:       "host",
			Action:        body.Method,
			Status:        status,
			DurationMs:    time.Since(started).Milliseconds(),
			ActorType:     "plugin",
			ActorID:       pluginID,
			ThreadID:      extractThreadIDFromHost(body.Params, result),
			ParamsSummary: body.Params,
			ResultSummary: result,
			Error:         errText,
		})
	}
	if err != nil {
		jsonResponse(w, http.StatusBadRequest, Object{"error": err.Error()})
		return
	}
	jsonResponse(w, http.StatusOK, result)
}

func (s *Server) handleInternalPluginAudit(w http.ResponseWriter, r *http.Request) {
	if s.pluginHostToken == "" {
		jsonResponse(w, http.StatusUnauthorized, Object{"error": "plugin audit endpoint unavailable"})
		return
	}
	pluginID, verifiedPlugin, ok := s.authenticatePluginRequest(r)
	if !ok {
		jsonResponse(w, http.StatusUnauthorized, Object{"error": "invalid or missing bearer token"})
		return
	}
	var rec plugins.AuditRecord
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&rec); err != nil {
		jsonResponse(w, http.StatusBadRequest, Object{"error": "invalid audit body"})
		return
	}
	if verifiedPlugin {
		rec.PluginID = pluginID
	} else if strings.TrimSpace(rec.PluginID) == "" {
		rec.PluginID = pluginID
	}
	rec.Action = strings.TrimSpace(rec.Action)
	if rec.Action == "" {
		jsonResponse(w, http.StatusBadRequest, Object{"error": "action is required"})
		return
	}
	switch strings.ToLower(strings.TrimSpace(rec.Channel)) {
	case "mcp", "schedule", "plugin", "lifecycle":
		rec.Channel = strings.ToLower(strings.TrimSpace(rec.Channel))
	default:
		rec.Channel = "plugin"
	}
	if s.Plugins == nil {
		jsonResponse(w, http.StatusServiceUnavailable, Object{"error": "plugin service unavailable"})
		return
	}
	saved := s.Plugins.RecordAudit(rec)
	jsonResponse(w, http.StatusOK, Object{"ok": true, "id": saved.ID})
}

func (s *Server) callInternalPluginMethod(ctx context.Context, pluginID, method string, args Object) (any, error) {
	switch method {
	// Host API v1 (core.*)
	case "core.workspace.listProjects":
		return s.pluginHostListProjects(ctx)
	case "core.workspace.addProject", "host.addProject":
		return s.pluginCoreAddProject(ctx, args)
	case "core.workspace.listProviders":
		return s.pluginCoreListProviders(ctx, args)
	case "core.workspace.getEnvironment":
		return s.pluginCoreGetEnvironment(pluginID)
	case "core.threads.list":
		return s.pluginCoreListThreads(ctx, args)
	case "core.threads.get":
		return s.pluginCoreGetThread(ctx, args)
	case "core.threads.create":
		return s.pluginCoreCreateThread(ctx, args)
	case "core.threads.sendMessage":
		return s.pluginCoreSendMessage(ctx, args)
	case "core.threads.stop":
		return s.pluginCoreStopThread(ctx, args)
	case "core.telemetry.queryUsageRecords":
		return s.System.QueryUsageRecords(ctx, args)
	case "core.telemetry.getPricingCatalog":
		return s.System.PricingCatalog(ctx, args["refresh"] == true), nil
	case "core.storage.get":
		return s.pluginCoreStorageGet(pluginID, args)
	case "core.storage.set":
		return s.pluginCoreStorageSet(pluginID, args)
	case "core.storage.delete":
		return s.pluginCoreStorageDelete(pluginID, args)
	case "core.storage.list":
		return s.pluginCoreStorageList(pluginID, args)
	case "core.plugins.list":
		return s.pluginCoreListPlugins()
	case "core.plugins.call":
		return s.pluginCoreCallPlugin(ctx, pluginID, args)

	// Deprecated legacy aliases (host.*)
	case "host.listProjects":
		return s.pluginHostListProjects(ctx)
	case "host.listProviders":
		return s.pluginHostListProviders(ctx)
	case "host.launchAgent":
		return s.pluginHostLaunchAgent(ctx, args)
	case "host.getThreadStatus":
		return s.pluginHostGetThreadStatus(ctx, args)
	case "host.getUsageSummary":
		return s.pluginHostGetUsageSummary(ctx, args)
	case "host.refreshUsageRates":
		return s.pluginHostRefreshUsageRates(ctx, args)
	case "host.getProviderLimits":
		return s.pluginHostGetProviderLimits(ctx, args)
	default:
		return nil, errors.New("unknown plugin host method: " + method)
	}
}

func (s *Server) pluginCoreAddProject(ctx context.Context, args Object) (Object, error) {
	rawRoot := strings.TrimSpace(orchestration.Text(args["workspaceRoot"]))
	if rawRoot == "" {
		return nil, errors.New("workspaceRoot is required")
	}
	if rawRoot == "~" || strings.HasPrefix(rawRoot, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if rawRoot == "~" {
				rawRoot = home
			} else {
				rawRoot = filepath.Join(home, strings.TrimPrefix(rawRoot, "~/"))
			}
		}
	}
	root := filepath.Clean(rawRoot)
	if !filepath.IsAbs(root) {
		return nil, errors.New("workspaceRoot must be absolute")
	}
	info, err := os.Stat(root)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("workspaceRoot is not a directory")
	}
	canonRoot := root
	if eval, e := filepath.EvalSymlinks(root); e == nil {
		canonRoot = eval
	}
	snap, err := s.Engine.Projects(ctx)
	if err != nil {
		return nil, err
	}
	for _, p := range asObjectSlice(snap["projects"]) {
		if p == nil || p["deletedAt"] != nil {
			continue
		}
		existingRaw := strings.TrimSpace(orchestration.Text(p["workspaceRoot"]))
		if existingRaw == "" {
			continue
		}
		existingClean := filepath.Clean(existingRaw)
		existingCanon := existingClean
		if eval, e := filepath.EvalSymlinks(existingClean); e == nil {
			existingCanon = eval
		}
		if existingClean == root || existingCanon == canonRoot {
			return Object{"project": p, "created": false}, nil
		}
	}
	title := strings.TrimSpace(orchestration.Text(args["title"]))
	if title == "" {
		title = filepath.Base(root)
	}
	created, err := s.Engine.MutateProject(ctx, Object{
		"type":          "project.create",
		"commandId":     orchestration.ID(),
		"projectId":     orchestration.ID(),
		"title":         title,
		"workspaceRoot": root,
	})
	if err != nil {
		return nil, err
	}
	return Object{"project": created, "created": true}, nil
}

func (s *Server) pluginCoreListProviders(ctx context.Context, args Object) (Object, error) {
	includeLimits := args["includeLimits"] == true
	refreshLimits := args["refreshLimits"] == true
	readCtx := ctx
	if includeLimits || refreshLimits {
		readCtx = provider.WithUsageRead(ctx)
	}
	var (
		providers []map[string]any
		err       error
	)
	if refreshLimits {
		providers, err = s.Providers.RefreshProviders(readCtx, s.providerInstances(), Object{"refreshUsageLimits": true})
	} else {
		providers, err = s.Providers.Snapshot(readCtx, s.providerInstances())
	}
	if err != nil {
		return nil, err
	}
	entries := make([]Object, 0, len(providers))
	for _, raw := range providers {
		p := orchestration.Obj(raw)
		if p["enabled"] == false {
			continue
		}
		entry := Object{
			"instanceId":  p["instanceId"],
			"driver":      p["driver"],
			"displayName": p["displayName"],
			"status":      p["status"],
			"models":      p["models"],
		}
		if includeLimits || refreshLimits {
			entry["usageLimits"] = p["usageLimits"]
		}
		entries = append(entries, entry)
	}
	out := Object{
		"checkedAt":             orchestration.Now(),
		"providers":             entries,
		"defaultModelSelection": s.Settings.Get()["defaultModelSelection"],
	}
	return out, nil
}

func (s *Server) pluginCoreGetEnvironment(pluginID string) (Object, error) {
	dataDir := ""
	if pluginID != "" && s.Plugins != nil {
		dir, err := s.Plugins.PluginDataDir(pluginID)
		if err != nil {
			return nil, err
		}
		dataDir = dir
	}
	return Object{
		"environmentId": s.Config.EnvironmentID,
		"label":         s.Config.Label,
		"platform":      runtime.GOOS,
		"pluginDataDir": dataDir,
	}, nil
}

func (s *Server) pluginCoreListThreads(ctx context.Context, args Object) (Object, error) {
	shell, err := s.Engine.Shell(ctx)
	if err != nil {
		return nil, err
	}
	projectFilter := strings.TrimSpace(orchestration.Text(args["projectId"]))
	includeArchived := args["includeArchived"] == true
	limit := 100
	if args["limit"] != nil {
		switch v := args["limit"].(type) {
		case float64:
			if int(v) > 0 {
				limit = int(v)
			}
		case int:
			if v > 0 {
				limit = v
			}
		}
	}
	if limit > 500 {
		limit = 500
	}
	rawThreads := asObjectSlice(shell["threads"])
	items := make([]Object, 0, len(rawThreads))
	for _, t := range rawThreads {
		if t == nil || t["deletedAt"] != nil {
			continue
		}
		if !includeArchived && t["archivedAt"] != nil {
			continue
		}
		pid := orchestration.Text(t["projectId"])
		if projectFilter != "" && pid != projectFilter {
			continue
		}
		items = append(items, Object{
			"id":                 orchestration.Text(t["id"]),
			"projectId":          pid,
			"title":              orchestration.Text(t["title"]),
			"status":             orchestration.Text(t["status"]),
			"activeRunId":        t["activeRunId"],
			"activityRunStatus":  t["activityRunStatus"],
			"hasPendingApproval": t["pendingRuntimeRequest"] != nil,
			"model":              orchestration.Obj(t["modelSelection"])["model"],
			"branch":             orchestration.Text(t["branch"]),
			"createdAt":          t["createdAt"],
			"updatedAt":          t["updatedAt"],
			"archivedAt":         t["archivedAt"],
		})
		if len(items) >= limit {
			break
		}
	}
	return Object{"threads": items}, nil
}

func (s *Server) pluginCoreGetThread(ctx context.Context, args Object) (Object, error) {
	threadID := strings.TrimSpace(orchestration.Text(args["threadId"]))
	if threadID == "" {
		return nil, errors.New("threadId is required")
	}
	statusObj, err := s.pluginHostGetThreadStatus(ctx, args)
	if err != nil {
		return nil, err
	}
	detail, err := s.Engine.GetThread(ctx, threadID)
	if err != nil {
		return nil, err
	}
	proj := orchestration.Obj(detail["projection"])
	thread := orchestration.Obj(proj["thread"])
	if thread != nil {
		statusObj["title"] = orchestration.Text(thread["title"])
		statusObj["projectId"] = orchestration.Text(thread["projectId"])
	}
	if args["includeMessages"] == true {
		messages := asObjectSlice(proj["messages"])
		limit := 50
		if args["messageLimit"] != nil {
			if n, ok := args["messageLimit"].(float64); ok && int(n) > 0 && int(n) <= 200 {
				limit = int(n)
			}
		}
		if len(messages) > limit {
			messages = messages[len(messages)-limit:]
		}
		out := make([]Object, 0, len(messages))
		for _, m := range messages {
			if m == nil {
				continue
			}
			txt := orchestration.Text(m["text"])
			if len(txt) > maxPluginAssistantExcerptBytes {
				txt = txt[:maxPluginAssistantExcerptBytes]
			}
			out = append(out, Object{
				"id":        orchestration.Text(m["id"]),
				"role":      orchestration.Text(m["role"]),
				"text":      txt,
				"createdAt": m["createdAt"],
			})
		}
		statusObj["messages"] = out
	}
	return statusObj, nil
}

func (s *Server) pluginCoreCreateThread(ctx context.Context, args Object) (Object, error) {
	normalized := Object{}
	for k, v := range args {
		normalized[k] = v
	}
	if strings.TrimSpace(orchestration.Text(normalized["prompt"])) == "" {
		if initPrompt := strings.TrimSpace(orchestration.Text(normalized["initialPrompt"])); initPrompt != "" {
			normalized["prompt"] = initPrompt
		}
	}
	normalized["threadMode"] = "new"
	delete(normalized, "threadId")
	if strings.TrimSpace(orchestration.Text(normalized["title"])) == "" {
		normalized["title"] = "Plugin Thread"
	}
	return s.pluginHostLaunchAgent(ctx, normalized)
}

func (s *Server) pluginCoreSendMessage(ctx context.Context, args Object) (Object, error) {
	threadID := strings.TrimSpace(orchestration.Text(args["threadId"]))
	if threadID == "" {
		return nil, errors.New("threadId is required")
	}
	prompt := strings.TrimSpace(orchestration.Text(args["prompt"]))
	if prompt == "" {
		prompt = strings.TrimSpace(orchestration.Text(args["text"]))
	}
	if prompt == "" {
		return nil, errors.New("prompt is required")
	}
	detail, err := s.Engine.GetThread(ctx, threadID)
	if err != nil {
		return nil, err
	}
	proj := orchestration.Obj(detail["projection"])
	thread := orchestration.Obj(proj["thread"])
	if thread == nil || thread["deletedAt"] != nil {
		return nil, fmt.Errorf("thread %q not found", threadID)
	}
	runtimeMode := strings.TrimSpace(orchestration.Text(args["runtimeMode"]))
	if runtimeMode == "" {
		runtimeMode = orchestration.Text(thread["runtimeMode"])
	}
	if runtimeMode == "" {
		runtimeMode = "full-access"
	}
	switch runtimeMode {
	case "approval-required", "auto-accept-edits", "auto", "full-access":
	default:
		return nil, fmt.Errorf("unsupported runtimeMode %q", runtimeMode)
	}
	interactionMode := strings.TrimSpace(orchestration.Text(args["interactionMode"]))
	if interactionMode == "" {
		interactionMode = "default"
	}
	providersRes, err := s.pluginHostListProviders(ctx)
	if err != nil {
		return nil, err
	}
	providersList, _ := providersRes["providers"].([]Object)
	defaultSel := orchestration.Obj(providersRes["defaultModelSelection"])
	requestedInst := strings.TrimSpace(orchestration.Text(args["providerInstanceId"]))
	requestedModel := strings.TrimSpace(orchestration.Text(args["model"]))
	if requestedInst == "" {
		if existingSel := orchestration.Obj(thread["modelSelection"]); existingSel != nil {
			requestedInst = strings.TrimSpace(orchestration.Text(existingSel["instanceId"]))
			if requestedModel == "" {
				requestedModel = strings.TrimSpace(orchestration.Text(existingSel["model"]))
			}
		}
	}
	selection, err := pluginHostResolveModel(providersList, defaultSel, requestedInst, requestedModel)
	if err != nil {
		return nil, err
	}
	runKey := strings.TrimSpace(orchestration.Text(args["runKey"]))
	if runKey == "" {
		runKey = orchestration.ID()
	}
	cmd := Object{
		"type":            "message.dispatch",
		"commandId":       "plugin-msg:" + runKey,
		"threadId":        threadID,
		"messageId":       "plugin:" + runKey,
		"text":            prompt,
		"attachments":     []any{},
		"modelSelection":  selection,
		"runtimeMode":     runtimeMode,
		"interactionMode": interactionMode,
		"dispatchMode":    Object{"type": "queue_after_active"},
	}
	if _, err := s.Engine.Dispatch(ctx, cmd); err != nil {
		return nil, err
	}
	return Object{
		"threadId":           threadID,
		"projectId":          orchestration.Text(thread["projectId"]),
		"title":              orchestration.Text(thread["title"]),
		"providerInstanceId": selection["instanceId"],
		"model":              selection["model"],
		"reused":             true,
	}, nil
}

func (s *Server) pluginCoreStopThread(ctx context.Context, args Object) (Object, error) {
	threadID := strings.TrimSpace(orchestration.Text(args["threadId"]))
	if threadID == "" {
		return nil, errors.New("threadId is required")
	}
	if _, err := s.Engine.Dispatch(ctx, Object{
		"type":      "thread.stop",
		"commandId": "plugin-stop:" + orchestration.ID(),
		"threadId":  threadID,
	}); err != nil {
		return nil, err
	}
	return Object{"ok": true, "threadId": threadID}, nil
}

func (s *Server) pluginKVPath(pluginID string) (string, error) {
	if s.Plugins == nil {
		return "", errors.New("plugin service unavailable")
	}
	dir, err := s.Plugins.PluginDataDir(pluginID)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "kv.json"), nil
}

func readPluginKVFile(path string) (map[string]any, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]any{}, nil
		}
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil || out == nil {
		return map[string]any{}, nil
	}
	return out, nil
}

func writePluginKVFile(path string, data map[string]any) error {
	raw, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return err
	}
	if len(raw) > maxPluginKVBytes {
		return fmt.Errorf("plugin kv store exceeds %d bytes limit", maxPluginKVBytes)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func validateKVKey(raw any) (string, error) {
	key := strings.TrimSpace(orchestration.Text(raw))
	if key == "" {
		return "", errors.New("key is required")
	}
	if len(key) > maxPluginKVKeyBytes {
		return "", fmt.Errorf("key exceeds %d bytes", maxPluginKVKeyBytes)
	}
	return key, nil
}

func (s *Server) pluginCoreStorageGet(pluginID string, args Object) (Object, error) {
	key, err := validateKVKey(args["key"])
	if err != nil {
		return nil, err
	}
	path, err := s.pluginKVPath(pluginID)
	if err != nil {
		return nil, err
	}
	s.pluginKVmu.Lock()
	defer s.pluginKVmu.Unlock()
	store, err := readPluginKVFile(path)
	if err != nil {
		return nil, err
	}
	val, exists := store[key]
	return Object{"key": key, "exists": exists, "value": val}, nil
}

func (s *Server) pluginCoreStorageSet(pluginID string, args Object) (Object, error) {
	key, err := validateKVKey(args["key"])
	if err != nil {
		return nil, err
	}
	path, err := s.pluginKVPath(pluginID)
	if err != nil {
		return nil, err
	}
	s.pluginKVmu.Lock()
	defer s.pluginKVmu.Unlock()
	store, err := readPluginKVFile(path)
	if err != nil {
		return nil, err
	}
	store[key] = args["value"]
	if err := writePluginKVFile(path, store); err != nil {
		return nil, err
	}
	return Object{"ok": true, "key": key}, nil
}

func (s *Server) pluginCoreStorageDelete(pluginID string, args Object) (Object, error) {
	key, err := validateKVKey(args["key"])
	if err != nil {
		return nil, err
	}
	path, err := s.pluginKVPath(pluginID)
	if err != nil {
		return nil, err
	}
	s.pluginKVmu.Lock()
	defer s.pluginKVmu.Unlock()
	store, err := readPluginKVFile(path)
	if err != nil {
		return nil, err
	}
	_, existed := store[key]
	if existed {
		delete(store, key)
		if err := writePluginKVFile(path, store); err != nil {
			return nil, err
		}
	}
	return Object{"ok": true, "key": key, "deleted": existed}, nil
}

func (s *Server) pluginCoreStorageList(pluginID string, args Object) (Object, error) {
	prefix := strings.TrimSpace(orchestration.Text(args["prefix"]))
	path, err := s.pluginKVPath(pluginID)
	if err != nil {
		return nil, err
	}
	s.pluginKVmu.Lock()
	defer s.pluginKVmu.Unlock()
	store, err := readPluginKVFile(path)
	if err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(store))
	for k := range store {
		if prefix == "" || strings.HasPrefix(k, prefix) {
			keys = append(keys, k)
		}
	}
	return Object{"keys": keys}, nil
}

func (s *Server) pluginHostGetUsageSummary(ctx context.Context, args Object) (any, error) {
	v, handled, err := s.System.Dispatch(ctx, "server.getUsageSummary", args)
	if err != nil {
		return nil, err
	}
	if !handled {
		return nil, errors.New("usage summary handler unavailable")
	}
	return v, nil
}

func (s *Server) pluginHostRefreshUsageRates(ctx context.Context, args Object) (any, error) {
	v, handled, err := s.System.Dispatch(ctx, "server.refreshUsageRates", args)
	if err != nil {
		return nil, err
	}
	if !handled {
		return nil, errors.New("usage rates handler unavailable")
	}
	return v, nil
}

func (s *Server) pluginHostGetProviderLimits(ctx context.Context, args Object) (Object, error) {
	usageCtx := provider.WithUsageRead(ctx)
	var (
		providers []map[string]any
		err       error
	)
	if args["refresh"] == true {
		providers, err = s.Providers.RefreshProviders(usageCtx, s.providerInstances(), Object{"refreshUsageLimits": true})
	} else {
		providers, err = s.Providers.Snapshot(usageCtx, s.providerInstances())
	}
	if err != nil {
		return nil, err
	}
	entries := make([]Object, 0, len(providers))
	for _, raw := range providers {
		p := orchestration.Obj(raw)
		if p["enabled"] == false {
			continue
		}
		entries = append(entries, Object{
			"instanceId":  p["instanceId"],
			"driver":      p["driver"],
			"displayName": p["displayName"],
			"status":      p["status"],
			"usageLimits": p["usageLimits"],
		})
	}
	return Object{
		"checkedAt": orchestration.Now(),
		"providers": entries,
	}, nil
}

func asObjectSlice(v any) []Object {
	switch list := v.(type) {
	case []Object:
		return list
	case []any:
		out := make([]Object, 0, len(list))
		for _, item := range list {
			if obj := orchestration.Obj(item); obj != nil {
				out = append(out, obj)
			}
		}
		return out
	default:
		return nil
	}
}

func (s *Server) pluginHostListProjects(ctx context.Context) (Object, error) {
	snap, err := s.Engine.Projects(ctx)
	if err != nil {
		return nil, err
	}
	raw := asObjectSlice(snap["projects"])
	projects := make([]Object, 0, len(raw))
	for _, p := range raw {
		id := orchestration.Text(p["id"])
		if id == "" {
			continue
		}
		projects = append(projects, Object{
			"id":            id,
			"title":         orchestration.Text(p["title"]),
			"workspaceRoot": orchestration.Text(p["workspaceRoot"]),
		})
	}
	return Object{"projects": projects}, nil
}

func (s *Server) pluginHostListProviders(ctx context.Context) (Object, error) {
	providers, err := s.Providers.Snapshot(ctx, s.providerInstances())
	if err != nil {
		return nil, err
	}
	entries := make([]Object, 0, len(providers))
	for _, raw := range providers {
		p := orchestration.Obj(raw)
		if p["enabled"] == false {
			continue
		}
		entries = append(entries, Object{
			"instanceId":  p["instanceId"],
			"driver":      p["driver"],
			"displayName": p["displayName"],
			"status":      p["status"],
			"models":      p["models"],
		})
	}
	return Object{
		"providers":             entries,
		"defaultModelSelection": s.Settings.Get()["defaultModelSelection"],
	}, nil
}

func pluginHostResolveModel(providers []Object, defaultSel Object, requestedInstance, requestedModel string) (Object, error) {
	if requestedInstance != "" {
		model := requestedModel
		if model == "" {
			model = "default"
		}
		return Object{"instanceId": requestedInstance, "model": model}, nil
	}
	if len(defaultSel) > 0 {
		if id := strings.TrimSpace(orchestration.Text(defaultSel["instanceId"])); id != "" {
			model := strings.TrimSpace(requestedModel)
			if model == "" {
				model = strings.TrimSpace(orchestration.Text(defaultSel["model"]))
			}
			if model == "" {
				model = "default"
			}
			return Object{"instanceId": id, "model": model}, nil
		}
	}
	pickModel := func(p Object) string {
		if requestedModel != "" {
			return requestedModel
		}
		if models, ok := p["models"].([]map[string]any); ok {
			for _, m := range models {
				if m["isDefault"] == true {
					if slug := orchestration.Text(m["slug"]); slug != "" {
						return slug
					}
				}
			}
			if len(models) > 0 {
				if slug := orchestration.Text(models[0]["slug"]); slug != "" {
					return slug
				}
			}
		}
		for _, item := range orchestration.Arr(p["models"]) {
			if m := orchestration.Obj(item); m != nil && m["isDefault"] == true {
				if slug := orchestration.Text(m["slug"]); slug != "" {
					return slug
				}
			}
		}
		for _, item := range orchestration.Arr(p["models"]) {
			if m := orchestration.Obj(item); m != nil {
				if slug := orchestration.Text(m["slug"]); slug != "" {
					return slug
				}
			}
		}
		return "default"
	}
	var fallback Object
	for _, p := range providers {
		if orchestration.Text(p["status"]) == "ready" {
			return Object{"instanceId": p["instanceId"], "model": pickModel(p)}, nil
		}
		if fallback == nil {
			driver := orchestration.Text(p["driver"])
			if driver == "codex" || driver == "claudeAgent" || driver == "pi" {
				fallback = p
			}
		}
	}
	if fallback == nil && len(providers) > 0 {
		fallback = providers[0]
	}
	if fallback == nil {
		return nil, errors.New("no enabled provider available to launch agent")
	}
	return Object{"instanceId": fallback["instanceId"], "model": pickModel(fallback)}, nil
}

func (s *Server) pluginHostLaunchAgent(ctx context.Context, args Object) (Object, error) {
	prompt := strings.TrimSpace(orchestration.Text(args["prompt"]))
	if prompt == "" {
		return nil, errors.New("prompt is required")
	}
	projectsRes, err := s.pluginHostListProjects(ctx)
	if err != nil {
		return nil, err
	}
	projects, _ := projectsRes["projects"].([]Object)
	if len(projects) == 0 {
		return nil, errors.New("no project available to launch agent")
	}

	requestedProjectID := strings.TrimSpace(orchestration.Text(args["projectId"]))
	requestedCwd := strings.TrimSpace(orchestration.Text(args["cwd"]))
	var chosenProject Object
	if requestedProjectID != "" {
		for _, p := range projects {
			if orchestration.Text(p["id"]) == requestedProjectID {
				chosenProject = p
				break
			}
		}
		if chosenProject == nil {
			return nil, fmt.Errorf("project %q not found", requestedProjectID)
		}
	} else if requestedCwd != "" {
		cleanCwd := filepath.Clean(requestedCwd)
		for _, p := range projects {
			root := orchestration.Text(p["workspaceRoot"])
			if root != "" && filepath.Clean(root) == cleanCwd {
				chosenProject = p
				break
			}
		}
	}
	if chosenProject == nil {
		chosenProject = projects[0]
	}
	projectID := orchestration.Text(chosenProject["id"])

	runtimeMode := strings.TrimSpace(orchestration.Text(args["runtimeMode"]))
	if runtimeMode == "" {
		runtimeMode = "full-access"
	}
	switch runtimeMode {
	case "approval-required", "auto-accept-edits", "auto", "full-access":
	default:
		return nil, fmt.Errorf("unsupported runtimeMode %q", runtimeMode)
	}
	interactionMode := strings.TrimSpace(orchestration.Text(args["interactionMode"]))
	if interactionMode == "" {
		interactionMode = "default"
	}

	providersRes, err := s.pluginHostListProviders(ctx)
	if err != nil {
		return nil, err
	}
	providersList, _ := providersRes["providers"].([]Object)
	defaultSel := orchestration.Obj(providersRes["defaultModelSelection"])
	selection, err := pluginHostResolveModel(
		providersList,
		defaultSel,
		strings.TrimSpace(orchestration.Text(args["providerInstanceId"])),
		strings.TrimSpace(orchestration.Text(args["model"])),
	)
	if err != nil {
		return nil, err
	}

	title := strings.TrimSpace(orchestration.Text(args["title"]))
	if title == "" {
		title = "[Cron] Scheduled Task"
	}
	runKey := strings.TrimSpace(orchestration.Text(args["runKey"]))
	if runKey == "" {
		runKey = orchestration.ID()
	}

	threadMode := strings.TrimSpace(orchestration.Text(args["threadMode"]))
	threadID := strings.TrimSpace(orchestration.Text(args["threadId"]))
	if threadMode == "reuse" && threadID != "" {
		if detail, getErr := s.Engine.GetThread(ctx, threadID); getErr == nil {
			proj := orchestration.Obj(detail["projection"])
			thread := orchestration.Obj(proj["thread"])
			if thread["deletedAt"] == nil {
				cmd := Object{
					"type":            "message.dispatch",
					"commandId":       "cron-msg:" + runKey,
					"threadId":        threadID,
					"messageId":       "cron:" + runKey,
					"text":            prompt,
					"attachments":     []any{},
					"modelSelection":  selection,
					"runtimeMode":     runtimeMode,
					"interactionMode": interactionMode,
					"dispatchMode":    Object{"type": "queue_after_active"},
				}
				if _, err := s.Engine.Dispatch(ctx, cmd); err != nil {
					return nil, err
				}
				return Object{
					"threadId":           threadID,
					"projectId":          projectID,
					"title":              title,
					"providerInstanceId": selection["instanceId"],
					"model":              selection["model"],
					"reused":             true,
				}, nil
			}
		}
	}

	launchInput := Object{
		"commandId":         "cron-launch:" + runKey,
		"projectId":         projectID,
		"title":             title,
		"workspaceStrategy": Object{"type": "root"},
		"modelSelection":    selection,
		"runtimeMode":       runtimeMode,
		"interactionMode":   interactionMode,
		"creationSource":    "web",
		"initialMessage": Object{
			"text":        prompt,
			"attachments": []any{},
		},
	}
	res, err := s.launchThread(ctx, launchInput)
	if err != nil {
		return nil, err
	}
	out := orchestration.Obj(res)
	return Object{
		"threadId":           orchestration.Text(out["threadId"]),
		"projectId":          projectID,
		"title":              title,
		"providerInstanceId": selection["instanceId"],
		"model":              selection["model"],
		"reused":             false,
	}, nil
}

func (s *Server) pluginHostGetThreadStatus(ctx context.Context, args Object) (Object, error) {
	threadID := strings.TrimSpace(orchestration.Text(args["threadId"]))
	if threadID == "" {
		return nil, errors.New("threadId is required")
	}
	detail, err := s.Engine.GetThread(ctx, threadID)
	if err != nil {
		return nil, err
	}
	proj := orchestration.Obj(detail["projection"])
	runs := asObjectSlice(proj["runs"])
	var latest Object
	var bestOrdinal int64 = -1
	for _, run := range runs {
		if run == nil {
			continue
		}
		var ord int64
		switch v := run["ordinal"].(type) {
		case float64:
			ord = int64(v)
		case int64:
			ord = v
		case int:
			ord = int64(v)
		}
		if latest == nil || ord >= bestOrdinal {
			latest = run
			bestOrdinal = ord
		}
	}
	latestRunID := ""
	latestRunStatus := ""
	lastError := ""
	completedAt := any(nil)
	if latest != nil {
		latestRunID = orchestration.Text(latest["id"])
		latestRunStatus = orchestration.Text(latest["status"])
		lastError = orchestration.Text(latest["error"])
		if lastError == "" {
			lastError = orchestration.Text(latest["lastError"])
		}
		if latest["completedAt"] != nil {
			completedAt = latest["completedAt"]
		}
	}
	lastAssistant := ""
	messages := asObjectSlice(proj["messages"])
	for i := len(messages) - 1; i >= 0; i-- {
		m := messages[i]
		if m == nil || orchestration.Text(m["role"]) != "assistant" {
			continue
		}
		text := strings.TrimSpace(orchestration.Text(m["text"]))
		if text == "" {
			continue
		}
		if len(text) > maxPluginAssistantExcerptBytes {
			text = text[:maxPluginAssistantExcerptBytes]
		}
		lastAssistant = text
		break
	}
	status := latestRunStatus
	if status == "" {
		status = "idle"
	}
	return Object{
		"threadId":             threadID,
		"status":               status,
		"latestRunId":          latestRunID,
		"latestRunStatus":      latestRunStatus,
		"lastError":            lastError,
		"lastAssistantMessage": lastAssistant,
		"completedAt":          completedAt,
	}, nil
}

func (s *Server) pluginCoreListPlugins() (Object, error) {
	if s.Plugins == nil {
		return Object{"plugins": []Object{}}, nil
	}
	summaries := s.Plugins.List()
	items := make([]Object, 0, len(summaries))
	for _, p := range summaries {
		items = append(items, Object{
			"id":            p.ID,
			"name":          p.Name,
			"version":       p.Version,
			"description":   p.Description,
			"enabled":       p.Enabled,
			"status":        p.Status,
			"capabilities":  p.Capabilities,
			"sidebarPages":  p.SidebarPages,
			"mcpServerName": p.MCPServerName,
		})
	}
	return Object{"plugins": items}, nil
}

func (s *Server) pluginCallCreatesCycle(caller, target string) bool {
	if caller == "" || target == "" {
		return false
	}
	if caller == target {
		return true
	}
	visited := map[string]bool{target: true}
	queue := []string{target}
	for len(queue) > 0 {
		curr := queue[0]
		queue = queue[1:]
		for next, count := range s.pluginCallEdges[curr] {
			if count <= 0 {
				continue
			}
			if next == caller {
				return true
			}
			if !visited[next] {
				visited[next] = true
				queue = append(queue, next)
			}
		}
	}
	return false
}

func (s *Server) pluginCoreCallPlugin(ctx context.Context, callerPluginID string, args Object) (any, error) {
	if s.Plugins == nil {
		return nil, errors.New("plugin service unavailable")
	}
	targetPluginID := strings.TrimSpace(orchestration.Text(args["pluginId"]))
	if targetPluginID == "" || !hostPluginIDPattern.MatchString(targetPluginID) {
		return nil, errors.New("valid pluginId is required")
	}
	method := strings.TrimSpace(orchestration.Text(args["method"]))
	if method == "" {
		return nil, errors.New("method is required")
	}
	caller := strings.TrimSpace(callerPluginID)
	if caller != "" && targetPluginID == caller {
		return nil, fmt.Errorf("plugin %q cannot call itself via core.plugins.call", caller)
	}
	if caller != "" {
		s.pluginCallMu.Lock()
		if s.pluginCallEdges == nil {
			s.pluginCallEdges = map[string]map[string]int{}
		}
		if s.pluginCallCreatesCycle(caller, targetPluginID) {
			s.pluginCallMu.Unlock()
			return nil, errors.New("cyclic plugin call detected")
		}
		if s.pluginCallEdges[caller] == nil {
			s.pluginCallEdges[caller] = map[string]int{}
		}
		s.pluginCallEdges[caller][targetPluginID]++
		s.pluginCallMu.Unlock()
		defer func() {
			s.pluginCallMu.Lock()
			if m := s.pluginCallEdges[caller]; m != nil {
				m[targetPluginID]--
				if m[targetPluginID] <= 0 {
					delete(m, targetPluginID)
				}
				if len(m) == 0 {
					delete(s.pluginCallEdges, caller)
				}
			}
			s.pluginCallMu.Unlock()
		}()
	}

	params := args["params"]
	if params == nil {
		params = Object{}
	}
	callCtx := ctx
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		callCtx, cancel = context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
	} else {
		var cancel context.CancelFunc
		callCtx, cancel = context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
	}
	actorID := caller
	if actorID == "" {
		actorID = "internal"
	}
	callCtx = plugins.WithAuditActor(callCtx, plugins.AuditActor{
		Type:  "plugin",
		ID:    actorID,
		Label: actorID,
	})
	return s.Plugins.Call(callCtx, targetPluginID, method, params)
}
