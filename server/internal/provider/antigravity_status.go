package provider

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

func (m *Manager) antigravityProbeLock(id string) *sync.Mutex {
	v, _ := m.antigravityProbes.LoadOrStore(id, new(sync.Mutex))
	return v.(*sync.Mutex)
}

// CLI 1.5 may keep the sign-in entirely outside the profile. This is display
// evidence, never a secret or permission to use an account. Only a successful
// scoped ACP session or an explicit login-required response can write it.
func antigravityStatusPath(profile string) string {
	return filepath.Join(profile, antigravityAppDataDirName, "t3lite-acp-status")
}

func antigravityStatusStamp(profile, id string, cfg instanceConfig) string {
	h := sha256.New()
	fmt.Fprintf(h, "%q %q %q %q", profile, id, cfg.binary, antigravityConfiguredAuthMethod(cfg))
	for _, p := range []string{antigravityTokenPath(profile), antigravityCLITokenPath(profile)} {
		if st, err := os.Lstat(p); err == nil {
			fmt.Fprintf(h, " %q %d %d", filepath.Base(p), st.ModTime().UnixNano(), st.Size())
		}
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

func antigravityLastStatus(profile, id string, cfg instanceConfig) string {
	path := antigravityStatusPath(profile)
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() > 128 || time.Since(st.ModTime()) > 24*time.Hour {
		return "unknown"
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "unknown"
	}
	stamp := antigravityStatusStamp(profile, id, cfg)
	for _, status := range []string{"authenticated", "unauthenticated"} {
		if string(b) == stamp+" "+status {
			return status
		}
	}
	return "unknown"
}

func saveAntigravityStatus(profile, id string, cfg instanceConfig, status string) error {
	path := antigravityStatusPath(profile)
	f, err := os.CreateTemp(filepath.Dir(path), ".acp-status-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(antigravityStatusStamp(profile, id, cfg) + " " + status)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}

// Keep explicit refreshes separate from passive catalog reads. Never auto-start
// an OAuth challenge on refresh or send a prompt to test a login.
func (m *Manager) refreshAntigravity(ctx context.Context, id string, cfg instanceConfig) ([]acpModelInfo, error) {
	lock := m.antigravityProbeLock(id)
	if !lock.TryLock() {
		return nil, errors.New("Antigravity profile is busy")
	}
	defer lock.Unlock()
	s := m.controls()
	s.mu.Lock()
	flow := s.auth[id]
	busy := flow != nil && !flow.done
	s.mu.Unlock()
	if busy {
		return nil, errors.New("Antigravity sign-in pending")
	}
	if m.controlConfig().Instances != nil {
		_, fresh, err := m.controlInstance(ctx, id, "refresh")
		if err != nil || !fresh.enabled || fresh.driver != "antigravity" || fresh.home != cfg.home || fresh.binary != cfg.binary || antigravityConfiguredAuthMethod(fresh) != antigravityConfiguredAuthMethod(cfg) {
			return nil, errors.New("Antigravity profile changed")
		}
	}
	before := antigravityPassiveAuth(m.config.BaseDir, id, cfg)["status"]
	models, err := probeAntigravityModels(ctx, m.config.BaseDir, id, cfg)
	after := antigravityPassiveAuth(m.config.BaseDir, id, cfg)["status"]
	if before != after {
		m.mu.Lock()
		delete(m.catalog, id)
		for listener := range m.statusListeners {
			select {
			case listener <- struct{}{}:
			default:
			}
		}
		m.mu.Unlock()
	}
	return models, err
}

// SubscribeProviderStatus wakes config streams when a background verification
// changes account state without a settings write. Never send profile data here.
func (m *Manager) SubscribeProviderStatus() (<-chan struct{}, func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.statusListeners == nil {
		m.statusListeners = make(map[chan struct{}]struct{})
	}
	ch := make(chan struct{}, 1)
	m.statusListeners[ch] = struct{}{}
	return ch, func() { m.mu.Lock(); delete(m.statusListeners, ch); m.mu.Unlock() }
}
