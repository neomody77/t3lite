package plugins

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	defaultAuditMaxBytes   int64 = 10 << 20 // 10 MiB
	maxAuditBackups              = 3
	maxAuditParamsBytes          = 2048
	maxAuditResultBytes          = 1024
	maxAuditErrorBytes           = 1024
	maxAuditStringBytes          = 512
	maxAuditSliceItems           = 20
	maxAuditMapKeys              = 30
	defaultAuditQueryLimit       = 100
	maxAuditQueryLimit           = 500
)

var sensitiveKeySubstrings = []string{
	"token",
	"secret",
	"password",
	"passwd",
	"apikey",
	"api_key",
	"authorization",
	"cookie",
	"credential",
	"private_key",
	"privatekey",
}

type AuditActor struct {
	Type     string `json:"type"`
	ID       string `json:"id,omitempty"`
	Label    string `json:"label,omitempty"`
	ClientIP string `json:"clientIp,omitempty"`
}

type auditActorContextKey struct{}

func WithAuditActor(ctx context.Context, actor AuditActor) context.Context {
	return context.WithValue(ctx, auditActorContextKey{}, actor)
}

func AuditActorFromContext(ctx context.Context) (AuditActor, bool) {
	if ctx == nil {
		return AuditActor{}, false
	}
	actor, ok := ctx.Value(auditActorContextKey{}).(AuditActor)
	if !ok || strings.TrimSpace(actor.Type) == "" {
		return AuditActor{}, false
	}
	return actor, true
}

type AuditRecord struct {
	ID                 string `json:"id"`
	Timestamp          string `json:"timestamp"`
	PluginID           string `json:"pluginId"`
	PluginName         string `json:"pluginName,omitempty"`
	Channel            string `json:"channel"`
	Action             string `json:"action"`
	Status             string `json:"status"`
	DurationMs         int64  `json:"durationMs"`
	ActorType          string `json:"actorType"`
	ActorID            string `json:"actorId,omitempty"`
	ActorLabel         string `json:"actorLabel,omitempty"`
	ClientIP           string `json:"clientIp,omitempty"`
	ThreadID           string `json:"threadId,omitempty"`
	RunID              string `json:"runId,omitempty"`
	ProviderInstanceID string `json:"providerInstanceId,omitempty"`
	Model              string `json:"model,omitempty"`
	MCPServerName      string `json:"mcpServerName,omitempty"`
	ParamsSummary      any    `json:"paramsSummary,omitempty"`
	ResultSummary      any    `json:"resultSummary,omitempty"`
	Error              string `json:"error,omitempty"`
}

type AuditQuery struct {
	PluginID string
	Channel  string
	Status   string
	Query    string
	Limit    int
}

type AuditQueryResult struct {
	Records      []AuditRecord `json:"records"`
	LogFilePath  string        `json:"logFilePath"`
	TotalMatched int           `json:"totalMatched"`
}

type AuditLog struct {
	mu       sync.Mutex
	path     string
	maxBytes int64
}

func NewAuditLog(baseDir string) *AuditLog {
	return &AuditLog{
		path:     filepath.Join(baseDir, "userdata", "logs", "plugin-audit.jsonl"),
		maxBytes: defaultAuditMaxBytes,
	}
}

func (a *AuditLog) Path() string {
	if a == nil {
		return ""
	}
	return a.path
}

func normalizeAuditStatus(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "ok", "succeeded", "success":
		return "ok"
	case "timeout", "timed_out":
		return "timeout"
	case "denied":
		return "denied"
	default:
		return "error"
	}
}

func normalizeAuditActorType(actorType string) string {
	switch strings.ToLower(strings.TrimSpace(actorType)) {
	case "user", "agent", "plugin", "system":
		return strings.ToLower(strings.TrimSpace(actorType))
	default:
		return "system"
	}
}

func generateAuditID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("aud-%d", time.Now().UnixNano())
	}
	return "aud-" + hex.EncodeToString(b)
}

func truncateString(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	const suffix = "...[truncated]"
	if maxBytes <= len(suffix) {
		return s[:maxBytes]
	}
	cut := maxBytes - len(suffix)
	// Avoid splitting a multi-byte UTF-8 sequence.
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	return s[:cut] + suffix
}

