// Package provider owns native CLI processes. Run emits adapter events; the caller
// owns persistence and wire projections. Every event includes runId, threadId,
// providerInstanceId. session.started includes resumeId/nativeThreadId; text.delta
// and reasoning.delta include delta; tool.* preserve native item fields; turn.*,
// usage, approval.requested, question.requested and error preserve protocol data.
// Respond sends native approval/question results, never an invented permission mode.
package provider

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"t3lite.local/server/internal/provider/drivers"
)

type Config struct {
	// BaseDir resolves relative binary/home/cwd paths; empty means the current directory.
	BaseDir      string
	ProbeTimeout time.Duration
	Control      *ControlConfig
}

type Request struct {
	RunID, ThreadID, Cwd, Prompt, ProviderInstanceID, Model string
	RuntimeMode, InteractionMode                            string
	// Attachments must contain local file paths; asset IDs
	// must be resolved by the host. Context remains quoted user input.
	Attachments  []any
	Context      any
	Options      map[string]any
	Instance     map[string]any
	ResumeID     string
	FreshContext     bool
	Fork                 *ForkSource `json:"-"`
	MCPServers           []MCPServer `json:"-"`
	HostInstructions     string            `json:"-"`
	LastInstructionsHash string            `json:"-"`
	ExtraEnv             map[string]string `json:"-"`
	// OnSteerSubmitted runs in Steer after admission to the ordered writer.
	// Delivery is confirmed separately by the return value of Steer.
	OnSteerSubmitted func() `json:"-"`
}

// ForkSource is host-resolved for this provider instance. Prompt retains the portable fallback.
type ForkSource struct {
	SessionID, TurnID, NativePrompt string
}

type Event struct {
	Type string         `json:"type"`
	Data map[string]any `json:"data"`
}

type activeRun struct {
	steering  steering
	stops     chan stopRequest
	cancel    context.CancelFunc
	responses chan response
	pending   map[string]bool
}
type response struct {
	id     string
	result map[string]any
}

type Manager struct {
	config            Config
	lifecycle         context.Context
	shutdown          context.CancelFunc
	mu                sync.Mutex
	closed            bool
	runs              map[string]*activeRun
	threads           map[string]bool
	resume            map[string]string
	sentInstructions  map[string]string
	catalog           map[string]cachedSnapshot
	statusListeners   map[chan struct{}]struct{}
	quotas            map[string]quotaCache
	antigravityProbes sync.Map // instance ID -> *sync.Mutex
	wg                sync.WaitGroup
}

func New(config Config) (*Manager, error) {
	if config.BaseDir == "" {
		config.BaseDir = "."
	}
	base, err := filepath.Abs(config.BaseDir)
	if err != nil {
		return nil, err
	}
	config.BaseDir = base
	if config.ProbeTimeout <= 0 {
		config.ProbeTimeout = 5 * time.Second
	}
	lifecycle, shutdown := context.WithCancel(context.Background())
	return &Manager{config: config, lifecycle: lifecycle, shutdown: shutdown, runs: map[string]*activeRun{}, threads: map[string]bool{}, resume: map[string]string{}, sentInstructions: map[string]string{}}, nil
}

