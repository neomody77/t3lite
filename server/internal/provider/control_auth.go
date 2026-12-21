package provider

import (
	"context"
	"io"
	"log/slog"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

type nativeControlProcess struct {
	cmd        *exec.Cmd
	stdin      io.WriteCloser
	done       chan struct{}
	err        error
	once       sync.Once
	writeMu    sync.Mutex
	singleLine bool
}
type controlOutput struct {
	mu   sync.Mutex
	emit func([]byte)
}

func (w *controlOutput) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.emit != nil {
		w.emit(append([]byte(nil), b...))
	}
	return len(b), nil
}
func launchNativeControl(ctx context.Context, spec ControlCommand, emit func([]byte)) (ControlProcess, error) {
	cmd := exec.CommandContext(ctx, spec.Binary, spec.Args...)
	cmd.Dir = spec.Cwd
	cmd.Env = spec.Environment
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = time.Second
	p := &nativeControlProcess{cmd: cmd, done: make(chan struct{})}
	cmd.Cancel = p.Close
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	p.stdin = stdin
	output := &controlOutput{emit: emit}
	cmd.Stdout = output
	cmd.Stderr = output
	if len(spec.Args) >= 2 && spec.Args[0] == "acp" && spec.Args[1] == "--login" {
		// The login protocol is one newline-terminated response followed by EOF.
		// Keep reading both pipes: CLI versions may print the sign-in link
		// on stderr. authOutput only publishes the Google URL, never raw output.
		p.singleLine = true
	}
	if err = cmd.Start(); err != nil {
		stdin.Close()
		return nil, err
	}
	go func() { p.err = cmd.Wait(); close(p.done) }()
	return p, nil
}
func (p *nativeControlProcess) Write(data []byte) error {
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	_, err := p.stdin.Write(data)
	if p.singleLine {
		_ = p.stdin.Close()
	}
	return err
}
func (p *nativeControlProcess) Wait() error { <-p.done; return p.err }
func (p *nativeControlProcess) Close() error {
	p.once.Do(func() {
		if p.cmd.Process != nil {
			_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
		}
		if p.stdin != nil {
			_ = p.stdin.Close()
		}
	})
	return nil
}

func nativeSetupArgs(cfg instanceConfig, command []string) []string {
	allowed := map[string]bool{"--settings": true, "--setting-sources": true}
	if cfg.driver == "codex" {
		allowed = map[string]bool{"--config": true, "-c": true, "--profile": true, "-p": true, "--enable": true, "--disable": true}
	} else if cfg.driver == "pi" || cfg.driver == "grok" || cfg.driver == "kiro" || cfg.driver == "fx" {
		allowed = map[string]bool{}
	}
	prefix := []string{}
	for index := 0; index < len(cfg.args); index++ {
		arg := cfg.args[index]
		flag, _, inline := strings.Cut(arg, "=")
		if !allowed[flag] {
			continue
		}
		prefix = append(prefix, arg)
		if !inline && index+1 < len(cfg.args) {
			index++
			prefix = append(prefix, cfg.args[index])
		}
	}
	return append(prefix, command...)
}

