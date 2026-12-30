package plugins

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	defaultWatchInterval = 2 * time.Second
	maxFingerprintFiles  = 500
	maxFingerprintDepth  = 4
)

var pluginIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

var rpcMethods = []string{
	"plugins.list",
	"plugins.reload",
	"plugins.setEnabled",
	"plugins.updateConfig",
	"plugins.call",
	"plugins.readPage",
	"plugins.audit",
}

func Methods() []string {
	out := make([]string, len(rpcMethods))
	copy(out, rpcMethods)
	return out
}

type pluginRecord struct {
	manifest    Manifest
	dir         string
	fingerprint string
	proc        *pluginProcess
	lastErr     string
	startedAt   time.Time
	crashes     int
	retrying    bool
	stopped     bool
}

type Service struct {
	baseDir            string
	roots              []string
	settings           SettingsStore
	listProjects       func(context.Context) []ProjectRef
	hostEndpoint       string
	hostToken          string
	auditEndpoint      string
	internalSocket     string
	hostTokenForPlugin func(string) string
	mcpProxyBinary     string
	resolveActor       func(context.Context) AuditActor
	watchInterval      time.Duration
	audit              *AuditLog

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu        sync.Mutex
	records   map[string]*pluginRecord
	order     []string
	listeners map[chan struct{}]struct{}
	closed    bool
}

func deriveAuditEndpoint(hostEndpoint string) string {
	trimmed := strings.TrimSpace(hostEndpoint)
	if trimmed == "" {
		return ""
	}
	if strings.HasSuffix(trimmed, "/call") {
		return strings.TrimSuffix(trimmed, "/call") + "/audit"
	}
	return ""
}

func New(cfg Config) (*Service, error) {
	if strings.TrimSpace(cfg.BaseDir) == "" {
		return nil, fmt.Errorf("plugins: baseDir is required")
	}
	baseAbs, err := filepath.Abs(cfg.BaseDir)
	if err != nil {
		return nil, err
	}
	roots := cfg.Roots
	if len(roots) == 0 {
		roots = []string{filepath.Join(baseAbs, "plugins")}
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			roots = append(roots, filepath.Join(home, ".local", "share", "t3lite", "plugins"))
		}
	}
	auditEndpoint := strings.TrimSpace(cfg.AuditEndpoint)
	if auditEndpoint == "" {
		auditEndpoint = deriveAuditEndpoint(cfg.HostEndpoint)
	}
	watchInterval := cfg.WatchInterval
	if watchInterval == 0 {
		watchInterval = defaultWatchInterval
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Service{
		baseDir:            baseAbs,
		roots:              roots,
		settings:           cfg.Settings,
		listProjects:       cfg.ListProjects,
		hostEndpoint:       cfg.HostEndpoint,
		hostToken:          cfg.HostToken,
		auditEndpoint:      auditEndpoint,
		internalSocket:     strings.TrimSpace(cfg.InternalSocket),
		hostTokenForPlugin: cfg.HostTokenForPlugin,
		mcpProxyBinary:     strings.TrimSpace(cfg.MCPProxyBinary),
		resolveActor:       cfg.ResolveActor,
		watchInterval:      watchInterval,
		audit:              NewAuditLog(baseAbs),
		ctx:                ctx,
		cancel:             cancel,
		records:            map[string]*pluginRecord{},
		listeners:          map[chan struct{}]struct{}{},
	}
	s.discover(false, true)
	s.startOnStartupPlugins()
	if s.watchInterval > 0 {
		s.wg.Add(1)
		go s.watchLoop()
	}
	return s, nil
}

func (s *Service) tokenForPlugin(pluginID string) string {
	if s.hostTokenForPlugin != nil {
		if tok := strings.TrimSpace(s.hostTokenForPlugin(pluginID)); tok != "" {
			return tok
		}
	}
	return s.hostToken
}

func (s *Service) actorFromContext(ctx context.Context) AuditActor {
	if actor, ok := AuditActorFromContext(ctx); ok {
		return actor
	}
	if s.resolveActor != nil {
		actor := s.resolveActor(ctx)
		if strings.TrimSpace(actor.Type) != "" {
			return actor
		}
	}
	return AuditActor{Type: "system"}
}

