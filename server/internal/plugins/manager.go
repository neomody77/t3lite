package plugins

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

var pluginIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

var rpcMethods = []string{
	"plugins.list",
	"plugins.reload",
	"plugins.setEnabled",
	"plugins.updateConfig",
	"plugins.call",
	"plugins.readPage",
}

func Methods() []string {
	out := make([]string, len(rpcMethods))
	copy(out, rpcMethods)
	return out
}

type pluginRecord struct {
	manifest  Manifest
	dir       string
	proc      *pluginProcess
	lastErr   string
	startedAt time.Time
	crashes   int
	retrying  bool
	stopped   bool
}

type Service struct {
	baseDir      string
	roots        []string
	settings     SettingsStore
	listProjects func(context.Context) []ProjectRef
	hostEndpoint string
	hostToken    string

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu        sync.Mutex
	records   map[string]*pluginRecord
	order     []string
	listeners map[chan struct{}]struct{}
	closed    bool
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
	ctx, cancel := context.WithCancel(context.Background())
	s := &Service{
		baseDir:      baseAbs,
		roots:        roots,
		settings:     cfg.Settings,
		listProjects: cfg.ListProjects,
		hostEndpoint: cfg.HostEndpoint,
		hostToken:    cfg.HostToken,
		ctx:          ctx,
		cancel:       cancel,
		records:      map[string]*pluginRecord{},
		listeners:    map[chan struct{}]struct{}{},
	}
	s.discover()
	s.startOnStartupPlugins()
	return s, nil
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

func (s *Service) handleProcessExit(rec *pluginRecord) {
	s.mu.Lock()
	if s.closed || rec.stopped || !isOnStartup(rec.manifest) || s.records[rec.manifest.ID] != rec {
		s.mu.Unlock()
		return
	}
	ranFor := time.Since(rec.startedAt)
	if ranFor > 60*time.Second {
		rec.crashes = 0
	} else {
		rec.crashes++
	}
	if rec.crashes > 5 || rec.retrying {
		s.mu.Unlock()
		return
	}
	delay := time.Second << (rec.crashes - 1)
	if delay > 16*time.Second {
		delay = 16 * time.Second
	}
	rec.retrying = true
	rec.proc = nil
	s.mu.Unlock()

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-s.ctx.Done():
			s.mu.Lock()
			rec.retrying = false
			s.mu.Unlock()
			return
		case <-timer.C:
		}
		s.mu.Lock()
		rec.retrying = false
		if s.closed || rec.stopped || s.records[rec.manifest.ID] != rec {
			s.mu.Unlock()
			return
		}
		enabled, cfg := s.effectiveState(rec.manifest)
		s.mu.Unlock()
		if !enabled {
			return
		}
		_, _ = s.ensureProcess(s.ctx, rec, cfg)
		s.notify()
	}()
}

func (s *Service) discover() {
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
			if _, exists := discovered[m.ID]; exists {
				continue
			}
			absDir, err := filepath.Abs(dir)
			if err != nil {
				continue
			}
			discovered[m.ID] = &pluginRecord{manifest: m, dir: absDir}
			order = append(order, m.ID)
		}
	}
	sort.Slice(order, func(i, j int) bool {
		return strings.ToLower(discovered[order[i]].manifest.Name) < strings.ToLower(discovered[order[j]].manifest.Name)
	})

	s.mu.Lock()
	old := s.records
	s.records = discovered
	s.order = order
	toClose := []*pluginProcess{}
	for id, rec := range old {
		if rec.proc == nil {
			continue
		}
		next, stillPresent := discovered[id]
		if !stillPresent || next.dir != rec.dir {
			toClose = append(toClose, rec.proc)
			continue
		}
		oldCmd, _ := json.Marshal(rec.manifest.Runtime)
		newCmd, _ := json.Marshal(next.manifest.Runtime)
		if string(oldCmd) != string(newCmd) {
			toClose = append(toClose, rec.proc)
			continue
		}
		next.proc = rec.proc
	}
	s.mu.Unlock()
	for _, p := range toClose {
		p.close()
	}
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
		MCPServerName:  mcpName,
		SidebarPages:   pages,
		SettingsSchema: schema,
		Config:         cfg,
	}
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

func (s *Service) Reload() []Summary {
	s.discover()
	s.startOnStartupPlugins()
	s.notify()
	return s.List()
}

func (s *Service) SetEnabled(pluginID string, enabled bool) (Summary, []Summary, error) {
	s.mu.Lock()
	rec := s.records[pluginID]
	s.mu.Unlock()
	if rec == nil {
		return Summary{}, nil, pluginError(pluginID, "plugin not found")
	}
	if s.settings == nil {
		return Summary{}, nil, pluginError(pluginID, "settings store unavailable")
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
		return Summary{}, nil, pluginError(pluginID, err.Error())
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
	return summary, s.List(), nil
}

func (s *Service) UpdateConfig(pluginID string, config map[string]any) (Summary, []Summary, error) {
	s.mu.Lock()
	rec := s.records[pluginID]
	s.mu.Unlock()
	if rec == nil {
		return Summary{}, nil, pluginError(pluginID, "plugin not found")
	}
	if s.settings == nil {
		return Summary{}, nil, pluginError(pluginID, "settings store unavailable")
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
		return Summary{}, nil, pluginError(pluginID, err.Error())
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
	var onExit func()
	if isOnStartup(rec.manifest) {
		onExit = func() { s.handleProcessExit(rec) }
	}
	proc, err := startPluginProcess(rec.manifest.ID, rec.dir, s.baseDir, contextFile, s.hostEndpoint, s.hostToken, rec.manifest.Runtime.Command, onExit)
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
	s.mu.Lock()
	rec := s.records[pluginID]
	s.mu.Unlock()
	if rec == nil {
		return nil, pluginError(pluginID, "plugin not found")
	}
	enabled, cfg := s.effectiveState(rec.manifest)
	if !enabled {
		return nil, pluginError(pluginID, "plugin is disabled")
	}
	proc, err := s.ensureProcess(ctx, rec, cfg)
	if err != nil {
		s.notify()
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
		return nil, err
	}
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
		return map[string]any{"plugins": s.Reload()}, true, nil
	case "plugins.setEnabled":
		pluginID, _ := p["pluginId"].(string)
		enabled, _ := p["enabled"].(bool)
		plugin, list, err := s.SetEnabled(pluginID, enabled)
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
		plugin, list, err := s.UpdateConfig(pluginID, cfg)
		if err != nil {
			return nil, true, err
		}
		return map[string]any{"plugin": plugin, "plugins": list}, true, nil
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
