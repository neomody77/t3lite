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
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"t3lite.local/server/internal/orchestration"
	"t3lite.local/server/internal/plugins"
	"t3lite.local/server/internal/provider"
)

const maxPluginAssistantExcerptBytes = 4096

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
	pluginID, _, ok := s.authenticatePluginRequest(r)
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
	started := time.Now()
	result, err := s.callInternalPluginMethod(r.Context(), body.Method, body.Params)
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

func (s *Server) callInternalPluginMethod(ctx context.Context, method string, args Object) (any, error) {
	switch method {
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