func (s *Service) RecordAudit(rec AuditRecord) AuditRecord {
	if rec.PluginName == "" && rec.PluginID != "" {
		s.mu.Lock()
		if r := s.records[rec.PluginID]; r != nil {
			rec.PluginName = r.manifest.Name
		}
		s.mu.Unlock()
	}
	return s.audit.Append(rec)
}

func (s *Service) QueryAudit(q AuditQuery) AuditQueryResult {
	return s.audit.Query(q)
}

func (s *Service) AuditLogPath() string {
	return s.audit.Path()
}

func (s *Service) watchLoop() {
	defer s.wg.Done()
	ticker := time.NewTicker(s.watchInterval)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
			if changed := s.syncFromDisk(); changed {
				s.startOnStartupPlugins()
				s.notify()
			}
		}
	}
}

func (s *Service) syncFromDisk() bool {
	changed, _ := s.discover(false, false)
	return changed
}

func (s *Service) Subscribe() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	s.mu.Lock()
	s.listeners[ch] = struct{}{}
	s.mu.Unlock()
	return ch, func() {
		s.mu.Lock()
		delete(s.listeners, ch)
		s.mu.Unlock()
	}
}

func (s *Service) notify() {
	s.mu.Lock()
	listeners := make([]chan struct{}, 0, len(s.listeners))
	for ch := range s.listeners {
		listeners = append(listeners, ch)
	}
	s.mu.Unlock()
	for _, ch := range listeners {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (s *Service) Close() {
	s.cancel()
	s.mu.Lock()
	s.closed = true
	procs := make([]*pluginProcess, 0, len(s.records))
	for _, rec := range s.records {
		rec.stopped = true
		if rec.proc != nil {
			procs = append(procs, rec.proc)
			rec.proc = nil
		}
	}
	s.mu.Unlock()
	for _, p := range procs {
		p.close()
	}
	s.wg.Wait()
}

func isOnStartup(m Manifest) bool {
	return m.Runtime != nil && m.Runtime.Kind == "stdio" && len(m.Runtime.Command) > 0 && m.Runtime.Activation == "onStartup"
}

func (s *Service) startOnStartupPlugins() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	var targets []*pluginRecord
	for _, id := range s.order {
		rec := s.records[id]
		if rec == nil || !isOnStartup(rec.manifest) {
			continue
		}
		enabled, _ := s.effectiveState(rec.manifest)
		if !enabled {
			continue
		}
		if rec.proc != nil && rec.proc.isAlive() {
			continue
		}
		rec.stopped = false
		targets = append(targets, rec)
	}
	s.mu.Unlock()

	for _, rec := range targets {
		enabled, cfg := s.effectiveState(rec.manifest)
		if !enabled {
			continue
		}
		s.wg.Add(1)
		go func(r *pluginRecord, c map[string]any) {
			defer s.wg.Done()
			if s.ctx.Err() != nil {
				return
			}
			_, _ = s.ensureProcess(s.ctx, r, c)
			s.notify()
		}(rec, cfg)
	}
}

func (s *Service) handleProcessExit(pluginID string, exited *pluginProcess) {
	var (
		pluginName string
		errText    string
		shouldRetry bool
		delay      time.Duration
		rec        *pluginRecord
	)
	s.mu.Lock()
	rec = s.records[pluginID]
	if rec == nil || rec.proc != exited {
		s.mu.Unlock()
		return
	}
	pluginName = rec.manifest.Name
	errText = exited.exitErrorText()
	rec.proc = nil
	wasExpectedStop := s.closed || rec.stopped
	if !wasExpectedStop {
		rec.lastErr = errText
	}
	if !wasExpectedStop && isOnStartup(rec.manifest) {
		ranFor := time.Since(rec.startedAt)
		if ranFor > 60*time.Second {
			rec.crashes = 0
		} else {
			rec.crashes++
		}
		if rec.crashes <= 5 && !rec.retrying {
			delay = time.Second << (rec.crashes - 1)
			if delay > 16*time.Second {
				delay = 16 * time.Second
			}
			rec.retrying = true
			shouldRetry = true
		}
	}
	s.mu.Unlock()

	if !wasExpectedStop {
		s.audit.Append(AuditRecord{
			PluginID:   pluginID,
			PluginName: pluginName,
			Channel:    "lifecycle",
			Action:     "plugin.crash",
			Status:     "error",
			ActorType:  "plugin",
			ActorID:    pluginID,
			ActorLabel: pluginName,
			Error:      errText,
		})
		s.notify()
	}
	if !shouldRetry {
		return
	}

	s.wg.Add(1)
	go func(target *pluginRecord) {
		defer s.wg.Done()
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-s.ctx.Done():
			s.mu.Lock()
			target.retrying = false
			s.mu.Unlock()
			return
		case <-timer.C:
		}
		s.mu.Lock()
		target.retrying = false
		if s.closed || target.stopped || s.records[target.manifest.ID] != target {
			s.mu.Unlock()
			return
		}
		enabled, cfg := s.effectiveState(target.manifest)
		s.mu.Unlock()
		if !enabled {
			return
		}
		_, _ = s.ensureProcess(s.ctx, target, cfg)
		s.notify()
	}(rec)
}

