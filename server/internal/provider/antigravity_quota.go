package provider

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Account limits are diagnostics, not part of the shared catalog cache.
type usageReadKey struct{}

func WithUsageRead(ctx context.Context) context.Context {
	return context.WithValue(ctx, usageReadKey{}, true)
}

type quotaCache struct {
	stamp   string
	checked time.Time
	value   map[string]any
}
type quotaResponse struct {
	advertised, requested string
	text                  strings.Builder
}

func (q *quotaResponse) update(params map[string]any) error {
	sid := str(params["sessionId"])
	u := obj(params["update"])
	switch u["sessionUpdate"] {
	case "available_commands_update":
		q.advertised = ""
		commands, _ := u["availableCommands"].([]any)
		for _, c := range commands {
			if obj(c)["name"] == "usage" {
				q.advertised = sid
			}
		}
	case "agent_message_chunk":
		if q.requested != "" && sid == q.requested {
			content := obj(u["content"])
			text := str(content["text"])
			if content["type"] != "text" || q.text.Len()+len(text) > 64<<10 {
				return errors.New("invalid quota response")
			}
			q.text.WriteString(text)
		}
	}
	return nil
}

func quotaSupported(version string) bool {
	return acpVersionAtLeast(acpAgentVersion.FindStringSubmatch(version), [3]int{1, 5, 31})
}

// Only run the documented, local /usage command on an advertised, matching
// ACP session. Never fall back to the unscoped standalone usage command.
func probeQuota(ctx context.Context, base, id string, cfg instanceConfig) ([]map[string]any, string) {
	prepared, profile, cleanup, err := setupAntigravityRuntime(base, id, cfg, false)
	if err != nil {
		return nil, "probeFailed"
	}
	defer cleanup()
	cwd, err := os.MkdirTemp(filepath.Join(base, "userdata", "antigravity-tmp"), "usage-")
	if err != nil {
		return nil, "probeFailed"
	}
	defer os.RemoveAll(cwd)
	prepared.args = []string{"--disable-telemetry"}
	flavor := antigravityFlavor(profile)
	flavor.preferAuthMethod = nil
	flavor.autoApprove = nil
	s, err := initializeACP(ctx, prepared, cwd, flavor, "approval-required", nil, nil)
	if err != nil {
		return nil, "probeFailed"
	}
	defer s.p.close()
	defer s.p.cancelProcess()
	if !quotaSupported(s.agentVersion) {
		return nil, "unsupported"
	}
	q := &quotaResponse{}
	s.quota = q
	if s.openSession(cwd, "") != nil {
		return nil, "probeFailed"
	}
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	for q.advertised != s.sessionID {
		select {
		case <-ctx.Done():
			return nil, "probeFailed"
		case <-timer.C:
			return nil, "unsupported"
		case f, ok := <-s.p.frames:
			if !ok || f.err != nil || s.handle(f.data) != nil {
				return nil, "probeFailed"
			}
		}
	}
	q.requested = s.sessionID
	result, err := s.call("session/prompt", map[string]any{"sessionId": s.sessionID, "prompt": []any{map[string]any{"type": "text", "text": "/usage"}}})
	if err != nil || result["stopReason"] != "end_turn" {
		return nil, "probeFailed"
	}
	windows := parseAntigravityQuota(q.text.String())
	if len(windows) == 0 {
		return nil, "probeFailed"
	}
	return windows, ""
}

func (m *Manager) attachQuotas(ctx context.Context, instances map[string]any, providers []map[string]any, scope snapshotScope) {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	for _, p := range providers {
		if p["driver"] != "antigravity" || p["enabled"] != true || p["installed"] != true {
			continue
		}
		id := str(p["instanceId"])
		cfg, err := m.resolve(id, obj(instances[id]))
		if err != nil || !cfg.enabled || antigravityConfiguredAuthMethod(cfg) != "oauth-personal" || cfg.home == "" || len(cfg.args) != 0 {
			continue
		}
		if obj(p["auth"])["status"] == "unauthenticated" {
			m.mu.Lock()
			delete(m.quotas, id)
			m.mu.Unlock()
			continue
		}
		active := scope.refreshQuota && (scope.instanceID == "" || scope.instanceID == id)
		if limits := m.quota(ctx, id, cfg, str(p["version"]), active); limits != nil {
			p["usageLimits"] = limits
		}
	}
}

func (m *Manager) quota(ctx context.Context, id string, cfg instanceConfig, version string, active bool) map[string]any {
	base := m.config.BaseDir
	if !antigravityLogoutPathSafe(base, filepath.Join(cfg.home, antigravityAppDataDirName)) {
		return nil
	}
	stamp := antigravityStatusStamp(cfg.home, id, cfg)
	m.mu.Lock()
	cached := m.quotas[id]
	m.mu.Unlock()
	if cached.stamp != stamp || time.Since(cached.checked) > 5*time.Minute {
		cached = quotaCache{}
	}
	if !active || time.Since(cached.checked) < 30*time.Second || ctx.Err() != nil {
		return cached.value
	}
	lock := m.antigravityProbeLock(id)
	if !lock.TryLock() {
		return cached.value
	}
	defer lock.Unlock()
	state := m.controls()
	state.mu.Lock()
	flow := state.auth[id]
	busy := flow != nil && !flow.done
	state.mu.Unlock()
	if busy {
		return nil
	}
	current := func() bool {
		if m.controlConfig().Instances == nil {
			return true
		}
		_, fresh, err := m.controlInstance(ctx, id, "refresh")
		return err == nil && fresh.enabled && fresh.driver == "antigravity" && len(fresh.args) == 0 && fresh.home == cfg.home && antigravityStatusStamp(fresh.home, id, fresh) == stamp
	}
	if !current() {
		return nil
	}
	// Hosts may provision a newer official CLI solely for quota reads while
	// keeping older chat sessions pinned to the user's chosen installation.
	if !quotaSupported(version) {
		helper := filepath.Join(base, "provider-managed", "usage", antigravityBinaryName())
		if st, err := os.Lstat(helper); err == nil && st.Mode().IsRegular() {
			cfg.binary = helper
		}
	}
	windows, reason := probeQuota(ctx, base, id, cfg)
	if ctx.Err() != nil || !current() {
		return nil
	}
	now := time.Now().UTC()
	v := map[string]any{"checkedAt": now.Format(time.RFC3339Nano), "windows": windows}
	if reason != "" {
		v["windows"] = []any{}
		v["unavailable"] = map[string]any{"reason": reason}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.quotas == nil {
		m.quotas = make(map[string]quotaCache)
	}
	m.quotas[id] = quotaCache{stamp, now, v}
	for listener := range m.statusListeners {
		select {
		case listener <- struct{}{}:
		default:
		}
	}
	return v
}
