package provider

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
)

//go:embed pi_permission_extension.ts
var piPermissionExtensionSource string

const (
	piPermissionExtensionFilename = "pi-t3-permission-extension.ts"
	piMaxImageBytes               = 20 << 20
	piProbeMinTimeout             = 15 * time.Second
	piSettleGrace                 = 150 * time.Millisecond
)

var piThinkingLevels = []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"}

var piThinkingLevelLabels = map[string]string{
	"off":     "Off",
	"minimal": "Minimal",
	"low":     "Low",
	"medium":  "Medium",
	"high":    "High",
	"xhigh":   "Extra High",
	"max":     "Max",
}

func piDefaultModel() map[string]any {
	return map[string]any{
		"slug":     "default",
		"name":     "Pi default",
		"isCustom": false,
		"capabilities": map[string]any{
			"optionDescriptors": []any{},
		},
	}
}

func isPiThinkingLevel(value string) bool {
	_, ok := piThinkingLevelLabels[value]
	return ok
}

func clampPiThinkingLevel(input string, available []string) string {
	if input == "" || len(available) == 0 {
		return ""
	}
	indexOf := func(target string) int {
		for i, level := range piThinkingLevels {
			if level == target {
				return i
			}
		}
		return -1
	}
	reqIdx := indexOf(input)
	if reqIdx < 0 {
		return ""
	}
	has := func(target string) bool {
		for _, level := range available {
			if level == target {
				return true
			}
		}
		return false
	}
	if has(input) {
		return input
	}
	for i := reqIdx + 1; i < len(piThinkingLevels); i++ {
		if has(piThinkingLevels[i]) {
			return piThinkingLevels[i]
		}
	}
	for i := reqIdx - 1; i >= 0; i-- {
		if has(piThinkingLevels[i]) {
			return piThinkingLevels[i]
		}
	}
	return available[0]
}

func piModelCapabilities(model map[string]any, defaultThinking string) map[string]any {
	descriptors := make([]any, 0, 2)
	if model["reasoning"] == true {
		levelMap := obj(model["thinkingLevelMap"])
		available := make([]string, 0, len(piThinkingLevels))
		for _, level := range piThinkingLevels {
			if levelMap != nil {
				if mapped, exists := levelMap[level]; exists && mapped == nil {
					continue
				}
			}
			if level == "xhigh" || level == "max" {
				if levelMap == nil {
					continue
				}
				if mapped, exists := levelMap[level]; !exists || mapped == nil {
					continue
				}
			}
			available = append(available, level)
		}
		if len(available) > 0 {
			defaultLevel := clampPiThinkingLevel(defaultThinking, available)
			options := make([]any, 0, len(available))
			for _, level := range available {
				opt := map[string]any{
					"id":    level,
					"label": piThinkingLevelLabels[level],
				}
				if level == defaultLevel {
					opt["isDefault"] = true
				}
				options = append(options, opt)
			}
			descriptors = append(descriptors, map[string]any{
				"id":      "thinking",
				"label":   "Thinking",
				"type":    "select",
				"options": options,
			})
		}
	}
	if tiers, ok := model["serviceTiers"].([]any); ok && len(tiers) > 0 {
		seen := map[string]bool{"default": true}
		options := []any{map[string]any{"id": "default", "label": "Standard", "isDefault": true}}
		for _, raw := range tiers {
			tier := obj(raw)
			id := strings.TrimSpace(str(tier["id"]))
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			label := strings.TrimSpace(str(tier["name"]))
			if label == "" {
				label = id
			}
			opt := map[string]any{"id": id, "label": label}
			if desc := strings.TrimSpace(str(tier["description"])); desc != "" {
				opt["description"] = desc
			}
			options = append(options, opt)
		}
		if len(options) > 1 {
			descriptors = append(descriptors, map[string]any{
				"id":           "serviceTier",
				"label":        "Service Tier",
				"type":         "select",
				"options":      options,
				"currentValue": "default",
			})
		}
	}
	return map[string]any{"optionDescriptors": descriptors}
}

func parsePiDiscoveredModels(modelsData, stateData map[string]any) ([]map[string]any, error) {
	rawModels, ok := modelsData["models"].([]any)
	if !ok {
		return nil, errors.New("invalid Pi model inventory")
	}
	activeModel := obj(stateData["model"])
	activeProvider := str(activeModel["provider"])
	activeModelID := str(activeModel["id"])
	activeThinking := str(stateData["thinkingLevel"])

	seen := map[string]bool{}
	parsed := make([]map[string]any, 0, len(rawModels))
	for _, raw := range rawModels {
		entry := obj(raw)
		provider := strings.TrimSpace(str(entry["provider"]))
		id := strings.TrimSpace(str(entry["id"]))
		if provider == "" || id == "" {
			continue
		}
		slug := provider + "/" + id
		if seen[slug] {
			continue
		}
		seen[slug] = true
		name := strings.TrimSpace(str(entry["name"]))
		if name == "" {
			name = slug
		}
		defaultThinking := ""
		isDefault := false
		if provider == activeProvider && id == activeModelID {
			defaultThinking = activeThinking
			isDefault = true
		}
		model := map[string]any{
			"slug":         slug,
			"name":         name,
			"subProvider":  provider,
			"isCustom":     false,
			"capabilities": piModelCapabilities(entry, defaultThinking),
		}
		if isDefault {
			model["isDefault"] = true
		}
		parsed = append(parsed, model)
	}
	return parsed, nil
}