func dirFingerprint(dir string) string {
	var lines []string
	count := 0
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if count >= maxFingerprintFiles {
			return filepath.SkipAll
		}
		rel, relErr := filepath.Rel(dir, path)
		if relErr != nil {
			return nil
		}
		if rel == "." {
			return nil
		}
		name := d.Name()
		if strings.HasPrefix(name, ".") || name == "node_modules" || name == ".git" {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		depth := strings.Count(filepath.ToSlash(rel), "/") + 1
		if d.IsDir() {
			if depth >= maxFingerprintDepth {
				return filepath.SkipDir
			}
			return nil
		}
		info, infoErr := d.Info()
		if infoErr != nil {
			return nil
		}
		count++
		lines = append(lines, fmt.Sprintf("%s|%d|%d", filepath.ToSlash(rel), info.Size(), info.ModTime().UnixNano()))
		return nil
	})
	sort.Strings(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:])
}

func (s *Service) discover(forceRestart, initialDiscover bool) (bool, []AuditRecord) {
	discovered := map[string]*pluginRecord{}
	order := []string{}
	for _, root := range s.roots {
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
				names = append(names, entry.Name())
			}
		}
		sort.Strings(names)
		for _, name := range names {
			dir := filepath.Join(root, name)
			info, err := os.Stat(dir)
			if err != nil || !info.IsDir() {
				continue
			}
			manifestPath := filepath.Join(dir, "plugin.json")
			raw, err := os.ReadFile(manifestPath)
			if err != nil {
				continue
			}
			var m Manifest
			if err := json.Unmarshal(raw, &m); err != nil {
				continue
			}
			if !validManifest(&m, dir) {
				continue
			}
			m.Capabilities = normalizeCapabilities(m.Capabilities)
			if _, exists := discovered[m.ID]; exists {
				continue
			}
			absDir, err := filepath.Abs(dir)
			if err != nil {
				continue
			}
			discovered[m.ID] = &pluginRecord{
				manifest:    m,
				dir:         absDir,
				fingerprint: dirFingerprint(absDir),
			}
			order = append(order, m.ID)
		}
	}
	sort.Slice(order, func(i, j int) bool {
		return strings.ToLower(discovered[order[i]].manifest.Name) < strings.ToLower(discovered[order[j]].manifest.Name)
	})

	changed := false
	var events []AuditRecord
	toClose := []*pluginProcess{}

	s.mu.Lock()
	old := s.records
	s.records = discovered
	s.order = order
	for id, rec := range old {
		next, stillPresent := discovered[id]
		if !stillPresent {
			changed = true
			rec.stopped = true
			if rec.proc != nil {
				toClose = append(toClose, rec.proc)
			}
			if !initialDiscover {
				events = append(events, AuditRecord{
					PluginID:      id,
					PluginName:    rec.manifest.Name,
					Channel:       "lifecycle",
					Action:        "plugin.hot_reload",
					Status:        "ok",
					ActorType:     "system",
					ParamsSummary: map[string]any{"reason": "removed"},
				})
			}
			continue
		}
		oldManifest, _ := json.Marshal(rec.manifest)
		newManifest, _ := json.Marshal(next.manifest)
		reason := ""
		switch {
		case forceRestart:
			reason = "manual_reload"
		case next.dir != rec.dir:
			reason = "dir_changed"
		case string(oldManifest) != string(newManifest):
			reason = "manifest_changed"
		case next.fingerprint != rec.fingerprint:
			reason = "files_changed"
		}
		if reason != "" {
			if reason != "manual_reload" {
				changed = true
			}
			rec.stopped = true
			if rec.proc != nil {
				toClose = append(toClose, rec.proc)
				changed = true
			}
			if !initialDiscover && reason != "manual_reload" {
				events = append(events, AuditRecord{
					PluginID:      id,
					PluginName:    next.manifest.Name,
					Channel:       "lifecycle",
					Action:        "plugin.hot_reload",
					Status:        "ok",
					ActorType:     "system",
					ParamsSummary: map[string]any{"reason": reason, "version": next.manifest.Version},
				})
			}
			continue
		}
		next.proc = rec.proc
		next.startedAt = rec.startedAt
		next.crashes = rec.crashes
		next.lastErr = rec.lastErr
		next.stopped = rec.stopped
		next.retrying = rec.retrying
	}
	for id, next := range discovered {
		if _, existed := old[id]; !existed {
			changed = true
			if !initialDiscover {
				events = append(events, AuditRecord{
					PluginID:      id,
					PluginName:    next.manifest.Name,
					Channel:       "lifecycle",
					Action:        "plugin.hot_reload",
					Status:        "ok",
					ActorType:     "system",
					ParamsSummary: map[string]any{"reason": "added", "version": next.manifest.Version},
				})
			}
		}
	}
	s.mu.Unlock()
	for _, p := range toClose {
		p.close()
	}
	for _, ev := range events {
		s.audit.Append(ev)
	}
	return changed, events
}

