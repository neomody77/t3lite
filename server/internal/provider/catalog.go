package provider

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
)

//go:embed model-manifest.json
var bundledManifest []byte

// IsDisallowedModelSlug reports whether a model slug belongs to legacy unofficial agy-cli proxy integrations.
func IsDisallowedModelSlug(slug string) bool {
	s := strings.ToLower(strings.TrimSpace(slug))
	return s == "agy-cli" || strings.HasPrefix(s, "agy-cli/") ||
		strings.HasPrefix(s, "antigravity/")
}

// MergeModels retains unknown fields and recursively merges custom capabilities.
// A custom entry can be a slug string or {slug,name,capabilities,...}; entries
// matching a built-in retain that model's identity and metadata.
func MergeModels(base []map[string]any, custom any) []map[string]any {
	out := make([]map[string]any, 0, len(base))
	positions := map[string]int{}
	add := func(model map[string]any, isCustom bool) {
		slug := strings.TrimSpace(str(model["slug"]))
		if slug == "" || IsDisallowedModelSlug(slug) {
			return
		}
		model = deepMerge(nil, model)
		model["slug"] = slug
		if index, ok := positions[slug]; ok {
			out[index] = deepMerge(out[index], model)
			return
		}
		if str(model["name"]) == "" {
			model["name"] = slug
		}
		if _, ok := model["capabilities"]; !ok {
			model["capabilities"] = nil
		}
		if _, ok := model["isCustom"]; !ok {
			model["isCustom"] = isCustom
		}
		positions[slug] = len(out)
		out = append(out, model)
	}
	for _, model := range base {
		add(model, false)
	}
	switch entries := custom.(type) {
	case []any:
		for _, entry := range entries {
			if slug, ok := entry.(string); ok {
				add(map[string]any{"slug": slug}, true)
			} else if model := obj(entry); model != nil {
				add(model, true)
			}
		}
	case []map[string]any:
		for _, entry := range entries {
			add(entry, true)
		}
	case []string:
		for _, slug := range entries {
			add(map[string]any{"slug": slug}, true)
		}
	}
	return out
}
func deepMerge(base, extra map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range base {
		if nested := obj(v); nested != nil {
			out[k] = deepMerge(nil, nested)
		} else {
			out[k] = v
		}
	}
	for k, v := range extra {
		if nested := obj(v); nested != nil {
			out[k] = deepMerge(obj(out[k]), nested)
		} else {
			out[k] = v
		}
	}
	return out
}

// Models loads the bundled offline catalog and merges configured custom models.
// It never starts a CLI or contacts an external service.
func Models(driver string, config map[string]any) []map[string]any {
	var manifest map[string]any
	_ = json.Unmarshal(bundledManifest, &manifest)
	provider := obj(obj(manifest["providers"])[driver])
	profiles := obj(provider["profiles"])
	base := make([]map[string]any, 0)
	if driver != "antigravity" {
		entries, _ := provider["models"].([]any)
		for _, value := range entries {
			entry := obj(value)
			model := deepMerge(obj(profiles[str(entry["profile"])]), entry)
			model["isCustom"] = false
			if model["status"] == "legacy" {
				model["isLegacy"] = true
			}
			if str(obj(provider["defaults"])["chat"]) == str(model["slug"]) {
				model["isDefault"] = true
			}
			base = append(base, model)
		}
	}
	if len(base) == 0 {
		switch driver {
		case "pi":
			base = append(base, piDefaultModel())
		case "grok":
			base = append(base, grokDefaultModel())
		case "kiro":
			base = append(base, kiroDefaultModel())
		case "fx":
			base = append(base, fxDefaultModel())
		}
	}
	base = MergeModels(base, config["models"])
	return MergeModels(base, config["customModels"])
}

// Snapshot uses only local --version and local auth status CLI commands (plus
// passive token stat and cached ACP models for Antigravity). It never starts
// app-server, an SDK session, MCP servers, hooks, login or inference.
func (m *Manager) Snapshot(ctx context.Context, instances map[string]any) ([]map[string]any, error) {
	return m.snapshot(ctx, instances, snapshotScope{})
}

// RefreshSnapshot refreshes provider state, and for authenticated Antigravity
// instances also probes the official Antigravity ACP server for available models.
func (m *Manager) RefreshSnapshot(ctx context.Context, instances map[string]any) ([]map[string]any, error) {
	return m.snapshot(ctx, instances, snapshotScope{refreshModels: true})
}