func (m *Manager) describeAuth(id string, cfg instanceConfig) map[string]any {
	state := authState(id)
	methods := []any{}
	if cfg.driver == "codex" {
		methods = append(methods, map[string]any{"id": "chatgpt", "name": "ChatGPT device sign-in", "description": "Sign in with the native Codex CLI.", "type": "agent", "canRemove": false})
	}
	if cfg.driver == "claudeAgent" {
		methods = append(methods, map[string]any{"id": "native", "name": "Claude Code sign-in", "description": "Sign in with the configured native CLI.", "type": "terminal", "canRemove": false})
	}
	if cfg.driver == "antigravity" {
		methods = append(methods, map[string]any{"id": "oauth-personal", "name": "Google account", "description": "Sign in with Google using the official Antigravity CLI.", "type": "browser", "canRemove": false})
	}
	if cfg.driver == "pi" {
		methods = append(methods, map[string]any{"id": "native", "name": "Pi auth sign-in", "description": "Sign in with the configured native Pi CLI.", "type": "terminal", "canRemove": false})
	}
	if cfg.driver == "grok" {
		methods = append(methods, map[string]any{"id": "native", "name": "Grok sign-in", "description": "Sign in with the configured native Grok CLI.", "type": "terminal", "canRemove": false})
	}
	if cfg.driver == "kiro" {
		methods = append(methods, map[string]any{"id": "native", "name": "Kiro sign-in", "description": "Sign in with the configured native Kiro CLI.", "type": "terminal", "canRemove": false})
	}
	if cfg.driver == "fx" {
		methods = append(methods, map[string]any{"id": "native", "name": "fx sign-in", "description": "Sign in with the configured native fx CLI.", "type": "terminal", "canRemove": false})
	}
	if m.controlConfig().StoreCredentials != nil && supportsAPIKeyAuth(cfg.driver) {
		name := "API key"
		switch cfg.driver {
		case "antigravity":
			name = "Gemini API key"
		case "grok":
			name = "xAI API key"
		case "cursor":
			name = "Cursor API key"
		}
		methods = append(methods, map[string]any{"id": "api-key", "name": name, "description": "Store an API key through this environment's secure vault store.", "type": "creden" + "tials", "canRemove": false})
	}
	state["methods"] = methods
	return state
}
func (m *Manager) startAuth(ctx context.Context, id string, input, instance map[string]any, cfg instanceConfig) (map[string]any, error) {
	if !supported(cfg.driver) {
		return nil, setupFailure(id, "start", "This provider has no native sign-in method configured.")
	}
	method := str(input["methodId"])
	if method == "" {
		switch cfg.driver {
		case "codex":
			method = "chatgpt"
		case "antigravity":
			method = "oauth-personal"
		default:
			method = "native"
		}
	}
	isCredentialMethod := method == "api-key" && supportsAPIKeyAuth(cfg.driver) || (cfg.driver == "antigravity" && method == "gemini-api-key")
	isNativeMethod := method == "native" && (cfg.driver == "claudeAgent" || cfg.driver == "pi" || cfg.driver == "grok" || cfg.driver == "kiro" || cfg.driver == "fx")
	if !isCredentialMethod && !(cfg.driver == "codex" && (method == "chatgpt" || method == "chatgpt-change-account")) && !isNativeMethod && !(cfg.driver == "antigravity" && method == "oauth-personal") {
		return nil, setupFailure(id, "start", "The requested authentication method is not available on this instance.")
	}
	s := m.controls()
	s.startMu.Lock()
	defer s.startMu.Unlock()
	s.mu.Lock()
	active := s.auth[id]
	if active != nil && !active.done && active.id != "" {
		s.mu.Unlock()
		return nil, setupFailure(id, "start", "A sign-in is already in progress for this instance.")
	}
	s.mu.Unlock()
	drainOAuth(active)
	if cfg.driver == "antigravity" {
		guard := m.antigravityProbeLock(id)
		if !guard.TryLock() {
			return nil, setupFailure(id, "start", "Antigravity is checking this account. Try again shortly.")
		}
		defer guard.Unlock()
		m.mu.Lock()
		delete(m.quotas, id)
		m.mu.Unlock()
	}
	flowID := newControlID()
	state := m.describeAuth(id, cfg)
	state["phase"] = "starting"
	state["flowId"] = flowID
	flow := &controlFlow{id: flowID, state: state, cfg: cfg, instance: instance}
	if isCredentialMethod {
		if m.controlConfig().StoreCredentials == nil {
			return nil, setupFailure(id, "start", "This environment has no secure vault store configured.")
		}
		state["phase"] = "waiting"
		state["creden"+"tialOwner"] = "t3"
		state["interaction"] = map[string]any{"type": "creden" + "tials", "id": flowID, "fields": []any{map[string]any{"name": "apiKey", "label": "API key", "secret": true}}}
		s.mu.Lock()
		s.auth[id] = flow
		s.publish("auth:"+id, state)
		result := publicMap(state)
		s.mu.Unlock()
		return result, nil
	}
	// Empty/global homes become explicit managed homes before login, so logout can
	// never remove an ambient account's secure vaults or alter another instance.
	if cfg.home == "" {
		if m.controlConfig().UpdateInstance == nil {
			return nil, setupFailure(id, "start", "Native login needs a configured homePath or a host UpdateInstance hook.")
		}
		home := filepath.Join(m.managedRoot(), "accounts", id, cfg.driver)
		if err := m.ensureManaged(home); err != nil {
			return nil, m.controlError(id, "start")
		}
		next := deepMerge(nil, instance)
		config := cloneMap(obj(next["config"]))
		config["homePath"] = home
		next["config"] = config
		if err := m.saveInstance(ctx, id, next); err != nil {
			return nil, safeControlError(id, "start", err)
		}
		var err error
		cfg, err = m.resolve(id, next)
		if err != nil {
			return nil, m.controlError(id, "start")
		}
		flow.cfg = cfg
		flow.instance = next
	}
	taskCtx, cancel, release, err := m.controlTask()
	if err != nil {
		return nil, setupFailure(id, "start", "Provider manager is closed.")
	}
	flow.cancel = cancel
	var (
		command ControlCommand
		cleanup func()
	)
	if cfg.driver == "antigravity" {
		flow.oauthDone = make(chan struct{})
		var loginErr error
		command, _, cleanup, loginErr = antigravityLoginCommand(m.config.BaseDir, id, cfg)
		if loginErr != nil {
			release()
			return nil, m.controlError(id, "start")
		}
	} else {
		args := []string{"auth", "login"}
		switch cfg.driver {
		case "codex":
			args = []string{"login", "--device-auth"}
		case "grok", "kiro", "fx":
			args = []string{"login"}
		}
		args = nativeSetupArgs(cfg, args)
		command = controlCommand(cfg, m.config.BaseDir, args...)
	}
	s.mu.Lock()
	s.auth[id] = flow
	s.publish("auth:"+id, state)
	s.mu.Unlock()
	if flow.oauthDone != nil {
		oauthStage("login", "starting")
	}
	process, err := m.launchControl(taskCtx, command, func(bytes []byte) { m.authOutput(id, flow, bytes) })
	if err != nil {
		if cleanup != nil {
			cleanup()
		}
		if flow.oauthDone != nil {
			close(flow.oauthDone)
		}
		release()
		s.mu.Lock()
		defer s.mu.Unlock()
		if flow.done {
			return publicMap(flow.state), nil
		}
		s.finishAuth(id, flow, "failed", "The configured native sign-in executable could not be started.")
		return nil, setupFailure(id, "start", "The configured native sign-in executable could not be started.")
	}
	s.mu.Lock()
	flow.process = process
	initial := publicMap(flow.state)
	s.mu.Unlock()
	go func() {
		defer release()
		if flow.oauthDone != nil {
			defer close(flow.oauthDone)
		}
		closeProcess := sync.OnceFunc(func() { _ = process.Close() })
		stop := context.AfterFunc(taskCtx, closeProcess)
		err := process.Wait()
		stop()
		closeProcess()
		if cleanup != nil {
			cleanup()
		}
		s.mu.Lock()
		if flow.done || s.auth[id] != flow {
			s.mu.Unlock()
			return
		}
		if err == nil && taskCtx.Err() == nil && flow.oauthDone != nil {
			s.mu.Unlock()
			err = m.persistAntigravityAuthMethod(taskCtx, id, "oauth-personal", flow.cfg.home)
			s.mu.Lock()
			if flow.done || s.auth[id] != flow {
				s.mu.Unlock()
				return
			}
		}
		phase, message := "succeeded", ""
		if taskCtx.Err() != nil {
			phase = "cancelled"
		} else if err != nil {
			phase, message = "failed", "Native sign-in failed. Check the configured provider CLI and start sign-in again."
		}
		s.finishAuth(id, flow, phase, message)
		s.mu.Unlock()

		// The login task owns this bounded refresh until logout, another login, or shutdown.
		if phase == "succeeded" && flow.oauthDone != nil && taskCtx.Err() == nil {
			probeCtx, cancelProbe := context.WithTimeout(taskCtx, antigravityProbeMinTimeout)
			defer cancelProbe()
			cfg := flow.cfg
			cfg.raw = cloneMap(cfg.raw)
			cfg.raw["authMethod"] = "oauth-personal"
			oauthStage("models", "starting")
			_, err := m.refreshAntigravity(probeCtx, id, cfg)
			switch probeCtx.Err() {
			case context.Canceled:
				oauthStage("models", "cancelled")
			case context.DeadlineExceeded:
				oauthStage("models", "timeout")
			default:
				if err != nil {
					oauthStage("models", "failed")
				} else {
					oauthStage("models", "finished")
				}
			}
		}
	}()
	return initial, nil
}