func validManifest(m *Manifest, dir string) bool {
	if !pluginIDPattern.MatchString(strings.TrimSpace(m.ID)) {
		return false
	}
	m.ID = strings.TrimSpace(m.ID)
	m.Name = strings.TrimSpace(m.Name)
	m.Version = strings.TrimSpace(m.Version)
	if m.Name == "" || m.Version == "" {
		return false
	}
	pages := make([]SidebarPage, 0, len(m.Contributes.SidebarPages))
	for _, page := range m.Contributes.SidebarPages {
		page.ID = strings.TrimSpace(page.ID)
		page.Title = strings.TrimSpace(page.Title)
		page.Entry = strings.TrimSpace(page.Entry)
		if page.ID == "" || page.Title == "" || page.Entry == "" {
			continue
		}
		if _, ok := safeContainedFile(dir, page.Entry); !ok {
			continue
		}
		pages = append(pages, page)
	}
	m.Contributes.SidebarPages = pages
	if m.Skill != nil {
		m.Skill.File = strings.TrimSpace(m.Skill.File)
		m.Skill.Summary = strings.TrimSpace(m.Skill.Summary)
		if m.Skill.File == "" {
			m.Skill = nil
		} else if _, ok := safeContainedFile(dir, m.Skill.File); !ok {
			m.Skill = nil
		}
	}
	fields := make([]SettingField, 0, len(m.SettingsSchema))
	for _, f := range m.SettingsSchema {
		f.Key = strings.TrimSpace(f.Key)
		f.Label = strings.TrimSpace(f.Label)
		if f.Key == "" || f.Label == "" {
			continue
		}
		if f.Type != "string" && f.Type != "boolean" && f.Type != "stringList" {
			continue
		}
		fields = append(fields, f)
	}
	m.SettingsSchema = fields
	return true
}

func (s *Service) effectiveState(m Manifest) (bool, map[string]any) {
	enabled := true
	cfg := map[string]any{}
	for _, field := range m.SettingsSchema {
		if field.Default != nil {
			cfg[field.Key] = field.Default
		}
	}
	if s.settings == nil {
		return enabled, cfg
	}
	all := s.settings.Get()
	pluginsMap, _ := all["plugins"].(map[string]any)
	entry, _ := pluginsMap[m.ID].(map[string]any)
	if entry == nil {
		return enabled, cfg
	}
	if b, ok := entry["enabled"].(bool); ok {
		enabled = b
	}
	if rawCfg, ok := entry["config"].(map[string]any); ok {
		for k, v := range rawCfg {
			cfg[k] = v
		}
	}
	return enabled, cfg
}