// RefreshProviders keeps machine snapshots in the normal reply, even for one instance.
func (m *Manager) RefreshProviders(ctx context.Context, instances, input map[string]any) ([]map[string]any, error) {
	empty := []map[string]any{}
	if input["modelCatalogOnly"] == true {
		// The Go manifest is embedded; there is no remote manifest to revalidate.
		return empty, nil
	}
	id := strings.TrimSpace(str(input["instanceId"]))
	if _, present := input["instanceId"]; present && !controlInstanceID.MatchString(id) {
		return nil, fmt.Errorf("invalid provider instanceId")
	}
	workspace := id != "" && strings.TrimSpace(str(input["cwd"])) != ""
	providers, err := m.snapshot(ctx, instances, snapshotScope{
		instanceID:    id,
		refreshQuota:  input["refreshUsageLimits"] == true && !workspace && input["refreshModels"] != true,
		refreshModels: input["refreshModels"] == true,
		workspaceOnly: workspace && input["refreshModels"] != true,
	})
	if err != nil {
		return nil, err
	}
	if !workspace && input["omitProviders"] == true {
		return empty, nil
	}
	if workspace && input["workspaceSnapshotsOnDemand"] == true {
		for _, snapshot := range providers {
			if snapshot["instanceId"] == id {
				// Go drivers have no cwd-specific catalogs. Do not invent a successful scan.
				reply := cloneMap(snapshot)
				reply["models"] = []any{}
				reply["workspaceSnapshots"] = []any{}
				return []map[string]any{reply}, nil
			}
		}
		return empty, nil
	}
	return providers, nil
}

type snapshotScope struct {
	refreshQuota  bool
	instanceID    string
	refreshModels bool
	workspaceOnly bool
}

type cachedSnapshot struct {
	config [sha256.Size]byte
	value  map[string]any
}