func normalizePiSkillScope(scope string) string {
	switch strings.ToLower(strings.TrimSpace(scope)) {
	case "global", "personal":
		return "user"
	case "workspace", "local":
		return "project"
	default:
		return strings.TrimSpace(scope)
	}
}

func parsePiDiscoveredCommands(commandsData map[string]any) ([]any, []any) {
	slashCommands := []any{
		map[string]any{
			"name":        "compact",
			"description": "Summarize the conversation and reduce context usage",
			"input":       map[string]any{"hint": "Optional instructions"},
		},
	}
	skills := []any{}
	rawCommands, _ := commandsData["commands"].([]any)
	for _, raw := range rawCommands {
		cmd := obj(raw)
		commandName := strings.TrimSpace(str(cmd["name"]))
		if commandName == "" {
			continue
		}
		description := strings.TrimSpace(str(cmd["description"]))
		if str(cmd["source"]) == "skill" {
			name := strings.TrimPrefix(commandName, "skill:")
			if name == "" {
				continue
			}
			sourceInfo := obj(cmd["sourceInfo"])
			iface := obj(cmd["interface"])
			path := firstNonEmpty(str(sourceInfo["path"]), str(cmd["path"]), "pi:skill:"+name)
			scope := normalizePiSkillScope(firstNonEmpty(str(sourceInfo["scope"]), str(cmd["location"])))
			displayName := firstNonEmpty(str(cmd["displayName"]), str(sourceInfo["displayName"]), str(iface["displayName"]))
			shortDesc := firstNonEmpty(str(cmd["shortDescription"]), str(sourceInfo["shortDescription"]), str(iface["shortDescription"]))
			skill := map[string]any{
				"name":    name,
				"path":    path,
				"enabled": true,
			}
			if description != "" {
				skill["description"] = description
			}
			if scope != "" {
				skill["scope"] = scope
			}
			if displayName != "" {
				skill["displayName"] = displayName
			}
			if shortDesc != "" {
				skill["shortDescription"] = shortDesc
			}
			skills = append(skills, skill)
			continue
		}
		if commandName == "compact" {
			continue
		}
		entry := map[string]any{"name": commandName}
		if description != "" {
			entry["description"] = description
		}
		slashCommands = append(slashCommands, entry)
	}
	return slashCommands, skills
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func resolvePiModelSlug(slug string, reported []any) (string, string, bool) {
	for _, raw := range reported {
		m := obj(raw)
		provider := str(m["provider"])
		id := str(m["id"])
		if provider != "" && id != "" && provider+"/"+id == slug {
			return provider, id, true
		}
	}
	provider, id, ok := strings.Cut(slug, "/")
	if !ok || provider == "" || id == "" {
		return "", "", false
	}
	return provider, id, true
}

func parsePiCompactCommand(text string) (string, bool) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "/compact" {
		return "", true
	}
	if !strings.HasPrefix(trimmed, "/compact") {
		return "", false
	}
	rest := trimmed[len("/compact"):]
	if rest == "" {
		return "", true
	}
	r := []rune(rest)[0]
	if !unicode.IsSpace(r) {
		return "", false
	}
	return strings.TrimSpace(rest), true
}

func filterPiArgs(args []string, stripSessionFlags bool) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg := args[i]
		flag, _, hasEq := strings.Cut(arg, "=")
		switch flag {
		case "--mode":
			if !hasEq && i+1 < len(args) {
				i++
			}
			continue
		}
		if stripSessionFlags {
			switch flag {
			case "--session", "--session-id", "--fork", "--name", "-n":
				if !hasEq && i+1 < len(args) {
					i++
				}
				continue
			case "--continue", "-c", "--resume", "-r", "--no-session":
				continue
			}
		}
		out = append(out, arg)
	}
	return out
}

func hasPiExtension(args []string, extPath string) bool {
	want := filepath.Clean(extPath)
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--extension" || arg == "-e":
			if i+1 < len(args) && filepath.Clean(args[i+1]) == want {
				return true
			}
			i++
		case strings.HasPrefix(arg, "--extension="):
			if filepath.Clean(strings.TrimPrefix(arg, "--extension=")) == want {
				return true
			}
		case strings.HasPrefix(arg, "-e="):
			if filepath.Clean(strings.TrimPrefix(arg, "-e=")) == want {
				return true
			}
		}
	}
	return false
}

func hasPiTrustFlag(args []string) bool {
	for _, arg := range args {
		switch arg {
		case "--approve", "-a", "--no-approve", "-na":
			return true
		}
	}
	return false
}

func materializePiPermissionExtension(baseDir string) (string, error) {
	dir := filepath.Join(baseDir, "userdata", "cache", "provider-pi")
	if err := privateDirectory(dir); err != nil {
		return "", err
	}
	dest := filepath.Join(dir, piPermissionExtensionFilename)
	want := []byte(piPermissionExtensionSource)
	if existing, err := os.ReadFile(dest); err == nil && bytes.Equal(existing, want) {
		return dest, nil
	}
	f, err := os.CreateTemp(dir, ".pi-ext-*")
	if err != nil {
		return "", err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return "", err
	}
	if _, err := f.Write(want); err != nil {
		_ = f.Close()
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, dest); err != nil {
		return "", err
	}
	return dest, nil
}