func (s *Service) summaryOf(rec *pluginRecord) Summary {
	enabled, cfg := s.effectiveState(rec.manifest)
	hasRuntime := rec.manifest.Runtime != nil && rec.manifest.Runtime.Kind == "stdio" && len(rec.manifest.Runtime.Command) > 0
	hasMCP := rec.manifest.MCP != nil && len(rec.manifest.MCP.Command) > 0
	hasSkill := rec.manifest.Skill != nil && strings.TrimSpace(rec.manifest.Skill.File) != ""
	agentMode := effectiveAgentMode(rec.manifest, cfg)
	status := "stopped"
	if !enabled {
		status = "disabled"
	} else if rec.lastErr != "" {
		status = "error"
	} else if rec.proc != nil && rec.proc.isAlive() {
		status = "running"
	}
	pages := rec.manifest.Contributes.SidebarPages
	if pages == nil {
		pages = []SidebarPage{}
	}
	schema := rec.manifest.SettingsSchema
	if schema == nil {
		schema = []SettingField{}
	}
	mcpName := ""
	if hasMCP {
		mcpName = sanitizeMCPServerName(rec.manifest.MCP.ServerName, rec.manifest.ID)
	}
	caps := rec.manifest.Capabilities
	if caps == nil {
		caps = []string{}
	}
	return Summary{
		ID:             rec.manifest.ID,
		Name:           rec.manifest.Name,
		Version:        rec.manifest.Version,
		Description:    rec.manifest.Description,
		Enabled:        enabled,
		Status:         status,
		Error:          rec.lastErr,
		HasRuntime:     hasRuntime,
		HasMCP:         hasMCP,
		HasSkill:       hasSkill,
		AgentMode:      agentMode,
		MCPServerName:  mcpName,
		Capabilities:   caps,
		SidebarPages:   pages,
		SettingsSchema: schema,
		Config:         cfg,
	}
}

func normalizeCapabilities(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, entry := range raw {
		capName := strings.ToLower(strings.TrimSpace(entry))
		if capName == "" {
			continue
		}
		if _, exists := seen[capName]; exists {
			continue
		}
		seen[capName] = struct{}{}
		out = append(out, capName)
	}
	sort.Strings(out)
	return out
}

func (s *Service) HasCapability(pluginID, capability string) (allowed bool, known bool) {
	id := strings.TrimSpace(pluginID)
	req := strings.ToLower(strings.TrimSpace(capability))
	s.mu.Lock()
	rec, ok := s.records[id]
	var caps []string
	if ok && rec != nil {
		caps = rec.manifest.Capabilities
	}
	s.mu.Unlock()
	if !ok || rec == nil {
		return false, false
	}
	if req == "" {
		return true, true
	}
	for _, candidate := range caps {
		if candidate == "*" || candidate == req {
			return true, true
		}
	}
	return false, true
}

func (s *Service) PluginDataDir(pluginID string) (string, error) {
	id := strings.TrimSpace(pluginID)
	if !pluginIDPattern.MatchString(id) {
		return "", fmt.Errorf("invalid plugin id: %q", pluginID)
	}
	return filepath.Join(s.baseDir, "userdata", "plugins", id), nil
}

func (s *Service) List() []Summary {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Summary, 0, len(s.order))
	for _, id := range s.order {
		if rec := s.records[id]; rec != nil {
			out = append(out, s.summaryOf(rec))
		}
	}
	return out
}

func (s *Service) Reload(ctx context.Context) []Summary {
	started := time.Now()
	actor := s.actorFromContext(ctx)
	s.discover(true, false)
	s.startOnStartupPlugins()
	s.notify()
	list := s.List()
	s.audit.Append(AuditRecord{
		PluginID:      "",
		Channel:       "admin",
		Action:        "plugins.reload",
		Status:        "ok",
		DurationMs:    time.Since(started).Milliseconds(),
		ActorType:     actor.Type,
		ActorID:       actor.ID,
		ActorLabel:    actor.Label,
		ClientIP:      actor.ClientIP,
		ResultSummary: map[string]any{"count": len(list)},
	})
	return list
}