func (m *Manager) snapshot(ctx context.Context, instances map[string]any, scope snapshotScope) ([]map[string]any, error) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, fmt.Errorf("provider manager is closed")
	}
	m.wg.Add(1)
	m.mu.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(m.lifecycle, cancel)
	defer func() { stop(); cancel(); m.wg.Done() }()
	ids := make([]string, 0, len(instances))
	for id := range instances {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]map[string]any, 0, len(ids))
	updates := make(map[string]cachedSnapshot)
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		instance := obj(instances[id])
		// Never reuse another account's auth or model data after settings change.
		raw, err := json.Marshal(instance)
		if err != nil {
			return nil, fmt.Errorf("provider %s configuration: %w", id, err)
		}
		digest := sha256.Sum256(raw)
		probe := !scope.workspaceOnly && (scope.instanceID == "" || scope.instanceID == id)
		if !probe {
			m.mu.Lock()
			cached, ok := m.catalog[id]
			m.mu.Unlock()
			if ok && cached.config == digest {
				out = append(out, cloneMap(cached.value))
				continue
			}
		}
		cfg, err := m.resolve(id, instance)
		driver := str(instance["driver"])
		if driver == "" {
			driver = id
		}
		modelCfg := cloneMap(obj(instance["config"]))
		if driver == "antigravity" && modelCfg["models"] == nil {
			if cached := loadAntigravityCachedModels(m.config.BaseDir, id, cfg); len(cached) > 0 {
				modelCfg["models"] = cached
			}
		}
		canList := supportsNativeHistory(driver) && m.config.Control != nil && m.config.Control.NativeProject != nil
		canLoad := canList && m.config.Control.ImportNative != nil
		snapshot := map[string]any{
			"instanceId":                   id,
			"driver":                       driver,
			"enabled":                      cfg.enabled,
			"installed":                    false,
			"version":                      nil,
			"status":                       "error",
			"auth":                         map[string]any{"status": "unknown"},
			"checkedAt":                    time.Now().UTC().Format(time.RFC3339Nano),
			"models":                       Models(driver, modelCfg),
			"slashCommands":                []any{},
			"skills":                       []any{},
			"supportsConversationRollback": false,
			"showInteractionModeToggle":    false,
			"setup":                        map[string]any{"canAuthenticate": supported(driver), "canInstall": hasManagedInstaller(driver)},
			"nativeSessions":               map[string]any{"canList": canList, "canLoad": canLoad, "canResume": supportsNativeHistory(driver)},
		}
		for _, key := range []string{"displayName", "accentColor"} {
			if value := str(instance[key]); value != "" {
				snapshot[key] = value
			}
		}
		out = append(out, snapshot)
		if probe {
			updates[id] = cachedSnapshot{config: digest, value: snapshot}
		}
		if err != nil {
			snapshot["message"] = err.Error()
			continue
		}
		if !cfg.enabled {
			snapshot["status"] = "disabled"
			continue
		}
		if !supported(driver) {
			snapshot["message"] = "unsupported provider driver: " + driver
			continue
		}
		if !probe {
			snapshot["status"] = "warning"
			snapshot["message"] = "Provider status has not been checked."
			continue
		}
		if driver == "antigravity" {
			version, probeErr := probeAntigravityVersion(ctx, m.config.BaseDir, id, cfg)
			if probeErr != nil {
				snapshot["message"] = fmt.Sprintf("provider version probe failed: %v", probeErr)
				continue
			}
			snapshot["installed"] = true
			snapshot["status"] = "ready"
			if parsed := versionPattern.FindString(version); parsed != "" {
				snapshot["version"] = parsed
			}
			auth := antigravityPassiveAuth(m.config.BaseDir, id, cfg)
			// A managed OAuth profile may have no token file. An explicit refresh
			// may check that profile; merely opening the settings page never starts ACP.
			if scope.refreshModels && (auth["status"] == "authenticated" || auth["type"] == "oauth-personal") {
				_, probeErr := m.refreshAntigravity(ctx, id, cfg)
				switch {
				case probeErr == nil:
					auth["status"] = "authenticated"
				case errors.Is(probeErr, errAntigravityAuthRequired):
					auth["status"] = "unauthenticated"
				default:
					auth = antigravityPassiveAuth(m.config.BaseDir, id, cfg)
				}
				if probeErr == nil && obj(instance["config"])["models"] == nil {
					modelCfg["models"] = loadAntigravityCachedModels(m.config.BaseDir, id, cfg)
					snapshot["models"] = Models(driver, modelCfg)
				}
			}
			snapshot["auth"] = auth
			if auth["status"] != "authenticated" {
				snapshot["status"] = "warning"
				snapshot["message"] = "local auth status unavailable"
				if auth["status"] == "unauthenticated" {
					snapshot["message"] = "provider is not authenticated"
					snapshot["models"] = Models(driver, obj(instance["config"]))
				}
			}
			continue
		}
		if driver == "pi" {
			m.probePiSnapshot(ctx, id, cfg, modelCfg, snapshot)
			continue
		}
		if driver == "grok" {
			m.probeGrokSnapshot(ctx, id, cfg, modelCfg, snapshot)
			continue
		}
		if driver == "kiro" {
			m.probeKiroSnapshot(ctx, id, cfg, modelCfg, snapshot)
			continue
		}
		if driver == "fx" {
			m.probeFxSnapshot(ctx, id, cfg, modelCfg, snapshot)
			continue
		}
		if driver == "acpRegistry" {
			m.probeACPRegistrySnapshot(ctx, id, cfg, modelCfg, snapshot)
			continue
		}
		if driver == "opencode" {
			m.probeOpenCodeSnapshot(ctx, id, cfg, modelCfg, snapshot)
			continue
		}
		if driver == "muse" {
			m.probeMuseSnapshot(ctx, id, cfg, modelCfg, snapshot)
			continue
		}
		if driver == "cursor" {
			m.probeCursorSnapshot(ctx, id, cfg, modelCfg, snapshot)
			continue
		}
		probeCtx, cancel := context.WithTimeout(ctx, m.config.ProbeTimeout)
		version, probeErr := collect(probeCtx, cfg, m.config.BaseDir, []string{"--version"})
		cancel()
		if probeErr != nil {
			snapshot["message"] = fmt.Sprintf("provider version probe failed: %v", probeErr)
			continue
		}
		snapshot["installed"] = true
		snapshot["status"] = "ready"
		if version = versionPattern.FindString(version); version != "" {
			snapshot["version"] = version
		}
		probeCtx, cancel = context.WithTimeout(ctx, m.config.ProbeTimeout)
		args := []string{"auth", "status", "--json"}
		if driver == "codex" {
			args = []string{"login", "status"}
		}
		authOutput, authErr := collect(probeCtx, cfg, m.config.BaseDir, args)
		cancel()
		auth := map[string]any{"status": "unknown"}
		var info map[string]any
		if driver == "claudeAgent" && json.Unmarshal([]byte(authOutput), &info) == nil {
			if loggedIn, ok := info["loggedIn"].(bool); ok {
				if loggedIn {
					auth["status"] = "authenticated"
				} else {
					auth["status"] = "unauthenticated"
				}
			}
			for source, target := range map[string]string{"email": "email", "authMethod": "type", "subscriptionType": "label"} {
				if value := str(info[source]); value != "" {
					auth[target] = value
				}
			}
		} else {
			lower := strings.ToLower(authOutput)
			if strings.Contains(lower, "not logged in") || strings.Contains(lower, "not authenticated") {
				auth["status"] = "unauthenticated"
			} else if authErr == nil && strings.Contains(lower, "logged in") {
				auth["status"] = "authenticated"
			}
		}
		snapshot["auth"] = auth
		if authErr != nil && auth["status"] == "unknown" {
			snapshot["status"] = "warning"
			snapshot["message"] = "local auth status unavailable"
		}
		if auth["status"] == "unauthenticated" {
			snapshot["status"] = "warning"
			snapshot["message"] = "provider is not authenticated"
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	if scope.instanceID == "" || m.catalog == nil {
		m.catalog = make(map[string]cachedSnapshot, len(updates))
	}
	for id, entry := range updates {
		entry.value = cloneMap(entry.value)
		m.catalog[id] = entry
	}
	m.mu.Unlock()
	if ctx.Value(usageReadKey{}) == true {
		m.attachQuotas(ctx, instances, out, scope)
	}
	return out, nil
}

var versionPattern = regexp.MustCompile(`\d+\.\d+\.\d+(?:[-+][A-Za-z0-9.\-]+)?`)