func piSessionMatchesCwd(sessionFile, cwd string) bool {
	info, err := os.Stat(sessionFile)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	f, err := os.Open(sessionFile)
	if err != nil {
		return false
	}
	defer f.Close()
	reader := bufio.NewReader(io.LimitReader(f, 1<<20))
	line, err := reader.ReadBytes('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return false
	}
	line = bytes.TrimSpace(line)
	if len(line) == 0 {
		return true
	}
	var header map[string]any
	if json.Unmarshal(line, &header) != nil {
		return true
	}
	sessionCwd := strings.TrimSpace(str(header["cwd"]))
	if sessionCwd == "" || sessionCwd == cwd {
		return true
	}
	if realCwd, err := filepath.EvalSymlinks(cwd); err == nil && sessionCwd == realCwd {
		return true
	}
	if realSessionCwd, err := filepath.EvalSymlinks(sessionCwd); err == nil {
		if realCwd, err := filepath.EvalSymlinks(cwd); err == nil && realSessionCwd == realCwd {
			return true
		}
		return realSessionCwd == cwd
	}
	return false
}

func piRequest(ctx context.Context, p *cliProcess, id string, payload map[string]any) (map[string]any, error) {
	frame := cloneMap(payload)
	frame["id"] = id
	if err := p.write(frame); err != nil {
		return nil, err
	}
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case in, ok := <-p.frames:
			if !ok {
				return nil, p.exitError(ctx)
			}
			if in.err != nil {
				return nil, fmt.Errorf("invalid Pi RPC JSON stream: %w", in.err)
			}
			msg := in.data
			if str(msg["type"]) != "response" || str(msg["id"]) != id {
				continue
			}
			if msg["success"] == false {
				detail := strings.TrimSpace(str(msg["error"]))
				if detail == "" {
					detail = fmt.Sprintf("Pi %s failed", str(payload["type"]))
				}
				return nil, errors.New(detail)
			}
			return obj(msg["data"]), nil
		}
	}
}

func piProbeInventoryOnce(ctx context.Context, cfg instanceConfig, cwd string, extraArgs []string) (map[string]any, map[string]any, map[string]any, error) {
	args := []string{"--mode", "rpc", "--no-session", "--offline"}
	args = append(args, filterPiArgs(cfg.args, true)...)
	args = append(args, extraArgs...)
	p, err := startProcess(ctx, cfg, cwd, args)
	if err != nil {
		return nil, nil, nil, err
	}
	defer p.close()
	stateData, err := piRequest(ctx, p, "probe-state", map[string]any{"type": "get_state"})
	if err != nil {
		return nil, nil, nil, err
	}
	modelsData, err := piRequest(ctx, p, "probe-models", map[string]any{"type": "get_available_models"})
	if err != nil {
		return nil, nil, nil, err
	}
	commandsData, _ := piRequest(ctx, p, "probe-commands", map[string]any{"type": "get_commands"})
	return stateData, modelsData, commandsData, nil
}

func piProbeInventory(ctx context.Context, cfg instanceConfig, cwd string) (map[string]any, map[string]any, map[string]any, error) {
	stateData, modelsData, commandsData, err := piProbeInventoryOnce(ctx, cfg, cwd, nil)
	if err == nil || ctx.Err() != nil || hasPiTrustFlag(cfg.args) {
		return stateData, modelsData, commandsData, err
	}
	lower := strings.ToLower(err.Error())
	if strings.Contains(lower, "exited") || strings.Contains(lower, "closed its output") {
		return piProbeInventoryOnce(ctx, cfg, cwd, []string{"--no-approve"})
	}
	return nil, nil, nil, err
}

func (m *Manager) probePiSnapshot(ctx context.Context, _ string, cfg instanceConfig, modelCfg, snapshot map[string]any) {
	timeout := max(m.config.ProbeTimeout, piProbeMinTimeout)
	if deadline, ok := ctx.Deadline(); ok {
		if rem := time.Until(deadline); rem > 0 && rem < timeout {
			timeout = rem
		}
	}
	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	version, probeErr := collect(probeCtx, cfg, m.config.BaseDir, []string{"--version"})
	if probeErr != nil {
		snapshot["message"] = fmt.Sprintf("provider version probe failed: %v", probeErr)
		return
	}
	snapshot["installed"] = true
	if parsed := versionPattern.FindString(version); parsed != "" {
		snapshot["version"] = parsed
	}
	snapshot["supportedRuntimeModes"] = []string{"approval-required", "auto-accept-edits", "full-access"}
	snapshot["reportsContextWindow"] = true

	invCtx, invCancel := context.WithTimeout(ctx, timeout)
	defer invCancel()
	stateData, modelsData, commandsData, err := piProbeInventory(invCtx, cfg, m.config.BaseDir)
	if err != nil {
		snapshot["status"] = "warning"
		snapshot["auth"] = map[string]any{"status": "unknown"}
		snapshot["message"] = fmt.Sprintf("Pi model discovery failed: %v", err)
		return
	}
	discovered, parseErr := parsePiDiscoveredModels(modelsData, stateData)
	if parseErr != nil {
		snapshot["status"] = "warning"
		snapshot["auth"] = map[string]any{"status": "unknown"}
		snapshot["message"] = fmt.Sprintf("Pi model discovery failed: %v", parseErr)
		return
	}
	base := make([]map[string]any, 0, len(discovered)+1)
	base = append(base, piDefaultModel())
	base = append(base, discovered...)
	base = MergeModels(base, modelCfg["models"])
	snapshot["models"] = MergeModels(base, modelCfg["customModels"])

	slashCommands, skills := parsePiDiscoveredCommands(commandsData)
	snapshot["slashCommands"] = slashCommands
	snapshot["skills"] = skills

	if len(discovered) > 0 {
		snapshot["status"] = "ready"
		snapshot["auth"] = map[string]any{"status": "authenticated"}
	} else {
		snapshot["status"] = "warning"
		snapshot["auth"] = map[string]any{"status": "unauthenticated"}
		snapshot["message"] = "No Pi models available. Configure credentials or ~/.pi/agent/models.json and refresh."
	}
}