func (s *Service) SetEnabled(ctx context.Context, pluginID string, enabled bool) (Summary, []Summary, error) {
	started := time.Now()
	actor := s.actorFromContext(ctx)
	s.mu.Lock()
	rec := s.records[pluginID]
	s.mu.Unlock()
	record := func(name, status, errMsg string) {
		s.audit.Append(AuditRecord{
			PluginID:      pluginID,
			PluginName:    name,
			Channel:       "admin",
			Action:        "plugins.setEnabled",
			Status:        status,
			DurationMs:    time.Since(started).Milliseconds(),
			ActorType:     actor.Type,
			ActorID:       actor.ID,
			ActorLabel:    actor.Label,
			ClientIP:      actor.ClientIP,
			ParamsSummary: map[string]any{"enabled": enabled},
			Error:         errMsg,
		})
	}
	if rec == nil {
		err := pluginError(pluginID, "plugin not found")
		record("", "error", err.Error())
		return Summary{}, nil, err
	}
	if s.settings == nil {
		err := pluginError(pluginID, "settings store unavailable")
		record(rec.manifest.Name, "error", err.Error())
		return Summary{}, nil, err
	}
	currentEntry := s.currentSettingsEntry(pluginID)
	nextEntry := map[string]any{"enabled": enabled}
	if cfg, ok := currentEntry["config"].(map[string]any); ok {
		nextEntry["config"] = cfg
	}
	if _, err := s.settings.Update(map[string]any{
		"plugins": map[string]any{
			pluginID: nextEntry,
		},
	}, nil); err != nil {
		wrapped := pluginError(pluginID, err.Error())
		record(rec.manifest.Name, "error", wrapped.Error())
		return Summary{}, nil, wrapped
	}
	if !enabled {
		s.stopPlugin(pluginID)
	}
	s.mu.Lock()
	rec.lastErr = ""
	if enabled {
		rec.stopped = false
		rec.crashes = 0
	}
	summary := s.summaryOf(rec)
	s.mu.Unlock()
	if enabled {
		s.startOnStartupPlugins()
	}
	s.notify()
	record(rec.manifest.Name, "ok", "")
	return summary, s.List(), nil
}

func (s *Service) UpdateConfig(ctx context.Context, pluginID string, config map[string]any) (Summary, []Summary, error) {
	started := time.Now()
	actor := s.actorFromContext(ctx)
	s.mu.Lock()
	rec := s.records[pluginID]
	s.mu.Unlock()
	record := func(name, status, errMsg string) {
		s.audit.Append(AuditRecord{
			PluginID:      pluginID,
			PluginName:    name,
			Channel:       "admin",
			Action:        "plugins.updateConfig",
			Status:        status,
			DurationMs:    time.Since(started).Milliseconds(),
			ActorType:     actor.Type,
			ActorID:       actor.ID,
			ActorLabel:    actor.Label,
			ClientIP:      actor.ClientIP,
			ParamsSummary: config,
			Error:         errMsg,
		})
	}
	if rec == nil {
		err := pluginError(pluginID, "plugin not found")
		record("", "error", err.Error())
		return Summary{}, nil, err
	}
	if s.settings == nil {
		err := pluginError(pluginID, "settings store unavailable")
		record(rec.manifest.Name, "error", err.Error())
		return Summary{}, nil, err
	}
	currentEntry := s.currentSettingsEntry(pluginID)
	nextEntry := map[string]any{"config": config}
	if enabled, ok := currentEntry["enabled"].(bool); ok {
		nextEntry["enabled"] = enabled
	}
	if _, err := s.settings.Update(map[string]any{
		"plugins": map[string]any{
			pluginID: nextEntry,
		},
	}, nil); err != nil {
		wrapped := pluginError(pluginID, err.Error())
		record(rec.manifest.Name, "error", wrapped.Error())
		return Summary{}, nil, wrapped
	}
	// Restart runtime so it reads fresh config cleanly on next call.
	s.stopPlugin(pluginID)
	s.mu.Lock()
	rec.lastErr = ""
	rec.stopped = false
	rec.crashes = 0
	summary := s.summaryOf(rec)
	s.mu.Unlock()
	s.startOnStartupPlugins()
	s.notify()
	record(rec.manifest.Name, "ok", "")
	return summary, s.List(), nil
}

func (s *Service) currentSettingsEntry(pluginID string) map[string]any {
	if s.settings == nil {
		return nil
	}
	all := s.settings.Get()
	pluginsMap, _ := all["plugins"].(map[string]any)
	entry, _ := pluginsMap[pluginID].(map[string]any)
	return entry
}