func isSensitiveAuditKey(key string) bool {
	lower := strings.ToLower(strings.TrimSpace(key))
	if lower == "" {
		return false
	}
	for _, needle := range sensitiveKeySubstrings {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

func sanitizeAuditNode(v any, depth int) any {
	if v == nil || depth > 6 {
		if depth > 6 {
			return "[depth-limit]"
		}
		return nil
	}
	switch val := v.(type) {
	case bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
		return val
	case json.Number:
		return val
	case string:
		return truncateString(val, maxAuditStringBytes)
	case json.RawMessage:
		if len(val) == 0 {
			return nil
		}
		var parsed any
		if err := json.Unmarshal(val, &parsed); err == nil {
			return sanitizeAuditNode(parsed, depth+1)
		}
		return truncateString(string(val), maxAuditStringBytes)
	case map[string]any:
		keys := make([]string, 0, len(val))
		for k := range val {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out := make(map[string]any, min(len(keys), maxAuditMapKeys+1))
		limit := min(len(keys), maxAuditMapKeys)
		for _, k := range keys[:limit] {
			if isSensitiveAuditKey(k) {
				out[k] = "[REDACTED]"
				continue
			}
			out[k] = sanitizeAuditNode(val[k], depth+1)
		}
		if len(keys) > maxAuditMapKeys {
			out["_truncatedKeys"] = len(keys) - maxAuditMapKeys
		}
		return out
	case []any:
		limit := min(len(val), maxAuditSliceItems)
		out := make([]any, 0, limit+1)
		for _, item := range val[:limit] {
			out = append(out, sanitizeAuditNode(item, depth+1))
		}
		if len(val) > maxAuditSliceItems {
			out = append(out, fmt.Sprintf("...[%d more items]", len(val)-maxAuditSliceItems))
		}
		return out
	default:
		// Normalize arbitrary structs/typed slices through JSON round-trip.
		raw, err := json.Marshal(val)
		if err != nil {
			return truncateString(fmt.Sprint(val), maxAuditStringBytes)
		}
		var parsed any
		if err := json.Unmarshal(raw, &parsed); err != nil {
			return truncateString(string(raw), maxAuditStringBytes)
		}
		return sanitizeAuditNode(parsed, depth+1)
	}
}

func sanitizeAuditValue(v any, maxJSONBytes int) any {
	if v == nil {
		return nil
	}
	sanitized := sanitizeAuditNode(v, 0)
	if maxJSONBytes <= 0 {
		return sanitized
	}
	raw, err := json.Marshal(sanitized)
	if err != nil {
		return truncateString(fmt.Sprint(sanitized), maxAuditStringBytes)
	}
	if len(raw) <= maxJSONBytes {
		return sanitized
	}
	previewLen := min(len(raw), 512)
	for previewLen > 0 && (raw[previewLen-1]&0xC0) == 0x80 && previewLen < len(raw) {
		previewLen--
	}
	return map[string]any{
		"_truncated": true,
		"bytes":      len(raw),
		"preview":    string(raw[:previewLen]),
	}
}

func finalizeAuditRecord(rec AuditRecord) AuditRecord {
	if strings.TrimSpace(rec.ID) == "" {
		rec.ID = generateAuditID()
	}
	if strings.TrimSpace(rec.Timestamp) == "" {
		rec.Timestamp = time.Now().UTC().Format(time.RFC3339Nano)
	}
	rec.PluginID = strings.TrimSpace(rec.PluginID)
	rec.PluginName = strings.TrimSpace(rec.PluginName)
	rec.Channel = strings.ToLower(strings.TrimSpace(rec.Channel))
	if rec.Channel == "" {
		rec.Channel = "plugin"
	}
	rec.Action = truncateString(strings.TrimSpace(rec.Action), 256)
	rec.Status = normalizeAuditStatus(rec.Status)
	if rec.DurationMs < 0 {
		rec.DurationMs = 0
	}
	rec.ActorType = normalizeAuditActorType(rec.ActorType)
	rec.ActorID = truncateString(strings.TrimSpace(rec.ActorID), 128)
	rec.ActorLabel = truncateString(strings.TrimSpace(rec.ActorLabel), 192)
	rec.ClientIP = truncateString(strings.TrimSpace(rec.ClientIP), 64)
	rec.ThreadID = strings.TrimSpace(rec.ThreadID)
	rec.RunID = strings.TrimSpace(rec.RunID)
	rec.ProviderInstanceID = strings.TrimSpace(rec.ProviderInstanceID)
	rec.Model = strings.TrimSpace(rec.Model)
	rec.MCPServerName = strings.TrimSpace(rec.MCPServerName)
	rec.ParamsSummary = sanitizeAuditValue(rec.ParamsSummary, maxAuditParamsBytes)
	rec.ResultSummary = sanitizeAuditValue(rec.ResultSummary, maxAuditResultBytes)
	rec.Error = truncateString(strings.TrimSpace(rec.Error), maxAuditErrorBytes)
	return rec
}

func (a *AuditLog) rotateLocked() {
	if a.maxBytes <= 0 {
		return
	}
	info, err := os.Stat(a.path)
	if err != nil || info.Size() < a.maxBytes {
		return
	}
	for i := maxAuditBackups; i >= 1; i-- {
		dst := fmt.Sprintf("%s.%d", a.path, i)
		if i == 1 {
			_ = os.Rename(a.path, dst)
			continue
		}
		src := fmt.Sprintf("%s.%d", a.path, i-1)
		if _, err := os.Stat(src); err == nil {
			_ = os.Rename(src, dst)
		}
	}
}

func appendAuditJSONL(path string, line []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(line)
	return err
}

func (a *AuditLog) Append(rec AuditRecord) AuditRecord {
	final := finalizeAuditRecord(rec)
	if a == nil || a.path == "" {
		return final
	}
	encoded, err := json.Marshal(final)
	if err != nil {
		return final
	}
	encoded = append(encoded, '\n')
	a.mu.Lock()
	defer a.mu.Unlock()
	a.rotateLocked()
	_ = appendAuditJSONL(a.path, encoded)
	return final
}

func AppendAuditFallbackFile(path string, rec AuditRecord) {
	if strings.TrimSpace(path) == "" {
		return
	}
	final := finalizeAuditRecord(rec)
	encoded, err := json.Marshal(final)
	if err != nil {
		return
	}
	encoded = append(encoded, '\n')
	_ = appendAuditJSONL(path, encoded)
}

func readAuditFileNewestFirst(path string) []AuditRecord {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var parsed []AuditRecord
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 32<<10), 1<<20)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var rec AuditRecord
		if json.Unmarshal([]byte(line), &rec) == nil && rec.Action != "" {
			parsed = append(parsed, rec)
		}
	}
	for i, j := 0, len(parsed)-1; i < j; i, j = i+1, j-1 {
		parsed[i], parsed[j] = parsed[j], parsed[i]
	}
	return parsed
}

