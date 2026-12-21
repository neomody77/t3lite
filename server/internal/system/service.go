// Package system implements host system RPCs without owning the transport or provider processes.
package system

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"t3lite.local/server/internal/auth"
	"t3lite.local/server/internal/config"
	"t3lite.local/server/internal/requests"
)

type Object = map[string]any

type OTLPExport struct {
	URL, Protocol string
	Headers       map[string]string
}

type Config struct {
	BaseDir, Cwd string
	Settings     *config.Service
	Providers    interface {
		Snapshot(context.Context, map[string]any) ([]map[string]any, error)
	}
	Auth *auth.Service
	// Environment must be the same descriptor the host returns in server.getConfig.
	Environment Object
	// Command is injectable so resource tests never inspect the host running the test.
	Command                               func(context.Context, string, ...string) ([]byte, error)
	HTTPClient                            *http.Client
	OTLP                                  map[string]OTLPExport
	RatesURL, RegistryURL, NpmRegistryURL string
	TraceFilePath                         string
	TraceMaxFiles                         int
	// InstallationKind is empty/standalone, desktop-managed, or boot-service. It comes from the launcher, never from a client payload.
	InstallationKind string
	// Operations integrates native ACP sessions, managed installation, and launcher operations owned by the host.
	Operations func(context.Context, string, Object) (any, error)
	// SignalOwnedProcess must verify ownership AND the recorded start timestamp before signaling.
	SignalOwnedProcess func(context.Context, int, int64, string) (bool, error)
	// CheckSecret resolves fresh and applies the same value to dependent provider instances, without returning the value.
	CheckSecret     func(context.Context, Object) (bool, error)
	ReclaimDatabase func(context.Context, string) error
	UsageRecords    func(context.Context) ([]Object, error)
	UpdateStream    func(context.Context, Object) (<-chan Object, error)
}

type Service struct {
	requestAnswers     *requests.Service
	config             Config
	started            time.Time
	mu                 sync.Mutex
	cleanupMu          sync.Mutex
	report             Object
	samples            []resourceSample
	observedProcesses  map[string]processObservation
	peakRSS            float64
	keybindingsChanges map[chan struct{}]struct{}
	reportChanges      map[chan struct{}]struct{}
}

type Error struct{ Fields Object }

func (e *Error) Error() string {
	for _, k := range []string{"detail", "reason", "message"} {
		if v, ok := e.Fields[k].(string); ok {
			return v
		}
	}
	return "system RPC failed"
}
func (e *Error) Wire() map[string]any         { return copyObject(e.Fields) }
func tagged(tag, field, message string) error { return &Error{Object{"_tag": tag, field: message}} }
func copyObject(v Object) Object {
	b, _ := json.Marshal(v)
	var out Object
	_ = json.Unmarshal(b, &out)
	return out
}
func obj(v any) Object  { x, _ := v.(map[string]any); return x }
func text(v any) string { s, _ := v.(string); return s }
func now() string       { return time.Now().UTC().Format(time.RFC3339Nano) }
func none() Object      { return Object{"_tag": "None"} }
func some(v any) Object { return Object{"_tag": "Some", "value": v} }

func New(c Config) (*Service, error) {
	if c.BaseDir == "" {
		return nil, errors.New("system: isolated base directory is required")
	}
	var err error
	c.BaseDir, err = filepath.Abs(c.BaseDir)
	if err != nil {
		return nil, err
	}
	if c.Cwd == "" {
		c.Cwd, err = os.Getwd()
		if err != nil {
			return nil, err
		}
	}
	c.Cwd, err = filepath.Abs(c.Cwd)
	if err != nil {
		return nil, err
	}
	if c.Command == nil {
		c.Command = func(ctx context.Context, name string, args ...string) ([]byte, error) {
			ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			command := exec.CommandContext(ctx, name, args...)
			command.Env = append(os.Environ(), "LC_ALL=C")
			return command.Output()
		}
	}
	if c.Settings == nil {
		c.Settings, err = config.New(c.BaseDir)
		if err != nil {
			return nil, err
		}
	}
	return &Service{config: c, started: time.Now(), keybindingsChanges: map[chan struct{}]struct{}{}, reportChanges: map[chan struct{}]struct{}{}}, nil
}

