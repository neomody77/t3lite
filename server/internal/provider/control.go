package provider

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// ControlConfig connects native provider management to the Go host. Operation and
// Stream are Go integration boundaries for account/OAuth and live MCP clients;
// they must never proxy a Node server. All callbacks receive private input.
// PublicSnapshot is suitable for diagnostics; transfer RPCs retain their own schema.
type ControlConfig struct {
	Instances        func(context.Context) (map[string]any, error)
	UpdateInstance   func(context.Context, string, map[string]any) error
	StoreCredentials func(context.Context, string, map[string]string) error
	Launch           func(context.Context, ControlCommand, func([]byte)) (ControlProcess, error)
	Probe            func(context.Context, ControlCommand) (string, error)
	Operation        func(context.Context, string, map[string]any, map[string]any) (map[string]any, error)
	Stream           func(context.Context, string, map[string]any, map[string]any) (<-chan map[string]any, error)
	NativeProjects   func(context.Context) ([]NativeProject, error)
	NativeProject    func(context.Context, string) (NativeProject, error)
	ImportNative     func(context.Context, NativeProject, NativeHistory) (bool, error)
	// Explicit homes limit discovery to these instance IDs; nil uses configured
	// instance homes. Tests always set this to newly created fixture directories.
	NativeHomes    map[string]string
	MaxNativeFiles int
	MaxNativeBytes int64
}

type ControlCommand struct {
	Binary, Cwd       string
	Args, Environment []string
}
type ControlProcess interface {
	Write([]byte) error
	Wait() error
	Close() error
}

type ControlError struct{ Fields map[string]any }

func (e *ControlError) Error() string {
	if detail := str(e.Fields["detail"]); detail != "" {
		return detail
	}
	return str(e.Fields["_tag"])
}
func (e *ControlError) Wire() map[string]any { return cloneMap(e.Fields) }
func setupFailure(id, op, detail string) error {
	return &ControlError{map[string]any{"_tag": "ProviderSetupError", "instanceId": id, "operation": op, "detail": detail}}
}
func nativeFailure(op string) error {
	return &ControlError{map[string]any{"_tag": "AgentSessionScanError", "operation": op, "cause": "Native session metadata could not be read."}}
}

type controlFlow struct {
	id          string
	state       map[string]any
	cancel      context.CancelFunc
	process     ControlProcess
	cfg         instanceConfig
	instance    map[string]any
	output      string
	offset      int
	done        bool
	verifyTimer *time.Timer
	oauthDone   chan struct{}
}
type controlState struct {
	mu            sync.Mutex
	startMu       sync.Mutex
	auth, install map[string]*controlFlow
	watchers      map[string]map[chan map[string]any]bool
}

var managerControls sync.Map

func (m *Manager) controls() *controlState {
	fresh := &controlState{auth: map[string]*controlFlow{}, install: map[string]*controlFlow{}, watchers: map[string]map[chan map[string]any]bool{}}
	value, loaded := managerControls.LoadOrStore(m, fresh)
	state := value.(*controlState)
	if !loaded {
		context.AfterFunc(m.lifecycle, func() {
			state.mu.Lock()
			for _, flows := range []map[string]*controlFlow{state.auth, state.install} {
				for _, flow := range flows {
					if flow.cancel != nil {
						flow.cancel()
					}
				}
			}
			for _, watchers := range state.watchers {
				for channel := range watchers {
					close(channel)
				}
			}
			state.watchers = map[string]map[chan map[string]any]bool{}
			state.mu.Unlock()
			m.wg.Wait()
			managerControls.CompareAndDelete(m, state)
		})
	}
	return state
}
func (m *Manager) controlConfig() *ControlConfig {
	if m.config.Control == nil {
		return &ControlConfig{}
	}
	return m.config.Control
}
func (m *Manager) controlInstances(ctx context.Context) (map[string]any, error) {
	if f := m.controlConfig().Instances; f != nil {
		return f(ctx)
	}
	return map[string]any{"codex": map[string]any{"driver": "codex", "enabled": true, "config": map[string]any{}}, "claudeAgent": map[string]any{"driver": "claudeAgent", "enabled": true, "config": map[string]any{}}}, nil
}