// Run blocks until completion or cancellation. A run owns a new process; subsequent
// turns resume the native thread scoped to (instance, app thread), never globally.
func (m *Manager) Run(ctx context.Context, req Request, emit func(Event)) (err error) {
	if req.RunID == "" || req.ThreadID == "" || req.ProviderInstanceID == "" {
		return errors.New("provider: runId, threadId and providerInstanceId are required")
	}
	cfg, err := m.resolve(req.ProviderInstanceID, req.Instance)
	if err != nil {
		return err
	}
	if len(req.ExtraEnv) > 0 {
		cfg.env = mergeEnv(cfg.env, req.ExtraEnv)
	}
	if !cfg.enabled {
		return fmt.Errorf("provider %s is disabled", req.ProviderInstanceID)
	}
	if !supported(cfg.driver) {
		return fmt.Errorf("unsupported provider driver %q", cfg.driver)
	}
	if IsDisallowedModelSlug(req.Model) {
		return fmt.Errorf("model %q is not supported in t3lite", req.Model)
	}
	if req.Cwd == "" {
		req.Cwd = m.config.BaseDir
	}
	req.Cwd = m.path(req.Cwd)
	if canonical, resolveErr := filepath.EvalSymlinks(req.Cwd); resolveErr == nil {
		req.Cwd = canonical
	}
	ctx, cancel := context.WithCancel(ctx)
	key := req.ProviderInstanceID + "\x00" + req.ThreadID
	run := &activeRun{cancel: cancel, responses: make(chan response, 16), pending: map[string]bool{}}
	if cfg.driver == "claudeAgent" {
		run.stops = make(chan stopRequest)
	}
	run.steering = steering{
		ctx: ctx, thread: req.ThreadID, instance: req.ProviderInstanceID, driver: cfg.driver,
		requests: make(chan *steerRequest), cancelled: make(chan struct{}, 1),
		pending: make(map[string]*steerRequest),
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		cancel()
		return errors.New("provider manager is closed")
	}
	if m.runs[req.RunID] != nil || m.threads[key] {
		m.mu.Unlock()
		cancel()
		return errors.New("provider run or thread is already active")
	}
	if req.FreshContext || req.Fork != nil {
		req.ResumeID = ""
		delete(m.resume, key)
		delete(m.sentInstructions, key)
	} else if req.ResumeID == "" {
		req.ResumeID = m.resume[key]
	}
	m.runs[req.RunID] = run
	m.threads[key] = true
	m.wg.Add(1)
	m.mu.Unlock()
	defer func() {
		cancel()
		if run.steering.written != nil {
			// The adapter has closed stdin; drain the last writer before Close returns.
			<-run.steering.written
		}
		m.mu.Lock()
		delete(m.runs, req.RunID)
		delete(m.threads, key)
		m.mu.Unlock()
		m.wg.Done()
	}()
	send := func(kind string, data map[string]any) {
		if kind == "turn.started" && (cfg.driver == "codex" || cfg.driver == "claudeAgent" || cfg.driver == "pi" || cfg.driver == "opencode" || cfg.driver == "muse" || cfg.driver == "cursor") {
			run.steering.ready.Store(true)
		} else if kind == "turn.completed" || kind == "turn.interrupted" || kind == "error" {
			run.steering.ready.Store(false)
		}
		data = cloneMap(data)
		data["runId"] = req.RunID
		data["threadId"] = req.ThreadID
		data["providerInstanceId"] = req.ProviderInstanceID
		if kind == "session.started" {
			caps := Capabilities(cfg.driver)
			if (cfg.driver == "antigravity" || cfg.driver == "grok" || cfg.driver == "kiro") && run.steering.acpSupported.Load() {
				obj(caps["turns"])["supportsActiveSteering"] = true
				if cfg.driver == "antigravity" {
					obj(caps["turns"])["activeSteeringAcceptsAttachments"] = true
				}
			}
			data["capabilities"] = caps
			data["driver"] = cfg.driver
			data["cwd"] = req.Cwd
			if id := str(data["resumeId"]); id != "" {
				m.mu.Lock()
				m.resume[key] = id
				m.mu.Unlock()
			}
		}
		if kind == "approval.requested" || kind == "question.requested" {
			m.mu.Lock()
			run.pending[str(data["requestId"])] = true
			m.mu.Unlock()
		}
		if emit != nil {
			emit(Event{Type: kind, Data: data})
		}
	}
	defer func() {
		m.mu.Lock()
		pending := make([]string, 0, len(run.pending))
		for id := range run.pending {
			pending = append(pending, id)
		}
		m.mu.Unlock()
		for _, id := range pending {
			send("request.closed", map[string]any{"requestId": id, "status": "cancelled"})
		}
		if err != nil {
			kind := "error"
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				kind = "turn.interrupted"
			}
			failureClass := "provider_error"
			text := strings.ToLower(err.Error())
			for _, marker := range []string{"rate limit", "rate_limit", "usage limit", "usage_limit", "quota", "429"} {
				if strings.Contains(text, marker) {
					failureClass = "usage_limit"
					break
				}
			}
			send(kind, map[string]any{"message": err.Error(), "failureClass": failureClass})
		}
	}()
	switch cfg.driver {
	case "codex":
		return m.runCodex(ctx, req, cfg, run, send)
	case "antigravity":
		return m.runAntigravity(ctx, req, cfg, run, send)
	case "pi":
		return m.runPi(ctx, req, cfg, run, send)
	case "grok":
		return m.runGrok(ctx, req, cfg, run, send)
	case "kiro":
		return m.runKiro(ctx, req, cfg, run, send)
	case "fx":
		return m.runFx(ctx, req, cfg, run, send)
	case "acpRegistry":
		return m.runACPRegistry(ctx, req, cfg, run, send)
	case "opencode":
		return m.runOpenCode(ctx, req, cfg, run, send)
	case "muse":
		return m.runMuse(ctx, req, cfg, run, send)
	case "cursor":
		return m.runCursor(ctx, req, cfg, run, send)
	default:
		return m.runClaude(ctx, req, cfg, run, send)
	}
}

// Respond accepts the provider's native result object (e.g. Codex {decision:
// "decline"}; Claude {behavior:"deny", message:"..."}). Request IDs are run-scoped.
func (m *Manager) Respond(runID, requestID string, result map[string]any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	run := m.runs[runID]
	if run == nil || !run.pending[requestID] {
		return errors.New("unknown provider request")
	}
	select {
	case run.responses <- response{requestID, cloneMap(result)}:
		delete(run.pending, requestID)
		return nil
	default:
		return errors.New("provider response queue is full")
	}
}
func (m *Manager) Interrupt(runID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	run := m.runs[runID]
	if run == nil {
		return errors.New("unknown provider run")
	}
	run.cancel()
	return nil
}
func (m *Manager) Close() error {
	m.mu.Lock()
	m.closed = true
	m.shutdown()
	for _, r := range m.runs {
		r.cancel()
	}
	m.mu.Unlock()
	m.wg.Wait()
	return nil
}
func (m *Manager) Closed() bool { m.mu.Lock(); defer m.mu.Unlock(); return m.closed }
func supported(driver string) bool {
	return drivers.SupportsExecution(driver)
}
func str(v any) string         { s, _ := v.(string); return s }
func obj(v any) map[string]any { m, _ := v.(map[string]any); return m }
func cloneMap(v map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range v {
		out[k] = v
	}
	return out
}
func modelID(v string) string {
	if v == "Default" || v == "default" {
		return ""
	}
	return v
}
func (m *Manager) path(v string) string {
	v = expandHome(v)
	if !filepath.IsAbs(v) {
		return filepath.Join(m.config.BaseDir, v)
	}
	return filepath.Clean(v)
}