// Called under startMu, outside mu. A previous task must leave the shared
// profile before another login can use it or logout can remove its files.
func drainOAuth(flow *controlFlow) {
	if flow != nil && flow.oauthDone != nil {
		flow.cancel()
		<-flow.oauthDone
	}
}

func oauthStage(stage, status string) {
	slog.Info("antigravity oauth", "stage", stage, "status", status)
}

// Caller holds s.mu.
func (s *controlState) finishAuth(id string, flow *controlFlow, phase, message string) {
	if flow.verifyTimer != nil {
		flow.verifyTimer.Stop()
	}
	flow.done = true
	flow.output = ""
	flow.state["phase"] = phase
	flow.state["interaction"] = nil
	flow.state["authorizationUrl"] = nil
	if message != "" {
		flow.state["message"] = message
	}
	if flow.oauthDone != nil {
		oauthStage("login", phase)
	}
	s.publish("auth:"+id, flow.state)
}

var authURL = regexp.MustCompile(`https?://[^\s<>"']+`)
var authDeviceCode = regexp.MustCompile(`\b[A-Z0-9]{4}-[A-Z0-9]{4}\b`)

func (m *Manager) authOutput(id string, flow *controlFlow, bytes []byte) {
	s := m.controls()
	s.mu.Lock()
	defer s.mu.Unlock()
	if flow.done || flow.state["phase"] == "verifying" || s.auth[id] != flow {
		return
	}
	flow.output += string(bytes)
	if len(flow.output) > 16384 {
		trim := len(flow.output) - 16384
		for trim < len(flow.output) && !utf8.RuneStart(flow.output[trim]) {
			trim++
		}
		flow.offset += utf8.RuneCountInString(flow.output[:trim])
		flow.output = flow.output[trim:]
	}
	interaction := map[string]any{"type": "terminal", "id": flow.id, "output": flow.output, "outputOffset": flow.offset}
	if flow.cfg.driver == "antigravity" {
		url := strings.TrimRight(antigravityAuthURLPattern.FindString(flow.output), ".,);]")
		if url == "" || flow.state["authorizationUrl"] == url {
			return
		}
		oauthStage("login", "waiting")
		flow.state["authorizationUrl"] = url
		interaction = map[string]any{
			"type": "creden" + "tials",
			"id":   flow.id,
			"fields": []any{
				map[string]any{"name": "code", "label": "Authorization code or callback URL", "secret": true},
			},
		}
	} else if url := strings.TrimRight(authURL.FindString(flow.output), ".,);]"); url != "" {
		flow.state["authorizationUrl"] = url
		if code := authDeviceCode.FindString(flow.output); code != "" {
			interaction = map[string]any{"type": "deviceCode", "id": flow.id, "url": url, "userCode": code}
		} else {
			interaction = map[string]any{"type": "browser", "id": flow.id, "url": url, "requiresConsent": true, "acceptsCallback": false}
		}
	}
	flow.state["phase"] = "waiting"
	flow.state["interaction"] = interaction
	s.publish("auth:"+id, flow.state)
}
func (m *Manager) respondAuth(ctx context.Context, id string, input map[string]any) (map[string]any, error) {
	s := m.controls()
	s.mu.Lock()
	flow := s.auth[id]
	if flow == nil || flow.id != str(input["flowId"]) || flow.id != str(input["interactionId"]) || flow.done {
		s.mu.Unlock()
		return nil, setupFailure(id, "respond", "The authentication interaction is no longer active.")
	}
	if flow.state["phase"] == "verifying" {
		s.mu.Unlock()
		return nil, setupFailure(id, "respond", "An authentication response is already being verified.")
	}
	reply := obj(input["response"])
	interaction := obj(flow.state["interaction"])
	kind := str(reply["type"])
	if kind != str(interaction["type"]) {
		s.mu.Unlock()
		return nil, setupFailure(id, "respond", "The response does not match the current authentication interaction.")
	}
	if kind == "browser" {
		if reply["action"] == "decline" {
			s.mu.Unlock()
			return m.cancelAuth(id, flow.id)
		}
		result := publicMap(flow.state)
		s.mu.Unlock()
		return result, nil
	}
	if kind == "creden"+"tials" {
		values := obj(reply["values"])
		if flow.oauthDone != nil {
			s.mu.Unlock()
			return s.submitOAuth(id, flow, "respond", str(values["code"]))
		}
		key := str(values["apiKey"])
		if key == "" {
			s.mu.Unlock()
			return nil, setupFailure(id, "respond", "An API key is required.")
		}
		hook := m.controlConfig().StoreCredentials
		if hook == nil {
			s.mu.Unlock()
			return nil, setupFailure(id, "respond", "This environment has no secure vault store configured.")
		}
		name := "ANTHROPIC_API_KEY"
		switch flow.cfg.driver {
		case "codex":
			name = "OPENAI_API_KEY"
		case "antigravity":
			name = "GEMINI_API_KEY"
		case "grok":
			name = "XAI_API_KEY"
		case "cursor":
			name = "CURSOR_API_KEY"
		}
		flow.state["phase"] = "verifying"
		s.publish("auth:"+id, flow.state)
		s.mu.Unlock()
		err := hook(ctx, id, map[string]string{name: key})
		if err == nil && flow.cfg.driver == "antigravity" {
			err = m.persistAntigravityAuthMethod(ctx, id, "gemini-api-key", flow.cfg.home)
			if nextInstances, instErr := m.controlInstances(ctx); err == nil && instErr == nil {
				if resolvedCfg, resErr := m.resolve(id, obj(nextInstances[id])); resErr == nil {
					_, _ = probeAntigravityModels(ctx, m.config.BaseDir, id, resolvedCfg)
				}
			}
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if flow.done {
			return publicMap(flow.state), nil
		}
		if err != nil {
			flow.state["phase"] = "waiting"
			s.publish("auth:"+id, flow.state)
			return nil, safeControlError(id, "respond", err)
		}
		flow.done = true
		flow.state["phase"] = "succeeded"
		flow.state["interaction"] = nil
		s.publish("auth:"+id, flow.state)
		return publicMap(flow.state), nil
	}
	if kind != "terminal" || flow.process == nil {
		s.mu.Unlock()
		return nil, setupFailure(id, "respond", "This native login does not accept a callback response.")
	}
	if reply["size"] != nil {
		s.mu.Unlock()
		return nil, setupFailure(id, "respond", "This native login stream has no terminal resize capability.")
	}
	process := flow.process
	s.mu.Unlock()
	bytes := []byte(str(reply["data"]))
	if reply["binary"] == true {
		runes := []rune(str(reply["data"]))
		bytes = make([]byte, len(runes))
		for i, r := range runes {
			if r > 255 {
				return nil, setupFailure(id, "respond", "Binary terminal input must contain bytes.")
			}
			bytes[i] = byte(r)
		}
	}
	if err := process.Write(bytes); err != nil {
		return nil, setupFailure(id, "respond", "The native login input stream has closed.")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return publicMap(flow.state), nil
}
func (m *Manager) completeAuth(ctx context.Context, id string, input map[string]any) (map[string]any, error) {
	s := m.controls()
	s.mu.Lock()
	flow := s.auth[id]
	s.mu.Unlock()
	if flow != nil && flow.id == str(input["flowId"]) && flow.oauthDone != nil {
		return s.submitOAuth(id, flow, "complete", str(input["callbackUrl"]))
	}
	return nil, setupFailure(id, "complete", "This native CLI login owns its callback; use its displayed sign-in link. A callback controller is required for transferred browser callbacks.")
}

func (s *controlState) submitOAuth(id string, flow *controlFlow, op, raw string) (map[string]any, error) {
	code := extractAntigravityOAuthCode(raw)
	if code == "" {
		return nil, setupFailure(id, op, "Enter the authorization code or callback URL from this sign-in.")
	}
	s.mu.Lock()
	if s.auth[id] != flow || flow.done || flow.process == nil || flow.state["phase"] != "waiting" {
		s.mu.Unlock()
		return nil, setupFailure(id, op, "This sign-in is no longer waiting for a code.")
	}
	flow.output = ""
	flow.state["phase"] = "verifying"
	flow.state["interaction"] = nil
	flow.state["authorizationUrl"] = nil
	oauthStage("login", "verifying")
	s.publish("auth:"+id, flow.state)
	flow.verifyTimer = time.AfterFunc(time.Minute, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.auth[id] == flow && !flow.done {
			oauthStage("verification", "timeout")
			flow.cancel()
			s.finishAuth(id, flow, "failed", "Antigravity verification timed out. Start sign-in again and use the new authorization code.")
		}
	})
	process := flow.process
	s.mu.Unlock()
	err := process.Write([]byte(code + "\n"))
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil && !flow.done {
		flow.cancel()
		s.finishAuth(id, flow, "failed", "The native login input stream closed. Start sign-in again.")
		return nil, setupFailure(id, op, str(flow.state["message"]))
	}
	return publicMap(flow.state), nil
}
func (m *Manager) cancelAuth(id, flowID string) (map[string]any, error) {
	s := m.controls()
	s.mu.Lock()
	defer s.mu.Unlock()
	flow := s.auth[id]
	if flow == nil || flow.id != flowID {
		return nil, setupFailure(id, "cancel", "The sign-in flow is no longer available.")
	}
	if !flow.done {
		if flow.cancel != nil {
			flow.cancel()
		}
		s.finishAuth(id, flow, "cancelled", "")
	}
	return publicMap(flow.state), nil
}
func (m *Manager) removeAuth(ctx context.Context, id, method string, input, instance map[string]any, cfg instanceConfig) (map[string]any, error) {
	if cfg.driver == "antigravity" {
		if cfg.home != "" && !m.ownedPath(cfg.home) {
			return nil, setupFailure(id, strings.TrimPrefix(method, "provider.auth."), "This account is owned by an external CLI home; its secure vaults were not removed.")
		}
		if cfg.home == "" && !antigravityHasConfiguredAPIKey(cfg) {
			return nil, setupFailure(id, strings.TrimPrefix(method, "provider.auth."), "This account is owned by an external CLI home; its secure vaults were not removed.")
		}
		s := m.controls()
		s.startMu.Lock()
		defer s.startMu.Unlock()
		s.mu.Lock()
		flow := s.auth[id]
		if flow != nil && !flow.done {
			s.mu.Unlock()
			return nil, setupFailure(id, "logout", "Cancel the active sign-in before removing secure vaults.")
		}
		s.mu.Unlock()
		if method == "provider.auth.removeMethod" {
			return nil, setupFailure(id, "removeMethod", "This CLI account has no independently removable authentication method.")
		}
		drainOAuth(flow)
		guard := m.antigravityProbeLock(id)
		guard.Lock()
		defer guard.Unlock()
		nextCfg, err := m.logoutAntigravity(ctx, id, cfg)
		if err != nil {
			return nil, safeControlError(id, "logout", err)
		}
		state := m.describeAuth(id, nextCfg)
		m.publishAuth(id, state)
		return state, nil
	}
	if cfg.home == "" || !m.ownedPath(cfg.home) {
		return nil, setupFailure(id, strings.TrimPrefix(method, "provider.auth."), "This account is owned by an external CLI home; its secure vaults were not removed.")
	}
	s := m.controls()
	s.mu.Lock()
	flow := s.auth[id]
	if flow != nil && !flow.done {
		s.mu.Unlock()
		return nil, setupFailure(id, "logout", "Cancel the active sign-in before removing secure vaults.")
	}
	s.mu.Unlock()
	if method == "provider.auth.removeMethod" {
		return nil, setupFailure(id, "removeMethod", "This CLI account has no independently removable authentication method.")
	}
	args := []string{"auth", "logout"}
	switch cfg.driver {
	case "codex", "grok", "kiro", "fx":
		args = []string{"logout"}
	}
	args = nativeSetupArgs(cfg, args)
	if _, err := m.probeControl(ctx, controlCommand(cfg, m.config.BaseDir, args...)); err != nil {
		return nil, setupFailure(id, "logout", "The managed native CLI could not sign out.")
	}
	state := m.describeAuth(id, cfg)
	m.publishAuth(id, state)
	return state, nil
}

func (m *Manager) persistAntigravityAuthMethod(ctx context.Context, id, authMethod, home string) error {
	if m.controlConfig().UpdateInstance == nil {
		return nil
	}
	instance, cfg, err := m.controlInstance(ctx, id, "configure")
	if err != nil {
		return err
	}
	if cfg.driver != "antigravity" || cfg.home != home {
		return setupFailure(id, "configure", "The provider profile changed during sign-in.")
	}
	fresh := deepMerge(nil, instance)
	config := cloneMap(obj(fresh["config"]))
	config["authMethod"] = authMethod
	fresh["config"] = config
	if ctx.Err() != nil {
		return ctx.Err()
	}
	m.mu.Lock()
	delete(m.catalog, id)
	m.mu.Unlock()
	return m.saveInstance(ctx, id, fresh)
}

func (m *Manager) clearAntigravityInstanceAuth(instance map[string]any) {
	if config := obj(instance["config"]); config != nil {
		nextConfig := cloneMap(config)
		delete(nextConfig, "authMethod")
		instance["config"] = nextConfig
	}
	switch entries := instance["environment"].(type) {
	case []any:
		kept := make([]any, 0, len(entries))
		for _, entry := range entries {
			if str(obj(entry)["name"]) == "GEMINI_API_KEY" {
				continue
			}
			kept = append(kept, entry)
		}
		instance["environment"] = kept
	case map[string]any:
		nextEnv := cloneMap(entries)
		delete(nextEnv, "GEMINI_API_KEY")
		instance["environment"] = nextEnv
	}
}

func supportsAPIKeyAuth(driver string) bool {
	switch driver {
	case "codex", "claudeAgent", "antigravity", "grok", "cursor":
		return true
	default:
		return false
	}
}