func (m *Manager) piInput(req Request) (map[string]any, error) {
	text, err := m.promptWithAttachments(req)
	if err != nil {
		return nil, err
	}
	var images []map[string]any
	for i, raw := range req.Attachments {
		a := obj(raw)
		path := attachmentPath(a)
		if strings.TrimSpace(path) == "" {
			continue
		}
		path = m.path(path)
		media := firstNonEmpty(str(a["mimeType"]), str(a["mediaType"]), mime.TypeByExtension(filepath.Ext(path)))
		parsedMedia, _, parseErr := mime.ParseMediaType(media)
		if parseErr != nil || !strings.HasPrefix(parsedMedia, "image/") {
			continue
		}
		info, statErr := os.Lstat(path)
		if statErr != nil || !info.Mode().IsRegular() {
			return nil, fmt.Errorf("image attachment %d is unavailable", i+1)
		}
		if info.Size() > piMaxImageBytes {
			return nil, fmt.Errorf("image attachment %d exceeds 20 MiB limit", i+1)
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return nil, fmt.Errorf("read image attachment %d: %w", i+1, readErr)
		}
		images = append(images, map[string]any{
			"type":     "image",
			"data":     base64.StdEncoding.EncodeToString(data),
			"mimeType": parsedMedia,
		})
	}
	out := map[string]any{"message": text}
	if len(images) > 0 {
		out["images"] = images
	}
	return out, nil
}

type piPendingUI struct {
	nativeID    string
	method      string
	approvalKey string
	questionID  string
}

func piApprovalMethod(title string) string {
	if strings.HasPrefix(title, "Allow ") && strings.HasSuffix(title, "?") {
		toolName := strings.TrimSuffix(strings.TrimPrefix(title, "Allow "), "?")
		if toolName == "edit" || toolName == "write" {
			return "fileChange"
		}
	}
	return "commandExecution"
}

func piContentText(content any) string {
	switch c := content.(type) {
	case string:
		return c
	case []any:
		var b strings.Builder
		for _, raw := range c {
			block := obj(raw)
			if str(block["type"]) == "text" {
				b.WriteString(str(block["text"]))
			}
		}
		return b.String()
	default:
		return ""
	}
}

func piExtractNumber(m map[string]any, keys ...string) (int, bool) {
	for _, k := range keys {
		if n, ok := asInt(m[k]); ok {
			return n, true
		}
	}
	return 0, false
}

func piUsageEvent(raw any, contextWindow int) (map[string]any, string, bool) {
	usage := obj(raw)
	if len(usage) == 0 {
		return nil, "", false
	}
	input, hasInput := piExtractNumber(usage, "input", "inputTokens")
	output, hasOutput := piExtractNumber(usage, "output", "outputTokens")
	cacheRead, _ := piExtractNumber(usage, "cacheRead", "cachedInputTokens")
	cacheWrite, _ := piExtractNumber(usage, "cacheWrite", "cacheCreationTokens")
	reasoning, _ := piExtractNumber(usage, "reasoning", "reasoningOutputTokens")
	total, hasTotal := piExtractNumber(usage, "totalTokens", "total")
	if !hasInput && !hasOutput && !hasTotal {
		return nil, "", false
	}
	totalInput := input + cacheRead + cacheWrite
	used := total
	if !hasTotal {
		used = totalInput + output
	}
	payload := map[string]any{
		"usedTokens":            used,
		"inputTokens":           totalInput,
		"cachedInputTokens":     cacheRead,
		"outputTokens":          output,
		"reasoningOutputTokens": reasoning,
	}
	if contextWindow > 0 {
		payload["maxTokens"] = contextWindow
	}
	key := fmt.Sprintf("%d:%d:%d:%d:%d:%d", used, totalInput, cacheRead, output, reasoning, contextWindow)
	return payload, key, true
}

func emitPiUsage(emit eventSink, raw any, contextWindow int) {
	if payload, _, ok := piUsageEvent(raw, contextWindow); ok {
		emit("usage", payload)
	}
}

func piWithEnv(cfg instanceConfig, extra map[string]string) instanceConfig {
	merged := map[string]string{}
	for _, entry := range cfg.env {
		if k, v, ok := strings.Cut(entry, "="); ok {
			merged[k] = v
		}
	}
	for k, v := range extra {
		merged[k] = v
	}
	out := cfg
	out.env = make([]string, 0, len(merged))
	for k, v := range merged {
		out.env = append(out.env, k+"="+v)
	}
	return out
}

