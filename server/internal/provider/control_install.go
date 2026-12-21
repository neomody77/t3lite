package provider

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

func (m *Manager) ensureManaged(path string) error {
	root := m.managedRoot()
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return os.ErrPermission
	}
	paths := []string{root}
	if rel != "." {
		current := root
		for _, part := range strings.Split(rel, string(os.PathSeparator)) {
			current = filepath.Join(current, part)
			paths = append(paths, current)
		}
	}
	for _, directory := range paths {
		info, err := os.Lstat(directory)
		if os.IsNotExist(err) {
			if err = os.Mkdir(directory, 0700); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return os.ErrPermission
		}
	}
	return nil
}
func (m *Manager) inspectInstall(ctx context.Context, id string, cfg instanceConfig) map[string]any {
	state := installState(cfg.driver)
	var (
		version string
		err     error
	)
	if cfg.driver == "antigravity" {
		version, err = m.probeAntigravityControlVersion(ctx, id, cfg)
	} else {
		version, err = m.probeControl(ctx, controlCommand(cfg, m.config.BaseDir, "--version"))
	}
	if err != nil {
		return state
	}
	parsed := versionPattern.FindString(version)
	if parsed == "" {
		state["message"] = "The configured executable did not report a recognizable CLI version."
		return state
	}
	state["version"] = parsed
	state["installedVersion"] = parsed
	state["executablePath"] = cfg.binary
	state["source"] = "local"
	if _, ok := m.installationDirectory(id, cfg); ok {
		state["source"] = "managed"
		state["canRemove"] = true
	}
	return state
}
func (m *Manager) installationDirectory(id string, cfg instanceConfig) (string, bool) {
	if !m.ownedPath(cfg.binary) {
		return "", false
	}
	root := filepath.Join(m.managedRoot(), "installations", id)
	for current := filepath.Dir(cfg.binary); current != root && current != filepath.Dir(current); current = filepath.Dir(current) {
		rel, err := filepath.Rel(root, current)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
			return "", false
		}
		bytes, err := os.ReadFile(filepath.Join(current, ".t3lite-install.json"))
		if err != nil {
			continue
		}
		var marker map[string]any
		if json.Unmarshal(bytes, &marker) != nil || marker["instanceId"] != id || marker["driver"] != cfg.driver || marker["executablePath"] != cfg.binary {
			return "", false
		}
		return current, true
	}
	return "", false
}
func hasManagedInstaller(driver string) bool {
	switch driver {
	case "claudeAgent", "codex", "antigravity", "pi":
		return true
	default:
		return false
	}
}