func (s *Service) stopPlugin(pluginID string) {
	s.mu.Lock()
	rec := s.records[pluginID]
	var proc *pluginProcess
	if rec != nil {
		rec.stopped = true
		if rec.proc != nil {
			proc = rec.proc
			rec.proc = nil
		}
	}
	s.mu.Unlock()
	if proc != nil {
		proc.close()
	}
}

func (s *Service) contextFilePath(pluginID string) string {
	return filepath.Join(s.baseDir, "userdata", "plugins", pluginID+".context.json")
}

func (s *Service) writeContextFile(ctx context.Context, rec *pluginRecord, cfg map[string]any) (string, error) {
	path := s.contextFilePath(rec.manifest.ID)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	var projects []ProjectRef
	if s.listProjects != nil {
		projects = s.listProjects(ctx)
	}
	if projects == nil {
		projects = []ProjectRef{}
	}
	payload := ContextFile{
		PluginID:  rec.manifest.ID,
		PluginDir: rec.dir,
		BaseDir:   s.baseDir,
		Config:    cfg,
		Projects:  projects,
	}
	data, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".context-*.tmp")
	if err != nil {
		return "", err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return "", err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return "", err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	return path, nil
}

func (s *Service) ensureProcess(ctx context.Context, rec *pluginRecord, cfg map[string]any) (*pluginProcess, error) {
	if rec.manifest.Runtime == nil || rec.manifest.Runtime.Kind != "stdio" || len(rec.manifest.Runtime.Command) == 0 {
		return nil, pluginError(rec.manifest.ID, "plugin does not declare a stdio runtime")
	}
	contextFile, err := s.writeContextFile(ctx, rec, cfg)
	if err != nil {
		return nil, pluginError(rec.manifest.ID, "failed to write plugin context: "+err.Error())
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, pluginError(rec.manifest.ID, "plugin service is closed")
	}
	if rec.proc != nil && rec.proc.isAlive() {
		return rec.proc, nil
	}
	pluginID := rec.manifest.ID
	onExit := func(exited *pluginProcess) { s.handleProcessExit(pluginID, exited) }
	proc, err := startPluginProcess(pluginID, rec.dir, s.baseDir, contextFile, s.hostEndpoint, s.tokenForPlugin(pluginID), rec.manifest.Runtime.Command, onExit)
	if err != nil {
		rec.lastErr = err.Error()
		return nil, pluginError(rec.manifest.ID, err.Error())
	}
	rec.proc = proc
	rec.startedAt = time.Now()
	rec.stopped = false
	rec.lastErr = ""
	return proc, nil
}

func (s *Service) Call(ctx context.Context, pluginID, method string, params any) (any, error) {
	started := time.Now()
	actor := s.actorFromContext(ctx)
	s.mu.Lock()
	rec := s.records[pluginID]
	s.mu.Unlock()
	pluginName := ""
	if rec != nil {
		pluginName = rec.manifest.Name
	}
	writeAudit := func(status string, result any, err error) {
		errText := ""
		if err != nil {
			errText = err.Error()
		}
		s.audit.Append(AuditRecord{
			PluginID:      pluginID,
			PluginName:    pluginName,
			Channel:       "rpc",
			Action:        method,
			Status:        status,
			DurationMs:    time.Since(started).Milliseconds(),
			ActorType:     actor.Type,
			ActorID:       actor.ID,
			ActorLabel:    actor.Label,
			ClientIP:      actor.ClientIP,
			ParamsSummary: params,
			ResultSummary: result,
			Error:         errText,
		})
	}
	if rec == nil {
		err := pluginError(pluginID, "plugin not found")
		writeAudit("error", nil, err)
		return nil, err
	}
	enabled, cfg := s.effectiveState(rec.manifest)
	if !enabled {
		err := pluginError(pluginID, "plugin is disabled")
		writeAudit("error", nil, err)
		return nil, err
	}
	proc, err := s.ensureProcess(ctx, rec, cfg)
	if err != nil {
		s.notify()
		writeAudit("error", nil, err)
		return nil, err
	}
	result, err := proc.call(ctx, method, params)
	if err != nil {
		s.mu.Lock()
		if !proc.isAlive() {
			if rec.proc == proc {
				rec.proc = nil
			}
			rec.lastErr = err.Error()
		}
		s.mu.Unlock()
		status := "error"
		if errors.Is(err, context.DeadlineExceeded) || strings.Contains(strings.ToLower(err.Error()), "timed out") {
			status = "timeout"
		}
		writeAudit(status, nil, err)
		return nil, err
	}
	writeAudit("ok", result, nil)
	return result, nil
}

