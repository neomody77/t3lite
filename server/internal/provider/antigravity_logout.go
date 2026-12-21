package provider

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Called after draining OAuth and while holding the instance's probe lock.
func (m *Manager) logoutAntigravity(ctx context.Context, id string, original instanceConfig) (instanceConfig, error) {
	instance, cfg, err := m.controlInstance(ctx, id, "logout")
	if err != nil {
		return cfg, err
	}
	if cfg.driver != original.driver || cfg.home != original.home {
		return cfg, setupFailure(id, "logout", "The provider profile changed. Refresh before signing out.")
	}
	apiKey := antigravityConfiguredAuthMethod(cfg) != "oauth-personal" && antigravityHasConfiguredAPIKey(cfg)
	if cfg.home == "" && !apiKey {
		return cfg, setupFailure(id, "logout", "A managed Antigravity home is required for OAuth logout.")
	}
	if m.controlConfig().UpdateInstance == nil && (apiKey || antigravityConfiguredAuthMethod(cfg) != "") {
		return cfg, setupFailure(id, "logout", "The host cannot save Antigravity account changes.")
	}
	profile := antigravityProfileDir(m.config.BaseDir, id, cfg.home)
	// Also guard the app-data directory and the default API-key cache path:
	// a symlink there could redirect local sign-out to another home.
	data := filepath.Join(profile, antigravityAppDataDirName)
	if !antigravityLogoutPathSafe(m.config.BaseDir, data) {
		return cfg, setupFailure(id, "logout", "The Antigravity profile directory is unsafe or inaccessible.")
	}
	if !apiKey && !antigravityHasStoredToken(profile) {
		if err := logoutAntigravityACP(ctx, m.config.BaseDir, id, cfg); err != nil {
			return cfg, err
		}
	}
	m.mu.Lock()
	delete(m.catalog, id)
	delete(m.quotas, id)
	m.mu.Unlock()
	if err := removeAntigravityAuth(m.config.BaseDir, id, cfg); err != nil {
		return cfg, setupFailure(id, "logout", "The managed Antigravity credentials could not be removed.")
	}
	if m.controlConfig().UpdateInstance == nil {
		return cfg, nil
	}
	fresh := deepMerge(nil, instance)
	m.clearAntigravityInstanceAuth(fresh)
	if err := m.saveInstance(ctx, id, fresh); err != nil {
		return cfg, err
	}
	return m.resolve(id, fresh)
}

func antigravityLogoutPathSafe(baseDir, data string) bool {
	rel, err := filepath.Rel(baseDir, data)
	if err != nil || !filepath.IsLocal(rel) {
		return false
	}
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		baseDir = filepath.Join(baseDir, part)
		info, err := os.Lstat(baseDir)
		if errors.Is(err, os.ErrNotExist) {
			return true
		}
		if err != nil || !info.IsDir() {
			return false
		}
	}
	return true
}

func logoutAntigravityACP(ctx context.Context, baseDir, id string, cfg instanceConfig) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	prepared, profile, cleanup, err := setupAntigravityRuntime(baseDir, id, cfg, false)
	if err != nil {
		return err
	}
	defer cleanup()
	// Additional launch arguments could redirect logout to another profile.
	prepared.args = nil
	cwd := filepath.Join(baseDir, "userdata", "antigravity-tmp")
	s, err := initializeACP(ctx, prepared, cwd, antigravityFlavor(profile), "approval-required", nil, nil)
	if err != nil {
		return err
	}
	defer s.p.close()
	defer s.p.cancelProcess()
	if !s.setup.SupportsLogout {
		return setupFailure(id, "logout", "This Antigravity CLI does not advertise ACP logout. Update the CLI and try again.")
	}
	_, err = s.call("logout", map[string]any{})
	return err
}