func (m *Manager) startInstall(ctx context.Context, id string, instance map[string]any, cfg instanceConfig) (map[string]any, error) {
	if !hasManagedInstaller(cfg.driver) {
		return nil, setupFailure(id, "install", "Install this CLI with its vendor installer or configure binaryPath.")
	}
	state := m.inspectInstall(ctx, id, cfg)
	if state["installedVersion"] != nil {
		state["phase"] = "succeeded"
		state["message"] = "The configured CLI is already installed."
		return state, nil
	}
	if m.controlConfig().UpdateInstance == nil {
		return nil, setupFailure(id, "install", "Installing a managed CLI requires a host UpdateInstance hook.")
	}
	s := m.controls()
	s.startMu.Lock()
	defer s.startMu.Unlock()
	s.mu.Lock()
	if active := s.install[id]; active != nil && !active.done {
		s.mu.Unlock()
		return nil, setupFailure(id, "install", "An installation is already in progress for this instance.")
	}
	s.mu.Unlock()
	operationID := newControlID()
	directory := filepath.Join(m.managedRoot(), "installations", id, operationID)
	if err := m.ensureManaged(directory); err != nil {
		return nil, setupFailure(id, "install", "The managed installation directory is not writable or contains a symlink.")
	}
	if cfg.driver == "antigravity" {
		return m.startAntigravityInstall(id, instance, cfg, state, operationID, directory)
	}
	executableName, packageName := "claude", "@anthropic-ai/claude-code"
	switch cfg.driver {
	case "codex":
		executableName, packageName = "codex", "@openai/codex"
	case "pi":
		executableName, packageName = "pi", "@earendil-works/pi-coding-agent"
	}
	binary := filepath.Join(directory, "node_modules", ".bin", executableName)
	state["phase"] = "downloading"
	state["operationId"] = operationID
	state["source"] = "managed"
	state["executablePath"] = binary
	flow := &controlFlow{id: operationID, state: state, cfg: cfg, instance: instance}
	taskCtx, cancel, release, err := m.controlTask()
	if err != nil {
		return nil, setupFailure(id, "install", "Provider manager is closed.")
	}
	flow.cancel = cancel
	command := ControlCommand{Binary: "npm", Cwd: directory, Args: []string{"install", "--prefix", directory, "--no-audit", "--no-fund", packageName}, Environment: cfg.env}
	s.mu.Lock()
	s.install[id] = flow
	s.publish("install:"+id, state)
	s.mu.Unlock()
	process, err := m.launchControl(taskCtx, command, func(bytes []byte) {})
	if err != nil {
		release()
		s.mu.Lock()
		flow.done = true
		state["phase"] = "failed"
		state["message"] = "The owning package installer could not be started."
		s.publish("install:"+id, state)
		s.mu.Unlock()
		return nil, setupFailure(id, "install", "The owning package installer could not be started.")
	}
	s.mu.Lock()
	flow.process = process
	initial := publicMap(state)
	s.mu.Unlock()
	go func() {
		defer release()
		defer process.Close()
		err := process.Wait()
		if taskCtx.Err() != nil {
			m.finishInstall(id, flow, "cancelled", "Installation was cancelled.")
			return
		}
		if err != nil {
			m.finishInstall(id, flow, "failed", "The managed package installation failed.")
			return
		}
		s.mu.Lock()
		if flow.done {
			s.mu.Unlock()
			return
		}
		state["phase"] = "verifying"
		s.publish("install:"+id, state)
		s.mu.Unlock()
		next := deepMerge(nil, instance)
		config := cloneMap(obj(next["config"]))
		config["binaryPath"] = binary
		next["config"] = config
		nextCfg, err := m.resolve(id, next)
		if err != nil {
			m.finishInstall(id, flow, "failed", "The installed CLI configuration could not be resolved.")
			return
		}
		output, err := m.probeControl(taskCtx, controlCommand(nextCfg, m.config.BaseDir, "--version"))
		version := versionPattern.FindString(output)
		if err != nil || version == "" {
			m.finishInstall(id, flow, "failed", "The managed executable did not pass its version check.")
			return
		}
		marker, _ := json.Marshal(map[string]any{"instanceId": id, "driver": cfg.driver, "executablePath": binary})
		if err = os.WriteFile(filepath.Join(directory, ".t3lite-install.json"), marker, 0600); err != nil {
			m.finishInstall(id, flow, "failed", "The installation ownership record could not be written.")
			return
		}
		if err = m.saveInstance(taskCtx, id, next); err != nil {
			m.finishInstall(id, flow, "failed", "The installed executable could not be saved to provider settings.")
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if flow.done {
			return
		}
		flow.done = true
		state["phase"] = "succeeded"
		state["version"] = version
		state["installedVersion"] = version
		state["canRemove"] = true
		state["message"] = nil
		s.publish("install:"+id, state)
	}()
	return initial, nil
}
func (m *Manager) finishInstall(id string, flow *controlFlow, phase, message string) {
	s := m.controls()
	s.mu.Lock()
	defer s.mu.Unlock()
	if flow.done {
		return
	}
	flow.done = true
	flow.state["phase"] = phase
	flow.state["message"] = message
	s.publish("install:"+id, flow.state)
}
func (m *Manager) cancelInstall(id, operationID string) (map[string]any, error) {
	s := m.controls()
	s.mu.Lock()
	defer s.mu.Unlock()
	flow := s.install[id]
	if flow == nil || flow.id != operationID {
		return nil, setupFailure(id, "cancelInstall", "The installation operation is no longer available.")
	}
	if !flow.done {
		flow.done = true
		if flow.cancel != nil {
			flow.cancel()
		}
		flow.state["phase"] = "cancelled"
		flow.state["message"] = "Installation was cancelled."
		s.publish("install:"+id, flow.state)
	}
	return publicMap(flow.state), nil
}
func (m *Manager) removeInstall(ctx context.Context, id string, instance map[string]any, cfg instanceConfig) (map[string]any, error) {
	s := m.controls()
	s.mu.Lock()
	flow := s.install[id]
	if flow != nil && !flow.done {
		s.mu.Unlock()
		return nil, setupFailure(id, "removeInstall", "Cancel the active installation before removing its files.")
	}
	s.mu.Unlock()
	directory, owned := m.installationDirectory(id, cfg)
	if !owned {
		return nil, setupFailure(id, "removeInstall", "The configured executable is not owned by this manager; no CLI files were removed.")
	}
	// Updating routing first prevents a concurrently started run using removed files.
	next := deepMerge(nil, instance)
	config := cloneMap(obj(next["config"]))
	delete(config, "binaryPath")
	next["config"] = config
	if err := m.saveInstance(ctx, id, next); err != nil {
		return nil, safeControlError(id, "removeInstall", err)
	}
	if !m.ownedPath(directory) {
		return nil, setupFailure(id, "removeInstall", "Installation ownership changed; no files were removed.")
	}
	if err := os.RemoveAll(directory); err != nil {
		return nil, setupFailure(id, "removeInstall", "The managed installation could not be removed.")
	}
	state := installState(cfg.driver)
	s.mu.Lock()
	s.install[id] = &controlFlow{state: state, done: true}
	s.publish("install:"+id, state)
	s.mu.Unlock()
	return state, nil
}

func (m *Manager) startAntigravityInstall(id string, instance map[string]any, cfg instanceConfig, state map[string]any, operationID, directory string) (map[string]any, error) {
	binDir := filepath.Join(directory, "bin")
	binary := filepath.Join(binDir, antigravityBinaryName())
	state["phase"] = "downloading"
	state["operationId"] = operationID
	state["source"] = "managed"
	state["executablePath"] = binary
	flow := &controlFlow{id: operationID, state: state, cfg: cfg, instance: instance}
	taskCtx, cancel, release, err := m.controlTask()
	if err != nil {
		return nil, setupFailure(id, "install", "Provider manager is closed.")
	}
	flow.cancel = cancel
	s := m.controls()
	s.mu.Lock()
	s.install[id] = flow
	s.publish("install:"+id, state)
	initial := publicMap(state)
	s.mu.Unlock()

	go func() {
		defer release()
		installedBin, err := m.installAntigravityIntoDir(taskCtx, binDir, func(phase, msg string, downloaded, total int64) {
			s.mu.Lock()
			defer s.mu.Unlock()
			if flow.done {
				return
			}
			mappedPhase := "downloading"
			switch phase {
			case "extracting":
				mappedPhase = "extracting"
			case "installing":
				mappedPhase = "verifying"
			}
			state["phase"] = mappedPhase
			state["message"] = msg
			if downloaded >= 0 {
				state["downloadedBytes"] = downloaded
			}
			if total > 0 {
				state["totalBytes"] = total
			}
			s.publish("install:"+id, state)
		})
		if taskCtx.Err() != nil {
			m.finishInstall(id, flow, "cancelled", "Installation was cancelled.")
			return
		}
		if err != nil {
			m.finishInstall(id, flow, "failed", "The managed Antigravity installation failed: "+err.Error())
			return
		}

		s.mu.Lock()
		if flow.done {
			s.mu.Unlock()
			return
		}
		state["phase"] = "verifying"
		state["executablePath"] = installedBin
		state["message"] = "Verifying Antigravity CLI"
		s.publish("install:"+id, state)
		s.mu.Unlock()

		next := deepMerge(nil, instance)
		config := cloneMap(obj(next["config"]))
		config["binaryPath"] = installedBin
		next["config"] = config
		nextCfg, err := m.resolve(id, next)
		if err != nil {
			m.finishInstall(id, flow, "failed", "The installed CLI configuration could not be resolved.")
			return
		}
		output, err := m.probeAntigravityControlVersion(taskCtx, id, nextCfg)
		version := versionPattern.FindString(output)
		if err != nil || version == "" {
			m.finishInstall(id, flow, "failed", "The managed executable did not pass its version check.")
			return
		}
		marker, _ := json.Marshal(map[string]any{
			"instanceId":     id,
			"driver":         cfg.driver,
			"executablePath": installedBin,
		})
		if err = os.WriteFile(filepath.Join(directory, ".t3lite-install.json"), marker, 0o600); err != nil {
			m.finishInstall(id, flow, "failed", "The installation ownership record could not be written.")
			return
		}
		if err = m.saveInstance(taskCtx, id, next); err != nil {
			m.finishInstall(id, flow, "failed", "The installed executable could not be saved to provider settings.")
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if flow.done {
			return
		}
		flow.done = true
		state["phase"] = "succeeded"
		state["version"] = version
		state["installedVersion"] = version
		state["canRemove"] = true
		state["message"] = nil
		s.publish("install:"+id, state)
	}()
	return initial, nil
}