var controlInstanceID = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,63}$`)

func (m *Manager) controlInstance(ctx context.Context, id, op string) (map[string]any, instanceConfig, error) {
	if !controlInstanceID.MatchString(id) {
		return nil, instanceConfig{}, setupFailure(id, op, "The provider instance ID is invalid.")
	}
	instances, err := m.controlInstances(ctx)
	if err != nil {
		return nil, instanceConfig{}, setupFailure(id, op, "Provider settings could not be read.")
	}
	instance, ok := instances[id].(map[string]any)
	if !ok {
		return nil, instanceConfig{}, setupFailure(id, op, "This provider instance is no longer available.")
	}
	cfg, err := m.resolve(id, instance)
	if err != nil {
		return nil, cfg, setupFailure(id, op, "Provider configuration contains unresolved or invalid values.")
	}
	return instance, cfg, nil
}
func newControlID() string {
	bytes := make([]byte, 16)
	_, _ = rand.Read(bytes)
	return hex.EncodeToString(bytes)
}
func (s *controlState) publish(key string, state map[string]any) {
	for channel := range s.watchers[key] {
		value := publicMap(state)
		select {
		case channel <- value:
		default:
			select {
			case <-channel:
			default:
			}
			select {
			case channel <- value:
			default:
			}
		}
	}
}
func authState(id string) map[string]any {
	return map[string]any{"instanceId": id, "phase": "idle", "flowId": nil, "authorizationUrl": nil, "expiresAt": nil, "message": nil, "interaction": nil, "methods": []any{}, "credentialOwner": "provider"}
}
func installState(driver string) map[string]any {
	return map[string]any{"driver": driver, "operationId": nil, "phase": "idle", "downloadedBytes": 0, "totalBytes": nil, "version": nil, "installedVersion": nil, "executablePath": nil, "source": nil, "canRemove": false, "message": nil}
}
func (m *Manager) controlTask() (context.Context, context.CancelFunc, func(), error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, nil, nil, errors.New("provider manager is closed")
	}
	ctx, cancel := context.WithCancel(m.lifecycle)
	m.wg.Add(1)
	return ctx, cancel, func() { cancel(); m.wg.Done() }, nil
}

var controlUnary = map[string]bool{
	"provider.uploadFeedback": true, "provider.mcpSignIn.start": true, "provider.mcpSignIn.complete": true, "provider.auth.start": true, "provider.consumeResetCredit": true, "provider.auth.complete": true, "provider.chatgpt.reconnect-profile": true, "provider.chatgpt.import-profile": true, "provider.auth.respond": true, "provider.auth.cancel": true, "provider.auth.removeMethod": true, "provider.auth.logout": true, "provider.install.start": true, "provider.install.cancel": true, "provider.install.remove": true,
	"agentSessions.scan": true, "agentSessions.import": true,
	"server.listAcpRegistrySessions": true, "server.importAcpRegistrySession": true, "server.deleteAcpRegistrySession": true,
}

func (m *Manager) Dispatch(ctx context.Context, method string, input map[string]any) (any, bool, error) {
	if !controlUnary[method] {
		return nil, false, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, true, err
	}
	if m.Closed() {
		return nil, true, setupFailure(str(input["instanceId"]), method, "Provider manager is closed.")
	}
	if method == "agentSessions.scan" {
		v, e := m.scanNative(ctx)
		return v, true, e
	}
	if method == "agentSessions.import" {
		v, e := m.importNative(ctx, input)
		return v, true, e
	}
	if method == "server.listAcpRegistrySessions" {
		v, e := m.ListNativeSessions(ctx, input)
		return v, true, e
	}
	if method == "server.importAcpRegistrySession" {
		v, e := m.ImportNativeSession(ctx, input)
		return v, true, e
	}
	if method == "server.deleteAcpRegistrySession" {
		return nil, true, nativeListError("session_delete_unsupported", "This manager does not delete native provider history.")
	}
	id := str(input["instanceId"])
	op := strings.TrimPrefix(method, "provider.")
	if method == "provider.uploadFeedback" || strings.HasPrefix(method, "provider.mcpSignIn.") {
		v, e := m.boundOperation(ctx, method, input, nil)
		return v, true, e
	}
	if method == "provider.consumeResetCredit" && id == "" {
		v, e := m.boundOperation(ctx, method, input, nil)
		return v, true, e
	}
	instance, cfg, err := m.controlInstance(ctx, id, op)
	if err != nil {
		return nil, true, err
	}
	if callback := m.controlConfig().Operation; callback != nil {
		result, hookErr := callback(ctx, method, input, instance)
		if !errors.Is(hookErr, ErrControlUnhandled) {
			if hookErr != nil {
				return nil, true, safeControlError(id, op, hookErr)
			}
			if strings.HasPrefix(method, "provider.auth.") || method == "provider.chatgpt.import-profile" {
				m.publishAuth(id, result)
			}
			return result, true, nil
		}
	}
	var result map[string]any
	switch method {
	case "provider.auth.start":
		result, err = m.startAuth(ctx, id, input, instance, cfg)
	case "provider.auth.respond":
		result, err = m.respondAuth(ctx, id, input)
	case "provider.auth.complete":
		result, err = m.completeAuth(ctx, id, input)
	case "provider.auth.cancel":
		result, err = m.cancelAuth(id, str(input["flowId"]))
	case "provider.auth.removeMethod", "provider.auth.logout":
		result, err = m.removeAuth(ctx, id, method, input, instance, cfg)
	case "provider.install.start":
		result, err = m.startInstall(ctx, id, instance, cfg)
	case "provider.install.cancel":
		result, err = m.cancelInstall(id, str(input["operationId"]))
	case "provider.install.remove":
		result, err = m.removeInstall(ctx, id, instance, cfg)
	case "provider.chatgpt.reconnect-profile":
		return nil, true, setupFailure(id, "export", "This instance has no configured ChatGPT profile transfer controller.")
	case "provider.chatgpt.import-profile":
		err = setupFailure(id, "import", "This instance has no configured ChatGPT profile transfer controller.")
	default:
		result, err = missingControlOperation(method, input)
	}
	return result, true, err
}

// ErrControlUnhandled lets a specialized host callback delegate standard native
// login/installation back to this manager without swallowing real failures.
var ErrControlUnhandled = errors.New("provider control operation is not handled by this controller")

func safeControlError(id, op string, err error) error {
	var typed interface{ Wire() map[string]any }
	if errors.As(err, &typed) {
		return err
	}
	return setupFailure(id, op, "The provider could not complete this operation.")
}
func (m *Manager) boundOperation(ctx context.Context, method string, input, instance map[string]any) (map[string]any, error) {
	if hook := m.controlConfig().Operation; hook != nil {
		v, e := hook(ctx, method, input, instance)
		if !errors.Is(e, ErrControlUnhandled) {
			return v, safeControlErrorIf(str(input["instanceId"]), method, e)
		}
	}
	return missingControlOperation(method, input)
}
func missingControlOperation(method string, input map[string]any) (map[string]any, error) {
	switch method {
	case "provider.uploadFeedback":
		return nil, &ControlError{map[string]any{"_tag": "ProviderUploadFeedbackError", "threadId": input["threadId"]}}
	case "provider.mcpSignIn.start", "provider.mcpSignIn.complete":
		return nil, &ControlError{map[string]any{"_tag": "ProviderMcpSignInError", "server": input["server"], "detail": "This native provider session has no live MCP sign-in controller."}}
	case "provider.consumeResetCredit":
		if input["sourceId"] != nil {
			return nil, &ControlError{map[string]any{"_tag": "UsageLimitSourceError", "detail": "The requested usage-limit source has no reset-credit controller."}}
		}
	}
	return nil, setupFailure(str(input["instanceId"]), method, "No native account controller is configured for this operation.")
}
func safeControlErrorIf(id, op string, err error) error {
	if err == nil {
		return nil
	}
	return safeControlError(id, op, err)
}
func (m *Manager) publishAuth(id string, value map[string]any) {
	s := m.controls()
	s.mu.Lock()
	defer s.mu.Unlock()
	flow := s.auth[id]
	if flow == nil {
		flow = &controlFlow{}
		s.auth[id] = flow
	}
	flow.state = publicMap(value)
	s.publish("auth:"+id, flow.state)
}

func (m *Manager) Subscribe(ctx context.Context, method string, input map[string]any) (<-chan map[string]any, bool, error) {
	if method != "provider.auth.subscribe" && method != "provider.install.subscribe" && method != "provider.chatgpt.handoff.subscribe" {
		return nil, false, nil
	}
	id := str(input["instanceId"])
	if m.Closed() {
		return nil, true, setupFailure(id, method, "Provider manager is closed.")
	}
	instance, cfg, err := m.controlInstance(ctx, id, method)
	if err != nil {
		return nil, true, err
	}
	if hook := m.controlConfig().Stream; hook != nil {
		channel, e := hook(ctx, method, input, instance)
		if !errors.Is(e, ErrControlUnhandled) {
			return channel, true, safeControlErrorIf(id, method, e)
		}
	}
	if method == "provider.chatgpt.handoff.subscribe" {
		return nil, true, setupFailure(id, "handoff", "This instance has no configured ChatGPT handoff controller.")
	}
	s := m.controls()
	key := "auth:" + id
	var initial map[string]any
	if method == "provider.install.subscribe" {
		key = "install:" + id
		initial = m.inspectInstall(ctx, id, cfg)
	} else {
		initial = m.describeAuth(id, cfg)
	}
	s.mu.Lock()
	flows := s.auth
	if strings.HasPrefix(key, "install:") {
		flows = s.install
	}
	if flow := flows[id]; flow != nil && flow.state != nil {
		initial = flow.state
	}
	channel := make(chan map[string]any, 16)
	if s.watchers[key] == nil {
		s.watchers[key] = map[chan map[string]any]bool{}
	}
	s.watchers[key][channel] = true
	channel <- publicMap(initial)
	s.mu.Unlock()
	go func() {
		select {
		case <-ctx.Done():
		case <-m.lifecycle.Done():
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.watchers[key][channel] {
			delete(s.watchers[key], channel)
			close(channel)
		}
	}()
	return channel, true, nil
}

func (m *Manager) PublicSnapshot() map[string]any {
	s := m.controls()
	s.mu.Lock()
	defer s.mu.Unlock()
	result := map[string]any{"auth": []any{}, "install": []any{}}
	for key, flows := range map[string]map[string]*controlFlow{"auth": s.auth, "install": s.install} {
		ids := make([]string, 0, len(flows))
		for id := range flows {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			result[key] = append(result[key].([]any), PublicSnapshot(flows[id].state))
		}
	}
	return result
}

var redactedControlText = regexp.MustCompile(`(?i)(?:bearer\s+[^\s"']+|sk-[a-z0-9_-]{8,}|(?:access[_-]?token|refresh[_-]?token|api[_-]?key)\s*[:=]\s*[^\s,;]+)`)

func PublicSnapshot(value any) any {
	switch v := value.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, value := range v {
			normalized := strings.ToLower(strings.NewReplacer("_", "", "-", "").Replace(k))
			switch normalized {
			case "secret":
				if flag, ok := value.(bool); ok {
					out[k] = flag
				}
				continue
			case "apikey", "accesstoken", "refreshtoken", "idtoken", "idtokenhint", "pass" + "word", "credentials", "authorization", "environment":
				continue
			}
			out[k] = PublicSnapshot(value)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, value := range v {
			out[i] = PublicSnapshot(value)
		}
		return out
	case []map[string]any:
		out := make([]any, len(v))
		for i, value := range v {
			out[i] = PublicSnapshot(value)
		}
		return out
	case string:
		return redactedControlText.ReplaceAllString(v, "[redacted]")
	default:
		return value
	}
}
func publicMap(v map[string]any) map[string]any {
	if v == nil {
		return nil
	}
	return PublicSnapshot(v).(map[string]any)
}
func (m *Manager) managedRoot() string { return filepath.Join(m.config.BaseDir, "provider-managed") }
func (m *Manager) ownedPath(path string) bool {
	rootInfo, rootErr := os.Lstat(m.managedRoot())
	if rootErr != nil || rootInfo.Mode()&os.ModeSymlink != 0 {
		return false
	}
	root, err := filepath.EvalSymlinks(m.managedRoot())
	if err != nil {
		return false
	}
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(root, canonical)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}
func (m *Manager) saveInstance(ctx context.Context, id string, instance map[string]any) error {
	if hook := m.controlConfig().UpdateInstance; hook != nil {
		return hook(ctx, id, instance)
	}
	return setupFailure(id, "configure", "The Go host must provide UpdateInstance to persist managed provider paths.")
}
func controlCommand(cfg instanceConfig, cwd string, args ...string) ControlCommand {
	return ControlCommand{Binary: cfg.binary, Cwd: cwd, Args: args, Environment: append([]string(nil), cfg.env...)}
}
func (m *Manager) probeControl(ctx context.Context, command ControlCommand) (string, error) {
	if hook := m.controlConfig().Probe; hook != nil {
		return hook(ctx, command)
	}
	cfg := instanceConfig{binary: command.Binary, env: command.Environment}
	ctx, cancel := context.WithTimeout(ctx, m.config.ProbeTimeout)
	defer cancel()
	return collect(ctx, cfg, command.Cwd, command.Args)
}
func (m *Manager) launchControl(ctx context.Context, command ControlCommand, emit func([]byte)) (ControlProcess, error) {
	if hook := m.controlConfig().Launch; hook != nil {
		return hook(ctx, command, emit)
	}
	return launchNativeControl(ctx, command, emit)
}
func privateDirectory(path string) error {
	if err := os.MkdirAll(path, 0700); err != nil {
		return err
	}
	return os.Chmod(path, 0700)
}
func (m *Manager) controlError(id, op string) error {
	return setupFailure(id, op, fmt.Sprintf("Provider %s could not complete %s.", id, op))
}
