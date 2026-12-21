package provider

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"
)

type NativeProject struct {
	ID, Path, Title string
	Worktrees       []string
	Imported        []map[string]any
}
type NativeMessage struct {
	Role      string `json:"role"`
	Text      string `json:"text"`
	CreatedAt string `json:"createdAt"`
}

// ImportNative must atomically persist the app thread, native resume binding,
// messages and source fingerprint without replacing existing app activity.
type NativeHistory struct {
	ThreadID            string          `json:"threadId"`
	Provider            string          `json:"provider"`
	ProviderInstanceID  string          `json:"providerInstanceId"`
	SessionID           string          `json:"sessionId"`
	Cwd                 string          `json:"cwd"`
	Title               string          `json:"title"`
	Model               string          `json:"model"`
	CreatedAt           string          `json:"createdAt"`
	UpdatedAt           string          `json:"updatedAt"`
	Messages            []NativeMessage `json:"messages"`
	OmittedMessageCount int             `json:"omittedMessageCount"`
	Source              map[string]any  `json:"source"`
}

func NativeThreadID(projectID, instanceID, sessionID string) string {
	digest := sha256.Sum256([]byte(projectID + "\x00" + instanceID + "\x00" + sessionID))
	return "native-import:" + hex.EncodeToString(digest[:])
}