var unaryMethods = []string{
	"server.upsertKeybinding", "server.removeKeybinding", "server.getHostResources", "server.getProcessDiagnostics", "server.getProcessResourceHistory", "server.getResourceTelemetryHistory", "server.retryResourceTelemetry", "server.runStorageCleanup", "server.listTextGeneratorModels",
}

func Methods() []string {
	m := append([]string{}, unaryMethods...)
	m = append(m, additionalMethods...)
	m = append(m, "server.getDatabaseStorage", "server.getStorageCleanupReport", "subscribeServerLifecycle", "subscribeResourceTelemetry")
	sort.Strings(m)
	return m
}
func (s *Service) Methods() []string { return Methods() }

func (s *Service) Dispatch(ctx context.Context, method string, payload Object) (any, bool, error) {
	switch method {
	case "server.upsertKeybinding", "server.removeKeybinding":
		v, e := s.mutateKeybinding(method, payload)
		return v, true, e
	case "server.getHostResources":
		v, e := s.hostResources(ctx)
		return v, true, e
	case "server.getProcessDiagnostics":
		return s.processDiagnostics(ctx), true, nil
	case "server.getProcessResourceHistory":
		v, e := s.processHistory(ctx, payload)
		return v, true, e
	case "server.getResourceTelemetryHistory":
		v, e := s.resourceHistory(ctx, payload)
		return v, true, e
	case "server.retryResourceTelemetry":
		return Object{"accepted": true, "snapshot": s.telemetry(ctx)}, true, nil
	case "server.runStorageCleanup":
		v, e := s.cleanup(ctx)
		return v, true, e
	case "server.listTextGeneratorModels":
		v, e := s.listModels(ctx, payload)
		return v, true, e
	}
	return s.dispatchAdditional(ctx, method, payload)
}

func (s *Service) Subscribe(ctx context.Context, method string, payload Object) (<-chan Object, bool, error) {
	switch method {
	case "server.updateServerWithProgress":
		if s.config.UpdateStream != nil && (s.config.InstallationKind == "desktop-managed" || s.config.InstallationKind == "boot-service") {
			returnChannel, e := s.config.UpdateStream(ctx, payload)
			return returnChannel, true, e
		}
		return nil, true, s.updateUnavailable()
	case "server.getStorageCleanupReport":
		return s.subscribeCleanup(ctx), true, nil
	case "server.getDatabaseStorage":
		c, e := s.subscribeDatabase(ctx)
		return c, true, e
	case "subscribeServerLifecycle":
		if len(s.config.Environment) == 0 {
			return nil, true, errors.New("system: lifecycle requires the host environment descriptor")
		}
		c := make(chan Object, 2)
		c <- Object{"version": 1, "sequence": 1, "type": "welcome", "payload": Object{"environment": copyObject(s.config.Environment), "cwd": s.config.Cwd, "projectName": filepath.Base(s.config.Cwd), "bootstrapStatus": "complete"}}
		c <- Object{"version": 1, "sequence": 2, "type": "ready", "payload": Object{"at": s.started.UTC().Format(time.RFC3339Nano), "environment": copyObject(s.config.Environment)}}
		go func() { <-ctx.Done(); close(c) }()
		return c, true, nil
	case "subscribeResourceTelemetry":
		c := make(chan Object, 1)
		c <- s.telemetry(ctx)
		go func() {
			defer close(c)
			ticker := time.NewTicker(5 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					sample := s.telemetry(ctx)
					select {
					case c <- sample:
					case <-ctx.Done():
						return
					}
				}
			}
		}()
		return c, true, nil
	}
	return nil, false, nil
}

// SubscribeKeybindings lets the host merge keybindingsUpdated events into subscribeServerConfig.
func (s *Service) SubscribeKeybindings() (<-chan struct{}, func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := make(chan struct{}, 1)
	s.keybindingsChanges[c] = struct{}{}
	return c, func() { s.mu.Lock(); delete(s.keybindingsChanges, c); s.mu.Unlock() }
}
func (s *Service) KeybindingsConfigPath() string {
	return filepath.Join(s.config.BaseDir, "userdata", "keybindings.json")
}

// Keybindings returns both fields shared by server.getConfig and keybindingsUpdated payloads.
func (s *Service) Keybindings() Object { s.mu.Lock(); defer s.mu.Unlock(); return s.keybindingsState() }