func matchesAuditFilter(rec AuditRecord, pluginID, channel, status, needle string) bool {
	if pluginID != "" && rec.PluginID != pluginID {
		return false
	}
	if channel != "" && !strings.EqualFold(rec.Channel, channel) {
		return false
	}
	if status != "" && !strings.EqualFold(rec.Status, status) {
		return false
	}
	if needle == "" {
		return true
	}
	if strings.Contains(strings.ToLower(rec.PluginID), needle) ||
		strings.Contains(strings.ToLower(rec.PluginName), needle) ||
		strings.Contains(strings.ToLower(rec.Action), needle) ||
		strings.Contains(strings.ToLower(rec.ActorID), needle) ||
		strings.Contains(strings.ToLower(rec.ActorLabel), needle) ||
		strings.Contains(strings.ToLower(rec.ThreadID), needle) ||
		strings.Contains(strings.ToLower(rec.Error), needle) {
		return true
	}
	if rec.ParamsSummary != nil {
		if raw, err := json.Marshal(rec.ParamsSummary); err == nil {
			if strings.Contains(strings.ToLower(string(raw)), needle) {
				return true
			}
		}
	}
	return false
}

func (a *AuditLog) Query(q AuditQuery) AuditQueryResult {
	limit := q.Limit
	if limit <= 0 {
		limit = defaultAuditQueryLimit
	}
	if limit > maxAuditQueryLimit {
		limit = maxAuditQueryLimit
	}
	res := AuditQueryResult{
		Records:     []AuditRecord{},
		LogFilePath: a.Path(),
	}
	if a == nil || a.path == "" {
		return res
	}
	pluginID := strings.TrimSpace(q.PluginID)
	channel := strings.TrimSpace(q.Channel)
	status := strings.TrimSpace(q.Status)
	needle := strings.ToLower(strings.TrimSpace(q.Query))

	a.mu.Lock()
	paths := []string{a.path}
	backup1 := fmt.Sprintf("%s.1", a.path)
	if _, err := os.Stat(backup1); err == nil {
		paths = append(paths, backup1)
	}
	var matched []AuditRecord
	for idx, path := range paths {
		if idx > 0 && len(matched) >= limit {
			break
		}
		records := readAuditFileNewestFirst(path)
		for _, rec := range records {
			if !matchesAuditFilter(rec, pluginID, channel, status, needle) {
				continue
			}
			res.TotalMatched++
			if len(matched) < limit {
				matched = append(matched, rec)
			}
		}
	}
	a.mu.Unlock()
	if matched != nil {
		res.Records = matched
	}
	return res
}