func (s *Service) ReadPage(pluginID, pageID string) (string, string, error) {
	s.mu.Lock()
	rec := s.records[pluginID]
	s.mu.Unlock()
	if rec == nil {
		return "", "", pluginError(pluginID, "plugin not found")
	}
	enabled, _ := s.effectiveState(rec.manifest)
	if !enabled {
		return "", "", pluginError(pluginID, "plugin is disabled")
	}
	var page *SidebarPage
	for i := range rec.manifest.Contributes.SidebarPages {
		if rec.manifest.Contributes.SidebarPages[i].ID == pageID {
			page = &rec.manifest.Contributes.SidebarPages[i]
			break
		}
	}
	if page == nil {
		return "", "", pluginError(pluginID, fmt.Sprintf("page %q not found", pageID))
	}
	entryPath, ok := safeContainedFile(rec.dir, page.Entry)
	if !ok {
		return "", "", pluginError(pluginID, "plugin page entry path is invalid")
	}
	info, err := os.Stat(entryPath)
	if err != nil || info.Size() > maxPageAssetBytes {
		return "", "", pluginError(pluginID, "plugin page could not be read")
	}
	raw, err := os.ReadFile(entryPath)
	if err != nil {
		return "", "", pluginError(pluginID, "plugin page could not be read")
	}
	inlined := inlinePageAssets(rec.dir, entryPath, string(raw))
	html := injectBootstrap(inlined, pluginID, pageID)
	return page.Title, html, nil
}

func (s *Service) Dispatch(ctx context.Context, method string, p map[string]any) (any, bool, error) {
	switch method {
	case "plugins.list":
		return map[string]any{"plugins": s.List()}, true, nil
	case "plugins.reload":
		return map[string]any{"plugins": s.Reload(ctx)}, true, nil
	case "plugins.setEnabled":
		pluginID, _ := p["pluginId"].(string)
		enabled, _ := p["enabled"].(bool)
		plugin, list, err := s.SetEnabled(ctx, pluginID, enabled)
		if err != nil {
			return nil, true, err
		}
		return map[string]any{"plugin": plugin, "plugins": list}, true, nil
	case "plugins.updateConfig":
		pluginID, _ := p["pluginId"].(string)
		cfg, _ := p["config"].(map[string]any)
		if cfg == nil {
			cfg = map[string]any{}
		}
		plugin, list, err := s.UpdateConfig(ctx, pluginID, cfg)
		if err != nil {
			return nil, true, err
		}
		return map[string]any{"plugin": plugin, "plugins": list}, true, nil
	case "plugins.audit":
		pluginID, _ := p["pluginId"].(string)
		channel, _ := p["channel"].(string)
		status, _ := p["status"].(string)
		query, _ := p["query"].(string)
		limit := 0
		switch v := p["limit"].(type) {
		case float64:
			limit = int(v)
		case int:
			limit = v
		case int64:
			limit = int(v)
		}
		res := s.QueryAudit(AuditQuery{
			PluginID: pluginID,
			Channel:  channel,
			Status:   status,
			Query:    query,
			Limit:    limit,
		})
		return map[string]any{
			"records":      res.Records,
			"logFilePath":  res.LogFilePath,
			"totalMatched": res.TotalMatched,
		}, true, nil
	case "plugins.call":
		pluginID, _ := p["pluginId"].(string)
		rpcMethod, _ := p["method"].(string)
		result, err := s.Call(ctx, pluginID, rpcMethod, p["params"])
		if err != nil {
			return nil, true, err
		}
		return map[string]any{"result": result}, true, nil
	case "plugins.readPage":
		pluginID, _ := p["pluginId"].(string)
		pageID, _ := p["pageId"].(string)
		title, html, err := s.ReadPage(pluginID, pageID)
		if err != nil {
			return nil, true, err
		}
		return map[string]any{
			"pluginId": pluginID,
			"pageId":   pageID,
			"title":    title,
			"html":     html,
		}, true, nil
	default:
		return nil, false, nil
	}
}