func (m *Manager) nativeHomes(ctx context.Context) (map[string]instanceConfig, error) {
	instances, err := m.controlInstances(ctx)
	if err != nil {
		return nil, nativeFailure("read-settings")
	}
	out := map[string]instanceConfig{}
	explicit := m.controlConfig().NativeHomes
	for id, value := range instances {
		instance := obj(value)
		cfg, err := m.resolve(id, instance)
		if err != nil {
			return nil, nativeFailure("read-settings")
		}
		if !cfg.enabled || !supportsNativeHistory(cfg.driver) {
			continue
		}
		if explicit != nil {
			home, ok := explicit[id]
			if !ok {
				continue
			}
			cfg.home = m.path(home)
		} else if cfg.home == "" {
			name := "CODEX_HOME"
			fallback := ".codex"
			if cfg.driver == "claudeAgent" {
				name = "CLAUDE_CONFIG_DIR"
				fallback = ".claude"
			} else if cfg.driver == "pi" {
				name = "PI_CODING_AGENT_DIR"
				fallback = filepath.Join(".pi", "agent")
			}
			for _, entry := range cfg.env {
				key, value, _ := strings.Cut(entry, "=")
				if key == name && value != "" {
					cfg.home = m.path(value)
				}
			}
			if cfg.home == "" {
				home, _ := os.UserHomeDir()
				cfg.home = filepath.Join(home, fallback)
			}
		}
		out[id] = cfg
	}
	return out, nil
}
func normalizeNativePath(path string) string {
	if path == "" {
		return ""
	}
	path = filepath.Clean(path)
	if absolute, err := filepath.Abs(path); err == nil {
		path = absolute
	}
	if canonical, err := filepath.EvalSymlinks(path); err == nil {
		return canonical
	}
	return path
}
func (m *Manager) readNative(ctx context.Context) ([]NativeHistory, bool, error) {
	homes, err := m.nativeHomes(ctx)
	if err != nil {
		return nil, false, err
	}
	limit := m.controlConfig().MaxNativeFiles
	if limit <= 0 {
		limit = 2500
	}
	maxBytes := m.controlConfig().MaxNativeBytes
	if maxBytes <= 0 {
		maxBytes = 32 << 20
	}
	totalBudget := int64(128 << 20)
	truncated := false
	count := 0
	var histories []NativeHistory
	ids := make([]string, 0, len(homes))
	for id := range homes {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		cfg := homes[id]
		roots := []string{filepath.Join(cfg.home, "projects")}
		if cfg.driver == "codex" {
			roots = []string{filepath.Join(cfg.home, "sessions"), filepath.Join(cfg.home, "archived_sessions")}
		} else if cfg.driver == "pi" {
			roots = []string{filepath.Join(cfg.home, "sessions")}
		}
		for _, root := range roots {
			err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if walkErr != nil {
					if os.IsNotExist(walkErr) {
						return nil
					}
					return walkErr
				}
				if entry.Type()&os.ModeSymlink != 0 {
					return nil
				}
				if entry.IsDir() {
					if entry.Name() == "subagents" {
						return filepath.SkipDir
					}
					return nil
				}
				if strings.HasSuffix(path, ".jsonl.zst") {
					truncated = true
					return nil
				}
				if !strings.HasSuffix(path, ".jsonl") {
					return nil
				}
				if count >= limit || totalBudget <= 0 {
					truncated = true
					return fs.SkipAll
				}
				count++
				info, err := entry.Info()
				if err != nil {
					return err
				}
				if !info.Mode().IsRegular() {
					return nil
				}
				if info.Size() > maxBytes || info.Size() > totalBudget {
					truncated = true
					return nil
				}
				totalBudget -= info.Size()
				history, ok, err := parseNativeTranscript(ctx, path, id, cfg.driver, info, maxBytes)
				if err != nil {
					return err
				}
				if ok {
					histories = append(histories, history)
				}
				return nil
			})
			if err != nil {
				return nil, truncated, nativeFailure("read-projects")
			}
		}
	}
	// A rewritten/archived rollout can repeat a native ID. Choose the most recent
	// version in that instance; IDs from separate provider instances never collide.
	unique := map[string]NativeHistory{}
	for _, history := range histories {
		key := history.ProviderInstanceID + "\x00" + history.SessionID
		if old, ok := unique[key]; !ok || history.UpdatedAt > old.UpdatedAt || history.UpdatedAt == old.UpdatedAt && len(history.Messages) > len(old.Messages) {
			unique[key] = history
		}
	}
	histories = histories[:0]
	for _, history := range unique {
		histories = append(histories, history)
	}
	sort.Slice(histories, func(i, j int) bool {
		if histories[i].UpdatedAt != histories[j].UpdatedAt {
			return histories[i].UpdatedAt > histories[j].UpdatedAt
		}
		return histories[i].ThreadID < histories[j].ThreadID
	})
	return histories, truncated, nil
}
func parseNativeTranscript(ctx context.Context, path, id, driver string, info os.FileInfo, maxBytes int64) (NativeHistory, bool, error) {
	history := NativeHistory{Provider: driver, ProviderInstanceID: id, Messages: []NativeMessage{}}
	file, err := os.Open(path)
	if err != nil {
		return history, false, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return history, false, err
	}
	if !os.SameFile(info, opened) || opened.Size() != info.Size() {
		return history, false, nil
	}
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 65536), int(maxBytes)+1)
	lastUserSource := ""
	lastUserText := ""
	hasUser := false
	for scanner.Scan() {
		if err = ctx.Err(); err != nil {
			return history, false, err
		}
		var record map[string]any
		if json.Unmarshal(scanner.Bytes(), &record) != nil {
			continue
		}
		if record["isSidechain"] == true || record["isMeta"] == true || record["isCompactSummary"] == true {
			continue
		}
		kind := str(record["type"])
		payload := obj(record["payload"])
		at := str(record["timestamp"])
		if parsed, e := time.Parse(time.RFC3339Nano, at); e == nil {
			at = parsed.UTC().Format(time.RFC3339Nano)
		} else {
			at = info.ModTime().UTC().Format(time.RFC3339Nano)
		}
		if history.CreatedAt == "" || at < history.CreatedAt {
			history.CreatedAt = at
		}
		if at > history.UpdatedAt {
			history.UpdatedAt = at
		}
		if cwd := str(record["cwd"]); cwd != "" {
			history.Cwd = normalizeNativePath(cwd)
		}
		if title := str(record["customTitle"]); title != "" {
			history.Title = title
		} else if history.Title == "" {
			history.Title = str(record["aiTitle"])
		}
		var role, text string
		switch driver {
		case "codex":
			if kind == "session_meta" {
				source := obj(payload["source"])
				if source["subagent"] != nil || source["subAgent"] != nil {
					return history, false, nil
				}
				history.SessionID = str(payload["id"])
				if history.SessionID == "" {
					history.SessionID = str(payload["session_id"])
				}
				if cwd := str(payload["cwd"]); cwd != "" {
					history.Cwd = normalizeNativePath(cwd)
				}
				if payload["history_base"] != nil {
					return history, false, nil
				}
			}
			if kind == "turn_context" {
				history.Model = str(payload["model"])
			}
			if kind == "event_msg" && payload["type"] == "user_message" {
				role, text = "user", str(payload["message"])
			}
			if kind == "response_item" && payload["type"] == "message" {
				role = str(payload["role"])
				text = nativeContent(payload["content"])
			}
		case "claudeAgent":
			if session := str(record["sessionId"]); session != "" {
				history.SessionID = session
			}
			if kind == "user" || kind == "assistant" {
				message := obj(record["message"])
				role = kind
				text = nativeContent(message["content"])
				if model := str(message["model"]); model != "" {
					history.Model = model
				}
			}
		case "pi":
			if kind == "session" {
				history.SessionID = str(record["id"])
			}
			if kind == "session_info" {
				history.Title = str(record["name"])
			}
			if kind == "message" {
				message := obj(record["message"])
				role = str(message["role"])
				text = nativeContent(message["content"])
				if model := str(message["model"]); model != "" {
					history.Model = model
				}
			}
		}
		if role != "user" && role != "assistant" || strings.TrimSpace(text) == "" {
			continue
		}
		if strings.HasPrefix(strings.TrimSpace(text), "<task-notification") || strings.HasPrefix(strings.TrimSpace(text), "<local-command-") {
			continue
		}
		if role == "user" {
			if driver == "codex" && text == lastUserText && lastUserSource != "" && lastUserSource != kind {
				continue
			}
			lastUserText, lastUserSource = text, kind
			hasUser = true
		} else {
			lastUserText, lastUserSource = "", ""
		}
		if history.Title == "" && role == "user" {
			title := []rune(strings.TrimSpace(text))
			if len(title) > 120 {
				title = title[:120]
			}
			history.Title = string(title)
		}
		if len(history.Messages) >= 2000 {
			history.OmittedMessageCount++
			continue
		}
		history.Messages = append(history.Messages, NativeMessage{Role: role, Text: text, CreatedAt: at})
	}
	if err = scanner.Err(); err != nil {
		return history, false, err
	}
	after, err := file.Stat()
	if err != nil {
		return history, false, err
	}
	if after.Size() != info.Size() || !after.ModTime().Equal(info.ModTime()) {
		return history, false, nil
	}
	if history.SessionID == "" || history.Cwd == "" || !hasUser {
		return history, false, nil
	}
	history.ThreadID = "import:" + id + ":" + history.SessionID
	if history.Title == "" {
		history.Title = history.SessionID
	}
	history.Source = nativeFingerprint(path, id, driver, history.SessionID, info)
	return history, true, nil
}
func nativeContent(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	entries, _ := value.([]any)
	var texts []string
	for _, value := range entries {
		block := obj(value)
		switch str(block["type"]) {
		case "text", "input_text", "output_text":
			if text := str(block["text"]); text != "" {
				texts = append(texts, text)
			}
		}
	}
	return strings.Join(texts, "\n")
}
func nativeFingerprint(path, id, driver, session string, info os.FileInfo) map[string]any {
	source := map[string]any{"provider": driver, "providerInstanceId": id, "providerSessionId": session, "filePath": path, "size": info.Size(), "mtimeMs": float64(info.ModTime().UnixNano()) / 1e6, "device": float64(0), "inode": nil, "birthtimeMs": nil}
	stat := reflect.ValueOf(info.Sys())
	if stat.Kind() == reflect.Pointer {
		stat = stat.Elem()
	}
	if stat.Kind() == reflect.Struct {
		if dev := stat.FieldByName("Dev"); dev.IsValid() {
			if dev.CanUint() {
				source["device"] = float64(dev.Uint())
			} else if dev.CanInt() {
				source["device"] = float64(dev.Int())
			}
		}
		if inode := stat.FieldByName("Ino"); inode.IsValid() && inode.CanUint() {
			source["inode"] = strconv.FormatUint(inode.Uint(), 10)
		}
		if birth := stat.FieldByName("Birthtimespec"); birth.IsValid() {
			seconds, nanos := birth.FieldByName("Sec"), birth.FieldByName("Nsec")
			if seconds.IsValid() && nanos.IsValid() {
				source["birthtimeMs"] = float64(seconds.Int())*1000 + float64(nanos.Int())/1e6
			}
		}
	}
	return source
}
func importedNative(project NativeProject, history NativeHistory) bool {
	for _, source := range project.Imported {
		if source["providerInstanceId"] != history.ProviderInstanceID || source["providerSessionId"] != history.SessionID {
			continue
		}
		same := true
		for _, key := range []string{"filePath", "size", "mtimeMs", "device", "inode", "birthtimeMs"} {
			left, _ := json.Marshal(source[key])
			right, _ := json.Marshal(history.Source[key])
			if string(left) != string(right) {
				same = false
				break
			}
		}
		if same {
			return true
		}
	}
	return false
}
func nativeProjectHasPath(project NativeProject, path string) bool {
	path = normalizeNativePath(path)
	if path == normalizeNativePath(project.Path) {
		return true
	}
	for _, worktree := range project.Worktrees {
		if path == normalizeNativePath(worktree) {
			return true
		}
	}
	return false
}
func (m *Manager) nativeProjects(ctx context.Context) ([]NativeProject, error) {
	if hook := m.controlConfig().NativeProjects; hook != nil {
		projects, err := hook(ctx)
		if err != nil {
			return nil, nativeFailure("read-projects")
		}
		return projects, nil
	}
	return nil, nil
}
func (m *Manager) scanNative(ctx context.Context) (map[string]any, error) {
	histories, truncated, err := m.readNative(ctx)
	if err != nil {
		return nil, err
	}
	projects, err := m.nativeProjects(ctx)
	if err != nil {
		return nil, err
	}
	known := map[string]NativeProject{}
	for _, project := range projects {
		known[normalizeNativePath(project.Path)] = project
		for _, worktree := range project.Worktrees {
			known[normalizeNativePath(worktree)] = project
		}
	}
	candidates := map[string]map[string]any{}
	sources := map[string]map[string]bool{}
	for _, history := range histories {
		path := history.Cwd
		candidate := candidates[path]
		project := known[path]
		if candidate == nil {
			title := filepath.Base(path)
			if project.Title != "" {
				title = project.Title
			}
			candidate = map[string]any{"path": path, "title": title, "sources": []any{}, "threadCount": 0, "lastActiveAt": nil, "alreadyImported": true}
			if project.ID != "" {
				candidate["projectId"] = project.ID
			}
			candidates[path] = candidate
			sources[path] = map[string]bool{}
		}
		candidate["threadCount"] = candidate["threadCount"].(int) + 1
		if candidate["lastActiveAt"] == nil || history.UpdatedAt > str(candidate["lastActiveAt"]) {
			candidate["lastActiveAt"] = history.UpdatedAt
		}
		candidate["alreadyImported"] = candidate["alreadyImported"] == true && importedNative(project, history)
		if !sources[path][history.Provider] {
			candidate["sources"] = append(candidate["sources"].([]any), history.Provider)
			sources[path][history.Provider] = true
		}
	}
	values := make([]any, 0, len(candidates))
	paths := make([]string, 0, len(candidates))
	for path := range candidates {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, path := range paths {
		values = append(values, candidates[path])
	}
	return map[string]any{"candidates": values, "scannedAt": time.Now().UTC().Format(time.RFC3339Nano), "truncated": truncated}, nil
}
func (m *Manager) projectForNative(ctx context.Context, input map[string]any) (NativeProject, error) {
	id := str(input["projectId"])
	hook := m.controlConfig().NativeProject
	if hook == nil {
		return NativeProject{}, &ControlError{map[string]any{"_tag": "AgentSessionImportProjectNotFoundError", "projectId": id}}
	}
	project, err := hook(ctx, id)
	if err != nil || project.ID == "" {
		return NativeProject{}, &ControlError{map[string]any{"_tag": "AgentSessionImportProjectNotFoundError", "projectId": id}}
	}
	project.Path = normalizeNativePath(project.Path)
	if expected := str(input["expectedWorkspaceRoot"]); expected != "" && normalizeNativePath(expected) != project.Path {
		return NativeProject{}, &ControlError{map[string]any{"_tag": "AgentSessionImportProjectChangedError", "projectId": id}}
	}
	return project, nil
}
func (m *Manager) importNative(ctx context.Context, input map[string]any) (map[string]any, error) {
	project, err := m.projectForNative(ctx, input)
	if err != nil {
		return nil, err
	}
	if m.controlConfig().ImportNative == nil {
		return nil, nativeFailure("read-projects")
	}
	histories, _, err := m.readNative(ctx)
	if err != nil {
		return nil, err
	}
	imported, skipped := 0, 0
	for _, history := range histories {
		if !nativeProjectHasPath(project, history.Cwd) || importedNative(project, history) {
			continue
		}
		history.ThreadID = NativeThreadID(project.ID, history.ProviderInstanceID, history.SessionID)
		current, err := m.projectForNative(ctx, map[string]any{"projectId": project.ID, "expectedWorkspaceRoot": project.Path})
		if err != nil {
			return nil, err
		}
		success, err := m.controlConfig().ImportNative(ctx, current, history)
		if err != nil || !success {
			skipped++
		} else {
			imported++
		}
	}
	return map[string]any{"importedCount": imported, "skippedCount": skipped}, nil
}
func nativeListError(reason, message string) error {
	return &ControlError{map[string]any{"_tag": "AcpRegistryOperationError", "reason": reason, "message": message}}
}

// ListNativeSessions has the same result shape as server.listAcpRegistrySessions,
// including importedThreadId and nativeHistoryPending for each listed session.
func (m *Manager) ListNativeSessions(ctx context.Context, input map[string]any) (map[string]any, error) {
	project, err := m.projectForNative(ctx, input)
	if err != nil {
		return nil, nativeListError("project_not_found", "The project is no longer available.")
	}
	histories, truncated, err := m.readNative(ctx)
	if err != nil {
		return nil, nativeListError("probe_failed", "Native session metadata could not be read.")
	}
	id := str(input["instanceId"])
	_, cfg, configErr := m.controlInstance(ctx, id, "listSessions")
	if configErr != nil {
		return nil, nativeListError("instance_not_found", "This provider instance is no longer available.")
	}
	sessions := []any{}
	cursor := str(input["cursor"])
	offset := 0
	if cursor != "" {
		var err error
		offset, err = strconv.Atoi(cursor)
		if err != nil || offset < 0 {
			return nil, nativeListError("probe_failed", "The native session cursor is invalid.")
		}
	}
	matching := []NativeHistory{}
	for _, history := range histories {
		if history.ProviderInstanceID == id && nativeProjectHasPath(project, history.Cwd) {
			matching = append(matching, history)
		}
	}
	if offset > len(matching) {
		offset = len(matching)
	}
	end := offset + 256
	if end > len(matching) {
		end = len(matching)
	}
	for _, history := range matching[offset:end] {
		history.ThreadID = NativeThreadID(project.ID, history.ProviderInstanceID, history.SessionID)
		var importedID any
		for _, source := range project.Imported {
			if source["providerInstanceId"] == history.ProviderInstanceID && source["providerSessionId"] == history.SessionID {
				importedID = history.ThreadID
				if thread := str(source["threadId"]); thread != "" {
					importedID = thread
				}
				break
			}
		}
		sessions = append(sessions, map[string]any{"sessionId": history.SessionID, "cwd": history.Cwd, "additionalDirectories": []any{}, "title": history.Title, "updatedAt": history.UpdatedAt, "importedThreadId": importedID, "nativeHistoryPending": importedID != nil && !importedNative(project, history)})
	}
	var next any
	if end < len(matching) {
		next = strconv.Itoa(end)
	}
	_ = truncated
	return map[string]any{"sessions": sessions, "nextCursor": next, "canLoad": supportsNativeHistory(cfg.driver) && m.controlConfig().ImportNative != nil, "canResume": supportsNativeHistory(cfg.driver), "canDelete": false}, nil
}

func (m *Manager) ImportNativeSession(ctx context.Context, input map[string]any) (map[string]any, error) {
	project, err := m.projectForNative(ctx, input)
	if err != nil {
		return nil, nativeListError("project_not_found", "The project is no longer available.")
	}
	if m.controlConfig().ImportNative == nil {
		return nil, nativeListError("session_import_failed", "The Go host has no native history import hook.")
	}
	histories, _, err := m.readNative(ctx)
	if err != nil {
		return nil, nativeListError("session_import_failed", "Native session metadata could not be read.")
	}
	for _, history := range histories {
		if history.ProviderInstanceID != str(input["instanceId"]) || history.SessionID != str(input["sessionId"]) || !nativeProjectHasPath(project, history.Cwd) {
			continue
		}
		history.ThreadID = NativeThreadID(project.ID, history.ProviderInstanceID, history.SessionID)
		if importedNative(project, history) {
			return map[string]any{"threadId": history.ThreadID, "imported": false}, nil
		}
		if title := str(input["title"]); title != "" {
			history.Title = title
		}
		history.ThreadID = NativeThreadID(project.ID, history.ProviderInstanceID, history.SessionID)
		current, err := m.projectForNative(ctx, map[string]any{"projectId": project.ID, "expectedWorkspaceRoot": project.Path})
		if err != nil {
			return nil, nativeListError("session_import_failed", "The project changed directories; scan again before importing history.")
		}
		imported, err := m.controlConfig().ImportNative(ctx, current, history)
		if err != nil {
			return nil, nativeListError("session_import_failed", "The native session history could not be imported.")
		}
		return map[string]any{"threadId": history.ThreadID, "imported": imported}, nil
	}
	return nil, nativeListError("session_import_failed", "The requested native session was not found in this project and provider instance.")
}