func piExtractAnswerText(answers map[string]any, questionID string) (string, bool) {
	entry := obj(answers[questionID])
	if entry != nil {
		if arr, ok := entry["answers"].([]any); ok && len(arr) > 0 {
			if s, ok := arr[0].(string); ok {
				return s, true
			}
		}
	}
	if s, ok := answers[questionID].(string); ok {
		return s, true
	}
	if arr, ok := answers[questionID].([]any); ok && len(arr) > 0 {
		if s, ok := arr[0].(string); ok {
			return s, true
		}
	}
	return "", false
}

func (m *Manager) runPi(ctx context.Context, req Request, cfg instanceConfig, run *activeRun, emit eventSink) (err error) {
	mode, err := runtimeMode(req.RuntimeMode)
	if err != nil {
		return err
	}
	input, err := m.piInput(req)
	if err != nil {
		return err
	}
	extPath, err := materializePiPermissionExtension(m.config.BaseDir)
	if err != nil {
		return fmt.Errorf("materialize Pi permission extension: %w", err)
	}
	args := []string{"--mode", "rpc"}
	if req.ResumeID != "" {
		if strings.ContainsAny(req.ResumeID, `/\`) {
			if piSessionMatchesCwd(req.ResumeID, req.Cwd) {
				args = append(args, "--session", req.ResumeID)
			}
		} else {
			args = append(args, "--session", req.ResumeID)
		}
	}
	args = append(args, filterPiArgs(cfg.args, false)...)
	var instructions []string
	if inst := strings.TrimSpace(req.HostInstructions); inst != "" {
		instructions = append(instructions, inst)
	}
	for _, srv := range req.MCPServers {
		if inst := strings.TrimSpace(srv.AgentInstructions); inst != "" {
			instructions = append(instructions, inst)
		}
	}
	if len(instructions) > 0 {
		args = append(args, "--append-system-prompt", strings.Join(instructions, "\n\n"))
	}
	if !hasPiExtension(args, extPath) {
		args = append(args, "--extension", extPath)
	}
	piMode := mode
	if piMode == "auto" {
		piMode = "approval-required"
	}
	launchCfg := piWithEnv(cfg, map[string]string{
		"T3_PI_RUNTIME_MODE":       piMode,
		"T3CODE_THREAD_ID":         req.ThreadID,
		"T3_PI_MCP_EXTENSION_PATH": extPath,
	})
	p, err := startProcess(ctx, launchCfg, req.Cwd, args)
	if err != nil {
		return err
	}
	tools := map[string]map[string]any{}
	toolOutputLen := map[string]int{}
	defer func() {
		p.close()
	}()
	defer func() {
		if ctx.Err() != nil {
			p.cancelProcess()
		}
	}()
	defer func() { settleTools(tools, err, emit) }()
	p.setInterrupt(map[string]any{"type": "abort"})

	stateData, err := piRequest(ctx, p, "init-state", map[string]any{"type": "get_state"})
	if err != nil {
		return err
	}
	nativeSessionID := firstNonEmpty(str(stateData["sessionFile"]), str(stateData["sessionId"]), req.ResumeID)
	emit("session.started", map[string]any{
		"resumeId":       nativeSessionID,
		"nativeThreadId": nativeSessionID,
	})

	stateModel := obj(stateData["model"])
	currentProvider := str(stateModel["provider"])
	currentModelID := str(stateModel["id"])
	currentModelSlug := ""
	if currentProvider != "" && currentModelID != "" {
		currentModelSlug = currentProvider + "/" + currentModelID
	}
	contextWindow, _ := asInt(stateModel["contextWindow"])
	currentThinking := str(stateData["thinkingLevel"])

	if target := modelID(req.Model); target != "" && target != currentModelSlug {
		var reported []any
		if strings.Count(target, "/") > 1 {
			if modelsData, listErr := piRequest(ctx, p, "init-models", map[string]any{"type": "get_available_models"}); listErr == nil {
				reported, _ = modelsData["models"].([]any)
			}
		}
		prov, mid, ok := resolvePiModelSlug(target, reported)
		if !ok {
			if modelsData, listErr := piRequest(ctx, p, "init-models", map[string]any{"type": "get_available_models"}); listErr == nil {
				reported, _ = modelsData["models"].([]any)
				prov, mid, ok = resolvePiModelSlug(target, reported)
			}
		}
		if !ok {
			return fmt.Errorf("Pi model %q must use provider/model format", target)
		}
		selectedData, setErr := piRequest(ctx, p, "init-set-model", map[string]any{
			"type":     "set_model",
			"provider": prov,
			"modelId":  mid,
		})
		if setErr != nil {
			return setErr
		}
		if cw, ok := asInt(selectedData["contextWindow"]); ok && cw > 0 {
			contextWindow = cw
		} else if cw, ok := asInt(obj(selectedData["model"])["contextWindow"]); ok && cw > 0 {
			contextWindow = cw
		}
		currentThinking = ""
	}

	thinking := firstNonEmpty(str(req.Options["thinking"]), str(req.Options["reasoningEffort"]), str(req.Options["effort"]))
	if thinking != "" && isPiThinkingLevel(thinking) && thinking != currentThinking {
		if _, setErr := piRequest(ctx, p, "init-set-thinking", map[string]any{
			"type":  "set_thinking_level",
			"level": thinking,
		}); setErr != nil {
			return setErr
		}
	}

	turnID := req.RunID
	if turnID == "" {
		turnID = "turn-1"
	}
	emit("turn.started", map[string]any{
		"nativeTurnId":   turnID,
		"nativeThreadId": nativeSessionID,
	})

	promptID := "t3-prompt-" + uuid.NewString()
	rawPrompt := str(input["message"])
	customInstructions, isManualCompact := parsePiCompactCommand(req.Prompt)
	promptMayBeCommandOnly := isManualCompact || strings.HasPrefix(strings.TrimSpace(rawPrompt), "/")
	if isManualCompact {
		cmd := map[string]any{"id": promptID, "type": "compact"}
		if customInstructions != "" {
			cmd["customInstructions"] = customInstructions
		}
		if err = p.write(cmd); err != nil {
			return err
		}
	} else {
		cmd := map[string]any{
			"id":                promptID,
			"type":              "prompt",
			"message":           rawPrompt,
			"streamingBehavior": "steer",
		}
		if images, ok := input["images"]; ok {
			cmd["images"] = images
		}
		if err = p.write(cmd); err != nil {
			return err
		}
	}

	steering := &run.steering
	pendingUI := map[string]piPendingUI{}
	sessionApprovals := map[string]bool{}
	openStreams := map[int]string{}
	streamedAnyText := false
	msgOrdinal := 0
	sawActivity := false
	isCompacting := false
	settled := false
	nativeAborted := false
	var turnErr error
	var lastUsageKey string
	var lastUsageAt time.Time
	emitUsage := func(raw any, force bool) {
		payload, key, ok := piUsageEvent(raw, contextWindow)
		if !ok || key == lastUsageKey {
			return
		}
		if !force && !lastUsageAt.IsZero() && time.Since(lastUsageAt) < time.Second {
			return
		}
		lastUsageKey = key
		lastUsageAt = time.Now()
		emit("usage", payload)
	}
	settleProbeSeq := 0
	settleProbeID := ""
	var settleTimer *time.Timer
	var settleTimerCh <-chan time.Time

	stopSettleTimer := func() {
		if settleTimer != nil {
			if !settleTimer.Stop() {
				select {
				case <-settleTimer.C:
				default:
				}
			}
			settleTimer = nil
			settleTimerCh = nil
		}
	}
	defer stopSettleTimer()

	armSettleTimer := func() {
		stopSettleTimer()
		settleTimer = time.NewTimer(piSettleGrace)
		settleTimerCh = settleTimer.C
	}

	sendSettleProbe := func() error {
		if settleProbeID != "" || isCompacting || settled {
			return nil
		}
		settleProbeSeq++
		settleProbeID = fmt.Sprintf("t3-settle-%d", settleProbeSeq)
		return p.write(map[string]any{"id": settleProbeID, "type": "get_state"})
	}

	closeOpenStreams := func(finalText string) {
		if len(openStreams) == 0 {
			if !streamedAnyText && finalText != "" {
				msgOrdinal++
				mid := fmt.Sprintf("%s-msg-%d", turnID, msgOrdinal)
				emit("text.delta", map[string]any{"messageId": mid, "delta": finalText})
				emit("text.completed", map[string]any{"messageId": mid, "text": finalText})
				streamedAnyText = true
			}
			return
		}
		for idx, mid := range openStreams {
			payload := map[string]any{"messageId": mid}
			if len(openStreams) == 1 && finalText != "" {
				payload["text"] = finalText
			}
			emit("text.completed", payload)
			delete(openStreams, idx)
		}
	}

	finalizeTurn := func() error {
		closeOpenStreams("")
		settleTools(tools, nil, emit)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if nativeAborted {
			return context.Canceled
		}
		if turnErr != nil {
			return turnErr
		}
		emit("turn.completed", map[string]any{
			"nativeTurnId":   turnID,
			"nativeThreadId": nativeSessionID,
		})
		return nil
	}

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-steering.cancelled:
			steering.pruneCancelled()
		case r := <-steering.inbox():
			var payload map[string]any
			if unmarshalErr := json.Unmarshal(r.input, &payload); unmarshalErr != nil {
				r.submitted <- unmarshalErr
				continue
			}
			frame := map[string]any{
				"id":      r.id,
				"type":    "steer",
				"message": str(payload["message"]),
			}
			if images, ok := payload["images"]; ok {
				frame["images"] = images
			}
			steering.send(p, r, frame)
		case writeErr := <-steering.written:
			steering.wrote(writeErr)
		case reply := <-run.responses:
			pending, ok := pendingUI[reply.id]
			if !ok {
				continue
			}
			delete(pendingUI, reply.id)
			resp := map[string]any{"type": "extension_ui_response", "id": pending.nativeID}
			if pending.method == "confirm" {
				decision := str(reply.result["decision"])
				switch decision {
				case "cancel":
					resp["cancelled"] = true
				case "accept", "acceptForSession", "acceptAlways":
					if decision == "acceptForSession" || decision == "acceptAlways" {
						sessionApprovals[pending.approvalKey] = true
					}
					resp["confirmed"] = true
				default:
					resp["confirmed"] = false
				}
			} else {
				answers := obj(reply.result["answers"])
				if val, hasVal := piExtractAnswerText(answers, pending.questionID); hasVal && val != "" {
					resp["value"] = val
				} else {
					resp["cancelled"] = true
				}
			}
			if err = p.write(resp); err != nil {
				return err
			}
		case <-settleTimerCh:
			settleTimer = nil
			settleTimerCh = nil
			if err = sendSettleProbe(); err != nil {
				return err
			}
		case frame, ok := <-p.frames:
			if !ok {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return p.exitError(ctx)
			}
			if frame.err != nil {
				return fmt.Errorf("invalid Pi RPC JSON stream: %w", frame.err)
			}
			msg := frame.data
			switch str(msg["type"]) {
			case "response":
				id := str(msg["id"])
				if _, isSteer := steering.pending[id]; isSteer {
					if msg["success"] == false {
						detail := firstNonEmpty(str(msg["error"]), "Pi rejected steer")
						steering.finish(id, errors.New(detail))
					} else {
						steering.finish(id, nil)
					}
					continue
				}
				if id == settleProbeID {
					settleProbeID = ""
					data := obj(msg["data"])
					if data["isStreaming"] != true && data["isCompacting"] != true {
						return finalizeTurn()
					}
					continue
				}
				if id == promptID {
					command := str(msg["command"])
					if msg["success"] == false {
						detail := firstNonEmpty(str(msg["error"]), "Pi rejected prompt")
						if turnErr == nil {
							turnErr = errors.New(detail)
						}
						if !sawActivity && !isCompacting {
							return turnErr
						}
						continue
					}
					if command == "compact" && !isCompacting {
						return finalizeTurn()
					}
					if command == "prompt" && promptMayBeCommandOnly && !sawActivity {
						if err = sendSettleProbe(); err != nil {
							return err
						}
					}
				}
			case "agent_start":
				sawActivity = true
				stopSettleTimer()
			case "message_start":
				if str(obj(msg["message"])["role"]) == "assistant" {
					sawActivity = true
					msgOrdinal++
					streamedAnyText = false
					clear(openStreams)
				}
			case "message_update":
				sawActivity = true
				stopSettleTimer()
				emitUsage(msg["usage"], false)
				deltaEv := obj(msg["assistantMessageEvent"])
				deltaType := str(deltaEv["type"])
				contentIdx, _ := asInt(deltaEv["contentIndex"])
				switch deltaType {
				case "text_start":
					if msgOrdinal == 0 {
						msgOrdinal = 1
					}
					openStreams[contentIdx] = fmt.Sprintf("%s-msg-%d-%d", turnID, msgOrdinal, contentIdx)
				case "text_delta":
					mid := openStreams[contentIdx]
					if mid == "" {
						if msgOrdinal == 0 {
							msgOrdinal = 1
						}
						mid = fmt.Sprintf("%s-msg-%d-%d", turnID, msgOrdinal, contentIdx)
						openStreams[contentIdx] = mid
					}
					if delta := str(deltaEv["delta"]); delta != "" {
						streamedAnyText = true
						emit("text.delta", map[string]any{"messageId": mid, "delta": delta})
					}
				case "text_end":
					mid := openStreams[contentIdx]
					if mid == "" {
						if msgOrdinal == 0 {
							msgOrdinal = 1
						}
						mid = fmt.Sprintf("%s-msg-%d-%d", turnID, msgOrdinal, contentIdx)
					}
					payload := map[string]any{"messageId": mid}
					if content := str(deltaEv["content"]); content != "" {
						payload["text"] = content
						streamedAnyText = true
					}
					emit("text.completed", payload)
					delete(openStreams, contentIdx)
				case "thinking_delta":
					if delta := str(deltaEv["delta"]); delta != "" {
						emit("reasoning.delta", map[string]any{"delta": delta})
					}
				}
			case "message_end":
				message := obj(msg["message"])
				if str(message["role"]) != "assistant" {
					continue
				}
				finalText := piContentText(message["content"])
				closeOpenStreams(finalText)
				emitUsage(message["usage"], true)
				switch str(message["stopReason"]) {
				case "error":
					if turnErr == nil {
						turnErr = errors.New(firstNonEmpty(str(message["errorMessage"]), "Pi reported a model error."))
					}
				case "aborted":
					nativeAborted = true
				}
			case "tool_execution_start":
				sawActivity = true
				stopSettleTimer()
				toolCallID := str(msg["toolCallId"])
				if toolCallID == "" {
					continue
				}
				toolName := str(msg["toolName"])
				toolArgs := obj(msg["args"])
				item := map[string]any{
					"itemId":   toolCallID,
					"toolName": toolName,
					"input":    toolArgs,
				}
				if toolName == "bash" || toolName == "powershell" {
					item["type"] = "commandExecution"
					item["command"] = str(toolArgs["command"])
				}
				tools[toolCallID] = item
				toolOutputLen[toolCallID] = 0
				emit("tool.started", item)
			case "tool_execution_update":
				toolCallID := str(msg["toolCallId"])
				if toolCallID == "" {
					continue
				}
				fullText := piContentText(obj(msg["partialResult"])["content"])
				prev := toolOutputLen[toolCallID]
				if len(fullText) > prev {
					emit("tool.delta", map[string]any{
						"itemId": toolCallID,
						"delta":  fullText[prev:],
					})
					toolOutputLen[toolCallID] = len(fullText)
				}
			case "tool_execution_end":
				toolCallID := str(msg["toolCallId"])
				if toolCallID == "" {
					continue
				}
				toolName := str(msg["toolName"])
				if toolName == "" {
					toolName = str(tools[toolCallID]["toolName"])
				}
				result := obj(msg["result"])
				outputText := piContentText(result["content"])
				isError := msg["isError"] == true
				status := "completed"
				if isError {
					status = "failed"
				}
				payload := map[string]any{
					"itemId":   toolCallID,
					"toolName": toolName,
					"status":   status,
				}
				if toolName == "bash" || toolName == "powershell" {
					exitCode := 0
					if isError {
						exitCode = 1
					}
					if code, ok := asInt(obj(result["structuredContent"])["exit_code"]); ok {
						exitCode = code
					} else if code, ok := asInt(obj(result["details"])["exitCode"]); ok {
						exitCode = code
					}
					payload["type"] = "commandExecution"
					payload["command"] = str(tools[toolCallID]["command"])
					payload["aggregatedOutput"] = outputText
					payload["exitCode"] = exitCode
				} else {
					resCopy := cloneMap(result)
					if isError {
						resCopy["isError"] = true
					}
					payload["result"] = resCopy
					if outputText != "" {
						payload["output"] = outputText
					}
				}
				emit("tool.completed", payload)
				delete(tools, toolCallID)
				delete(toolOutputLen, toolCallID)
			case "compaction_start":
				isCompacting = true
				stopSettleTimer()
				emit("system_notice", map[string]any{"title": "Compacting context...", "message": "Compacting context..."})
			case "compaction_end":
				isCompacting = false
				notice := "Context compacted"
				if msg["aborted"] == true {
					notice = "Context compaction stopped"
				} else if msg["result"] == nil {
					notice = firstNonEmpty(str(msg["errorMessage"]), "Context compaction failed")
				}
				emit("system_notice", map[string]any{"title": notice, "message": notice})
				if settled || isManualCompact {
					if err = sendSettleProbe(); err != nil {
						return err
					}
				}
			case "auto_retry_start":
				attempt, _ := asInt(msg["attempt"])
				maxAttempts, _ := asInt(msg["maxAttempts"])
				detail := firstNonEmpty(str(msg["errorMessage"]), "Pi provider request failed; retrying.")
				if attempt > 0 && maxAttempts > 0 {
					detail = fmt.Sprintf("Retrying (%d/%d): %s", attempt, maxAttempts, detail)
				}
				emit("system_notice", map[string]any{"title": "Retrying request", "message": detail})
			case "auto_retry_end":
				if msg["success"] == true {
					turnErr = nil
				} else {
					turnErr = errors.New(firstNonEmpty(str(msg["finalError"]), "Pi auto-retry failed."))
				}
			case "extension_ui_request":
				uiMethod := str(msg["method"])
				nativeID := str(msg["id"])
				switch uiMethod {
				case "notify":
					if text := str(msg["message"]); text != "" {
						emit("system_notice", map[string]any{"title": text, "message": text})
					}
				case "confirm":
					if nativeID == "" {
						continue
					}
					title := firstNonEmpty(str(msg["title"]), "Permission request")
					message := firstNonEmpty(str(msg["message"]), title)
					approvalKey := fmt.Sprintf("%d:%s%s", len(title), title, str(msg["message"]))
					if sessionApprovals[approvalKey] {
						if err = p.write(map[string]any{
							"type":      "extension_ui_response",
							"id":        nativeID,
							"confirmed": true,
						}); err != nil {
							return err
						}
						continue
					}
					pendingUI[nativeID] = piPendingUI{
						nativeID:    nativeID,
						method:      "confirm",
						approvalKey: approvalKey,
					}
					emit("approval.requested", map[string]any{
						"requestId": nativeID,
						"method":    piApprovalMethod(title),
						"reason":    message,
						"title":     title,
					})
				case "select", "input", "editor":
					if nativeID == "" {
						continue
					}
					title := firstNonEmpty(str(msg["title"]), uiMethod)
					questionText := firstNonEmpty(str(msg["message"]), title)
					q := map[string]any{
						"id":                nativeID,
						"header":            title,
						"question":          questionText,
						"allowCustomAnswer": uiMethod != "select",
					}
					if uiMethod == "select" {
						opts := []any{}
						if rawOpts, ok := msg["options"].([]any); ok {
							for _, rawOpt := range rawOpts {
								switch v := rawOpt.(type) {
								case string:
									opts = append(opts, map[string]any{"id": v, "label": v})
								case map[string]any:
									label := firstNonEmpty(str(v["label"]), str(v["value"]), str(v["id"]))
									id := firstNonEmpty(str(v["value"]), str(v["id"]), label)
									if label != "" {
										opt := map[string]any{"id": id, "label": label}
										if desc := str(v["description"]); desc != "" {
											opt["description"] = desc
										}
										opts = append(opts, opt)
									}
								}
							}
						}
						q["options"] = opts
					}
					pendingUI[nativeID] = piPendingUI{
						nativeID:   nativeID,
						method:     uiMethod,
						questionID: nativeID,
					}
					emit("question.requested", map[string]any{
						"requestId": nativeID,
						"title":     title,
						"questions": []any{q},
					})
				}
			case "extension_error":
				detail := firstNonEmpty(str(msg["error"]), str(msg["message"]), "Pi extension error")
				emit("system_notice", map[string]any{"title": "Pi extension error", "message": detail})
			case "agent_settled":
				settled = true
				stopSettleTimer()
				if msg["aborted"] == true {
					nativeAborted = true
				}
				if !isCompacting {
					return finalizeTurn()
				}
			case "agent_end":
				if msg["willRetry"] != true && !settled {
					armSettleTimer()
				}
			}
		}
	}
}
