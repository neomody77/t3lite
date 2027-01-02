package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"t3lite.local/server/internal/assets"
	"t3lite.local/server/internal/auth"
	"t3lite.local/server/internal/clientlogs"
	"t3lite.local/server/internal/config"
	"t3lite.local/server/internal/disabled"
	"t3lite.local/server/internal/mcpbridge"
	"t3lite.local/server/internal/orchestration"
	"t3lite.local/server/internal/peer"
	"t3lite.local/server/internal/plugins"
	"t3lite.local/server/internal/provider"
	"t3lite.local/server/internal/requests"
	"t3lite.local/server/internal/rtc"
	"t3lite.local/server/internal/sharing"
	"t3lite.local/server/internal/skills"
	"t3lite.local/server/internal/store"
	"t3lite.local/server/internal/system"
	"t3lite.local/server/internal/terminal"
	"t3lite.local/server/internal/turnrunner"
	"t3lite.local/server/internal/validation"
	"t3lite.local/server/internal/workbench"
	"t3lite.local/server/internal/workspace"
)

type Object = map[string]any

type Config struct {
	BaseDir, EnvironmentID, Label, Cwd, WebRoot, BaseURL string
	// DirectHTTPOrigin is supplied from the bound listener, not request headers.
	DirectHTTPOrigin string
	Port             int
	GuestPublicURL   string
	RPCScopes        map[string]string
	RPCStreams       map[string]bool
	// A supervised worker must not recover or consume the outbox until durable commit.
	BeforeActivate func() error
	// Optional executable override for the internal orchestrator stdio MCP bridge.
	MCPBinary string
	// Optional executable override for detached PTY and agent turn runners.
	RunnerBinary           string
	DisableDetachedRunners bool
}
type Server struct {
	clientLogs *clientlogs.Hub
	drain      drainGate
	Config     Config
	Auth       *auth.Service
	Settings   *config.Service
	Store      *store.Store
	Engine     *orchestration.Engine
	Providers  *provider.Manager
	Workspace  *workspace.Service
	Terminal    *terminal.Manager
	TurnRunners *turnrunner.Manager
	Validation  *validation.Validator
	Assets     *assets.Service
	rtc        *rtc.Service
	rtcWeb     *rtc.Service
	rtcTags    rtcTagCache
	Sharing    *sharing.Service
	System     *system.Service
	Peer       *peer.Service
	Plugins    *plugins.Service
	Skills     *skills.Service
	Workbench  *workbench.Service
	panelEvents *panelEventHub
	mcpServer        *http.Server
	internalUnixLn   net.Listener
	internalSockPath string
	mcpURL           string
	pluginHostURL    string
	pluginAuditURL   string
	pluginHostToken  string
	pluginKVmu       sync.Mutex
	pluginCallMu     sync.Mutex
	pluginCallEdges  map[string]map[string]int
	renameLabelMu    sync.Mutex
	mcpMu            sync.Mutex
	mcpTokens        map[string]mcpRunScope
	mcpRevoked       map[string]struct{}
	handler    http.Handler
	ctx        context.Context
	cancel     context.CancelFunc
	mu         sync.Mutex
	closers    []func()
}

func New(ctx context.Context, c Config) (*Server, error) {
	if c.BaseDir == "" || c.EnvironmentID == "" {
		return nil, errors.New("isolated base directory and environment id are required")
	}
	if c.Cwd == "" {
		c.Cwd, _ = os.Getwd()
	}
	if c.Label == "" {
		c.Label = "t3lite"
	}
	ctx, cancel := context.WithCancel(ctx)
	s := &Server{Config: c, ctx: ctx, cancel: cancel, panelEvents: newPanelEventHub()}
	failed := true
	defer func() {
		if failed {
			s.Close()
		}
	}()
	var err error
	s.Validation, err = validation.New()
	if err != nil {
		return nil, err
	}
	s.Store, err = store.Open(c.BaseDir)
	if err != nil {
		return nil, err
	}
	s.Settings, err = config.New(c.BaseDir)
	if err != nil {
		return nil, err
	}
	s.Engine = orchestration.New(s.Store)
	s.Engine.Settings = s.Settings.Get
	s.Sharing, err = sharing.New(sharing.Config{BaseDir: c.BaseDir, PublicURL: c.GuestPublicURL, Engine: s.Engine, Settings: s.Settings.Get})
	if err != nil {
		return nil, err
	}
	s.Auth, err = auth.New(auth.Config{BaseDir: c.BaseDir, EnvironmentID: c.EnvironmentID, BaseURL: c.BaseURL, DirectHTTPOrigin: c.DirectHTTPOrigin, Port: c.Port, Host: "127.0.0.1", Guest: s.Sharing})
	if err != nil {
		return nil, err
	}
	s.Assets, err = assets.New(assets.Config{BaseDir: c.BaseDir, Engine: s.Engine, Auth: s.Auth})
	if err != nil {
		return nil, err
	}
	s.Sharing.Auth = s.Auth
	s.Sharing.Assets = s.Assets
	s.Providers, err = provider.New(provider.Config{BaseDir: c.BaseDir, Control: s.providerControl()})
	if err != nil {
		return nil, err
	}
	s.Workspace, err = workspace.New(workspace.Config{BaseDir: c.BaseDir})
	if err != nil {
		return nil, err
	}
	runnerBin := s.runnerBinaryPath()
	s.Terminal, err = terminal.New(terminal.Config{BaseDir: c.BaseDir, RunnerBinary: runnerBin, ResolveProviderEnvironment: func(ctx context.Context, id string, input map[string]string) (map[string]string, bool, error) {
		instance, _ := s.providerInstances()[id].(map[string]any)
		return s.Providers.TerminalEnvironment(ctx, id, instance, input)
	}})
	if err != nil {
		return nil, err
	}
	s.System, err = system.New(system.Config{BaseDir: c.BaseDir, Cwd: c.Cwd, Settings: s.Settings, Providers: s.Providers, Auth: s.Auth, Environment: s.Descriptor()})
	if err != nil {
		return nil, err
	}
	answers, err := requests.New(requests.Config{BaseDir: c.BaseDir, Store: s.Store, Settings: s.Settings.Get})
	if err != nil {
		return nil, err
	}
	s.System.SetRequestAnswers(answers)
	s.closers = append(s.closers, func() { _ = answers.Close() })
	s.Workbench, err = workbench.New(workbench.Config{BaseDir: c.BaseDir, Cwd: c.Cwd, Engine: s.Engine, Workspace: s.Workspace, Settings: s.Settings})
	if err != nil {
		return nil, err
	}
	if err = s.startInternalMCPServer(); err != nil {
		return nil, err
	}
	s.Plugins, err = plugins.New(plugins.Config{
		BaseDir:            c.BaseDir,
		Settings:           s.Settings,
		HostEndpoint:       s.pluginHostURL,
		AuditEndpoint:      s.pluginAuditURL,
		InternalSocket:     s.internalSockPath,
		HostToken:          s.pluginHostToken,
		HostTokenForPlugin: s.pluginTokenFor,
		MCPProxyBinary:     s.mcpBinaryPath(),
		ResolveActor: func(ctx context.Context) plugins.AuditActor {
			session := auth.CurrentSession(ctx)
			if session == nil {
				return plugins.AuditActor{Type: "system"}
			}
			label := strings.TrimSpace(session.Client.Label)
			if label == "" {
				label = strings.TrimSpace(session.Subject)
			}
			if label == "" {
				label = strings.TrimSpace(session.Client.DeviceType)
			}
			return plugins.AuditActor{
				Type:     "user",
				ID:       session.SessionID,
				Label:    label,
				ClientIP: session.Client.IPAddress,
			}
		},
		ListProjects: func(ctx context.Context) []plugins.ProjectRef {
			snap, err := s.Engine.Projects(ctx)
			if err != nil {
				return nil
			}
			raw := asObjectSlice(snap["projects"])
			out := make([]plugins.ProjectRef, 0, len(raw))
			for _, obj := range raw {
				id := orchestration.Text(obj["id"])
				if id == "" {
					continue
				}
				out = append(out, plugins.ProjectRef{
					ID:            id,
					Title:         orchestration.Text(obj["title"]),
					WorkspaceRoot: orchestration.Text(obj["workspaceRoot"]),
				})
			}
			return out
		},
	})
	if err != nil {
		return nil, err
	}
	s.Skills, err = skills.New(c.BaseDir)
	if err != nil {
		return nil, err
	}
	s.Peer, err = peer.New(peer.Config{BaseDir: c.BaseDir, EnvironmentID: c.EnvironmentID, Label: c.Label, Engine: s.Engine, Auth: s.Auth, Settings: s.Settings.Get, SubscribeSettings: s.Settings.Subscribe, Notify: s.notifyPeer})
	if err != nil {
		return nil, err
	}
	s.Engine.AttachmentPath = s.Assets.AttachmentPath
	s.Engine.ClaimAttachment = s.Assets.ClaimAttachment
	s.Engine.OnThreadRetired = s.Terminal.CloseThread
	s.Engine.OnThreadSettled = s.Terminal.StopOnSettle
	s.Engine.ShouldRotateSession = func(instanceID, resumeID string) (bool, string) {
		instance, _ := s.providerInstances()[instanceID].(map[string]any)
		if len(instance) == 0 {
			instance = map[string]any{"driver": instanceID}
		}
		return provider.ShouldRotateSession(instance, resumeID)
	}
	if runnerBin != "" {
		s.TurnRunners = turnrunner.NewManager(c.BaseDir, runnerBin)
		s.Engine.DetachedRuns = true
		s.TurnRunners.DeferDoneAck = true
		s.TurnRunners.OnControlRegistered = s.Store.ControlRegistered
		s.Engine.AckDone = s.TurnRunners.AckDone
		s.Engine.AckControl = s.TurnRunners.AckControl
		s.Engine.RespondEffect = s.TurnRunners.RespondEffect
		s.Engine.ObserveControl = func(ctx context.Context, runID, effectID string, submitted func()) error {
			err := s.TurnRunners.ObserveControl(ctx, runID, effectID, submitted)
			if errors.Is(err, provider.ErrSteerNotDelivered) {
				return fmt.Errorf("%w: %w", orchestration.ErrSteerNotDelivered, err)
			}
			return err
		}
		s.Engine.ProbeRunner = s.TurnRunners.Probe
		s.Engine.DetachRunnersForUpgrade = s.TurnRunners.DetachAllForUpgrade
		s.Engine.ResumeRunnersFromUpgrade = s.TurnRunners.ResumeFromUpgrade
		s.Engine.Steer = func(ctx context.Context, r orchestration.RunRequest) error {
			req, err := s.providerRequest(r, false)
			if err != nil {
				return err
			}
			req.OnSteerSubmitted = r.OnSteerSubmitted
			err = s.TurnRunners.SteerEffect(ctx, r.RunID, r.EffectID, req)
			if errors.Is(err, provider.ErrSteerNotDelivered) {
				return fmt.Errorf("%w: %w", orchestration.ErrSteerNotDelivered, err)
			}
			return err
		}
		s.Engine.StopSubagent = s.TurnRunners.StopSubagent
		s.Engine.Responder = s.TurnRunners.Respond
		s.Engine.ReattachRunnerBatch = func(ctx context.Context, r orchestration.RunRequest, afterSeq int64, emit func([]orchestration.RunEvent) error) error {
			var eventErr error
			var mu sync.Mutex
			runCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			err := s.TurnRunners.ReattachAndRunBatch(runCtx, r.RunID, afterSeq, func(batch []turnrunner.SequencedEvent) error {
				mu.Lock()
				defer mu.Unlock()
				if eventErr != nil {
					return eventErr
				}
				events := make([]orchestration.RunEvent, len(batch))
				for i, item := range batch {
					if item.Event.Type == "turn.completed" {
						s.persistInstructionsHashFromRun(r)
					}
					events[i] = orchestration.RunEvent{Seq: item.Seq, Type: item.Event.Type, Data: item.Event.Data}
				}
				eventErr = emit(events)
				if eventErr != nil {
					cancel()
				}
				return eventErr
			})
			if errors.Is(err, turnrunner.ErrDetachedForUpgrade) {
				return orchestration.ErrDetachedForUpgrade
			}
			if eventErr != nil {
				return eventErr
			}
			return err
		}
		s.Engine.ReattachRunner = func(ctx context.Context, r orchestration.RunRequest, afterSeq int64, emit func(orchestration.RunEvent) error) error {
			var eventErr error
			var mu sync.Mutex
			runCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			err := s.TurnRunners.ReattachAndRun(runCtx, r.RunID, afterSeq, func(seq int64, e provider.Event) error {
				mu.Lock()
				defer mu.Unlock()
				if eventErr != nil {
					return eventErr
				}
				if e.Type == "turn.completed" {
					s.persistInstructionsHashFromRun(r)
				}
				eventErr = emit(orchestration.RunEvent{Seq: seq, Type: e.Type, Data: e.Data})
				if eventErr != nil {
					cancel()
				}
				return eventErr
			})
			if errors.Is(err, turnrunner.ErrDetachedForUpgrade) {
				return orchestration.ErrDetachedForUpgrade
			}
			if eventErr != nil {
				return eventErr
			}
			return err
		}
		s.Engine.RunnerBatch = func(ctx context.Context, r orchestration.RunRequest, emit func([]orchestration.RunEvent) error) error {
			var eventErr error
			var mu sync.Mutex
			runCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			token := s.mintMCPToken(mcpRunScope{
				ThreadID:           r.ThreadID,
				RunID:              r.RunID,
				Cwd:                r.Cwd,
				RuntimeMode:        r.RuntimeMode,
				InteractionMode:    r.InteractionMode,
				ProviderInstanceID: r.ProviderInstanceID,
				Model:              r.Model,
			})
			r.MCPToken = token
			req, err := s.providerRequest(r, true)
			if err != nil {
				s.revokeMCPToken(token)
				return err
			}
			req.LastInstructionsHash = s.loadInstructionsHash(r.ProviderInstanceID, r.ThreadID)
			sentHash := ""
			if strings.TrimSpace(req.HostInstructions) != "" {
				sentHash = provider.InstructionsHash(req.HostInstructions)
				if r.FreshContext || r.Fork != nil {
					req.LastInstructionsHash = ""
				}
			}
			err = s.TurnRunners.StartAndRunBatch(runCtx, turnrunner.FromProviderRequest(req), func(batch []turnrunner.SequencedEvent) error {
				mu.Lock()
				defer mu.Unlock()
				if eventErr != nil {
					return eventErr
				}
				events := make([]orchestration.RunEvent, len(batch))
				for i, item := range batch {
					if item.Event.Type == "turn.completed" && sentHash != "" {
						s.saveInstructionsHash(r.ProviderInstanceID, r.ThreadID, sentHash)
					}
					events[i] = orchestration.RunEvent{Seq: item.Seq, Type: item.Event.Type, Data: item.Event.Data}
				}
				eventErr = emit(events)
				if eventErr != nil {
					cancel()
				}
				return eventErr
			})
			if !errors.Is(err, turnrunner.ErrDetachedForUpgrade) {
				s.revokeMCPToken(token)
			}
			if errors.Is(err, turnrunner.ErrDetachedForUpgrade) {
				return orchestration.ErrDetachedForUpgrade
			}
			if eventErr != nil {
				return eventErr
			}
			return err
		}
		s.Engine.Runner = func(ctx context.Context, r orchestration.RunRequest, emit func(orchestration.RunEvent) error) error {
			var eventErr error
			var mu sync.Mutex
			runCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			token := s.mintMCPToken(mcpRunScope{
				ThreadID:           r.ThreadID,
				RunID:              r.RunID,
				Cwd:                r.Cwd,
				RuntimeMode:        r.RuntimeMode,
				InteractionMode:    r.InteractionMode,
				ProviderInstanceID: r.ProviderInstanceID,
				Model:              r.Model,
			})
			r.MCPToken = token
			req, err := s.providerRequest(r, true)
			if err != nil {
				s.revokeMCPToken(token)
				return err
			}
			req.LastInstructionsHash = s.loadInstructionsHash(r.ProviderInstanceID, r.ThreadID)
			sentHash := ""
			if strings.TrimSpace(req.HostInstructions) != "" {
				sentHash = provider.InstructionsHash(req.HostInstructions)
				if r.FreshContext || r.Fork != nil {
					req.LastInstructionsHash = ""
				}
			}
			err = s.TurnRunners.StartAndRun(runCtx, turnrunner.FromProviderRequest(req), func(seq int64, e provider.Event) error {
				mu.Lock()
				defer mu.Unlock()
				if eventErr != nil {
					return eventErr
				}
				if e.Type == "turn.completed" && sentHash != "" {
					s.saveInstructionsHash(r.ProviderInstanceID, r.ThreadID, sentHash)
				}
				eventErr = emit(orchestration.RunEvent{Seq: seq, Type: e.Type, Data: e.Data})
				if eventErr != nil {
					cancel()
				}
				return eventErr
			})
			if !errors.Is(err, turnrunner.ErrDetachedForUpgrade) {
				s.revokeMCPToken(token)
			}
			if errors.Is(err, turnrunner.ErrDetachedForUpgrade) {
				return orchestration.ErrDetachedForUpgrade
			}
			if eventErr != nil {
				return eventErr
			}
			return err
		}
	} else {
		s.Engine.Steer = func(ctx context.Context, r orchestration.RunRequest) error {
			req, err := s.providerRequest(r, false)
			if err != nil {
				return err
			}
			req.OnSteerSubmitted = r.OnSteerSubmitted
			err = s.Providers.Steer(ctx, r.RunID, req)
			if errors.Is(err, provider.ErrSteerNotDelivered) {
				return fmt.Errorf("%w: %w", orchestration.ErrSteerNotDelivered, err)
			}
			return err
		}
		s.Engine.StopSubagent = s.Providers.StopSubagent
		s.Engine.Responder = s.Providers.Respond
		s.Engine.Runner = func(ctx context.Context, r orchestration.RunRequest, emit func(orchestration.RunEvent) error) error {
			var eventErr error
			var mu sync.Mutex
			runCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			token := s.mintMCPToken(mcpRunScope{
				ThreadID:           r.ThreadID,
				RunID:              r.RunID,
				Cwd:                r.Cwd,
				RuntimeMode:        r.RuntimeMode,
				InteractionMode:    r.InteractionMode,
				ProviderInstanceID: r.ProviderInstanceID,
				Model:              r.Model,
			})
			defer s.revokeMCPToken(token)
			r.MCPToken = token
			req, err := s.providerRequest(r, true)
			if err != nil {
				return err
			}
			err = s.Providers.Run(runCtx, req, func(e provider.Event) {
				mu.Lock()
				defer mu.Unlock()
				if eventErr == nil {
					eventErr = emit(orchestration.RunEvent{Type: e.Type, Data: e.Data})
					if eventErr != nil {
						cancel()
					}
				}
			})
			if eventErr != nil {
				return eventErr
			}
			return err
		}
	}
	mux := http.NewServeMux()
	s.Auth.Register(mux)
	s.Assets.Register(mux)
	if os.Getenv("T3LITE_RTC_ASSETS") == "1" {
		s.rtc, err = rtc.New(ctx, s.Auth, s.Assets, c.EnvironmentID, os.Getenv("T3LITE_RTC_STUN"), &s.drain)
		if err != nil {
			return nil, err
		}
		mux.Handle("POST /api/rtc/offer", s.rtc)
	}
	s.rtcWeb, err = rtc.RegisterWeb(ctx, mux, c.BaseDir, s.Auth, s.Assets, c.EnvironmentID, &s.drain, s.tailcatRPC)
	if err != nil {
		return nil, err
	}
	if s.rtcWeb != nil {
		s.rtcWeb.RegisterSnapshots(s.httpShell, s.httpThread)
	}
	s.Sharing.Register(mux)
	s.Peer.Register(mux)
	mux.HandleFunc("GET /.well-known/t3/environment", func(w http.ResponseWriter, r *http.Request) { jsonResponse(w, 200, s.Descriptor()) })
	mux.HandleFunc("GET /.well-known/t3/desktop-readiness", func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) })
	mux.HandleFunc("GET /ws", s.webSocket)
	s.protect(mux, "GET /api/projects", "orchestration:read", func(w http.ResponseWriter, r *http.Request) {
		v, err := s.Engine.Projects(r.Context())
		s.answerReq(w, r, v, err, "projects_snapshot_failed")
	})
	s.protect(mux, "POST /api/projects/mutate", "orchestration:operate", func(w http.ResponseWriter, r *http.Request) {
		p, err := readObject(w, r)
		if err != nil {
			s.httpError(w, 400, "invalid_request", "invalid_command")
			return
		}
		if err = s.guardPayload(auth.CurrentSession(r.Context()), "projects.mutate", p); err != nil {
			auth.WriteError(w, err)
			return
		}
		v, err := s.Engine.MutateProject(r.Context(), p)
		s.answer(w, v, err, "project_mutation_failed")
	})
	s.protect(mux, "GET /api/orchestration/shell", "orchestration:read", s.httpShell)
	s.protect(mux, "GET /api/orchestration/threads/{threadId}", "orchestration:read", s.httpThread)
	s.protect(mux, "GET /api/orchestration/threads/{threadId}/{view}", "orchestration:read", s.httpThread)
	s.protect(mux, "POST /api/diagnostics/send-log", "orchestration:read", s.httpUploadSendLog)
	mux.HandleFunc("GET /rtc/", s.rtcStatic)
	mux.HandleFunc("GET /", s.static)
	s.handler = s.cors(s.drainHTTP(mux))
	if c.BeforeActivate != nil {
		if _, err = s.Store.Effects(ctx); err != nil {
			return nil, err
		}
		if err = c.BeforeActivate(); err != nil {
			return nil, err
		}
	}
	if err = s.startInternalUnixSocket(); err != nil {
		return nil, err
	}
	if err = s.Terminal.Recover(); err != nil {
		return nil, err
	}
	if err = s.Engine.Start(ctx); err != nil {
		return nil, err
	}
	go func() {
		const (
			pruneRetain     = 4096
			pruneBatch      = 200
			pruneMaxBatches = 5
			pruneTickBudget = 500 * time.Millisecond
		)
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-s.ctx.Done():
				return
			case <-ticker.C:
				start := time.Now()
				for range pruneMaxBatches {
					if s.ctx.Err() != nil || time.Since(start) >= pruneTickBudget {
						break
					}
					deleted, err := s.Store.PruneEvents(s.ctx, pruneRetain, pruneBatch)
					if err != nil {
						if s.ctx.Err() == nil {
							log.Printf("host: prune events failed: %v", err)
						}
						break
					}
					if deleted < pruneBatch {
						break
					}
				}
			}
		}
	}()
	s.clientLogs = clientlogs.Start(c.BaseDir, c.EnvironmentID)
	failed = false
	return s, nil
}
func (s *Server) Handler() http.Handler { return s.handler }

// TailcatHandler selects the mobile loopback-authority DPoP policy only for the
// in-process Tailcat listener. It must not be used by the public TCP listener.
func (s *Server) TailcatHandler() http.Handler {
	return nativeDebugHandler(auth.TailcatTransportHandler(s.handler))
}
func (s *Server) Close() error {
	return s.close(false)
}

func (s *Server) CloseForUpgrade() error {
	return s.close(true)
}

func (s *Server) close(forUpgrade bool) error {
	if forUpgrade {
		if s.TurnRunners != nil {
			s.TurnRunners.DetachAllForUpgrade()
		}
		if s.Engine != nil {
			s.Engine.MarkHandoffDraining()
		}
	}
	s.cancel()
	s.closeInternalUnixSocket(!forUpgrade)
	s.clientLogs.Close()
	if s.rtcWeb != nil {
		s.rtcWeb.Close()
	}
	if s.rtc != nil {
		s.rtc.Close()
	}
	s.mu.Lock()
	for _, close := range s.closers {
		close()
	}
	s.closers = nil
	s.mu.Unlock()
	if s.Workbench != nil {
		s.Workbench.Close()
	}
	if s.Plugins != nil {
		s.Plugins.Close()
	}
	if s.Peer != nil {
		_ = s.Peer.Close()
	}
	if !forUpgrade && s.TurnRunners != nil {
		s.TurnRunners.StopAll()
	}
	if s.Providers != nil {
		_ = s.Providers.Close()
	}
	if s.Terminal != nil {
		if forUpgrade {
			_ = s.Terminal.CloseForUpgrade()
		} else {
			_ = s.Terminal.Close()
		}
	}
	if s.Engine != nil {
		s.Engine.Wait()
	}
	if s.Auth != nil {
		_ = s.Auth.Close()
	}
	if s.Store != nil {
		return s.Store.Close()
	}
	return nil
}

func (s *Server) runnerBinaryPath() string {
	if s.Config.DisableDetachedRunners {
		return ""
	}
	if s.Config.RunnerBinary != "" {
		return s.Config.RunnerBinary
	}
	exe, err := os.Executable()
	if err != nil || exe == "" {
		return ""
	}
	if strings.HasSuffix(exe, ".test") {
		return ""
	}
	return exe
}

func (s *Server) loadInstructionsHash(instanceID, threadID string) string {
	if s.Store == nil || instanceID == "" || threadID == "" {
		return ""
	}
	key := instanceID + "\x00" + threadID
	var hash string
	_ = s.Store.View(s.ctx, func(tx *store.Tx) error {
		obj, err := tx.Get("thread_instructions_hash", key)
		if err == nil {
			hash = orchestration.Text(obj["hash"])
		}
		return nil
	})
	return hash
}

func (s *Server) saveInstructionsHash(instanceID, threadID, hash string) {
	if s.Store == nil || instanceID == "" || threadID == "" || hash == "" {
		return
	}
	key := instanceID + "\x00" + threadID
	_, _ = s.Store.Update(context.WithoutCancel(s.ctx), "", nil, func(tx *store.Tx) (any, error) {
		return nil, tx.Put("thread_instructions_hash", key, Object{"hash": hash})
	})
}

func (s *Server) persistInstructionsHashFromRun(r orchestration.RunRequest) {
	if s.Store == nil || r.ProviderInstanceID == "" || r.ThreadID == "" {
		return
	}
	// When a turn re-attaches after worker swap, its instructions hash is persisted
	// on start by the original worker if needed; no-op when empty.
}
func (s *Server) providerRequest(r orchestration.RunRequest, forTurn bool) (provider.Request, error) {
	resolved := make([]any, 0, len(r.Attachments))
	for _, value := range r.Attachments {
		original := orchestration.Obj(value)
		// Only the asset store can choose a file on the agent host. Never forward
		// client paths, inline data or provider-native blocks from stored messages.
		id := orchestration.Text(original["id"])
		if id == "" {
			return provider.Request{}, errors.New("missing attachment id")
		}
		path, err := s.Assets.AttachmentPath(id)
		if err != nil {
			return provider.Request{}, err
		}
		resolved = append(resolved, Object{
			"id": id, "path": path, "name": orchestration.Text(original["name"]),
			"type": orchestration.Text(original["type"]), "mimeType": orchestration.Text(original["mimeType"]),
		})
	}
	req := provider.Request{RunID: r.RunID, ThreadID: r.ThreadID, Cwd: r.Cwd, Prompt: r.Prompt, ProviderInstanceID: r.ProviderInstanceID, Model: r.Model, RuntimeMode: r.RuntimeMode, InteractionMode: r.InteractionMode, ResumeID: r.ResumeID, FreshContext: r.FreshContext, Options: r.Options, Instance: r.Instance, Attachments: resolved, Context: r.Context}
	if forTurn {
		extraEnv := map[string]string{
			"T3LITE_BASE_DIR":  s.Config.BaseDir,
			"T3LITE_THREAD_ID": r.ThreadID,
			"T3LITE_RUN_ID":    r.RunID,
		}
		if bin := s.mcpBinaryPath(); bin != "" {
			extraEnv["T3LITE_BIN"] = bin
		}
		if s.internalSockPath != "" {
			extraEnv["T3LITE_INTERNAL_SOCKET"] = s.internalSockPath
		}
		if s.pluginHostURL != "" {
			extraEnv["T3LITE_HOST_ENDPOINT"] = s.pluginHostURL
		}
		var availableSkills []provider.AvailableSkillEntry
		if r.MCPToken != "" && (s.mcpURL != "" || s.internalSockPath != "") {
			extraEnv[mcpbridge.EnvOrchestratorToken] = r.MCPToken
			if s.internalSockPath != "" {
				extraEnv[mcpbridge.EnvOrchestratorSocket] = s.internalSockPath
			}
			if s.mcpURL != "" {
				extraEnv[mcpbridge.EnvOrchestratorEndpoint] = s.mcpURL
			}
			if bin := s.mcpBinaryPath(); bin != "" {
				if skillPath, err := s.ensurePanelSkillFile(); err == nil {
					availableSkills = append(availableSkills, provider.AvailableSkillEntry{
						ID:       "t3lite-panel",
						Name:     "Sidebar panel",
						Summary:  "Open a directory or file in this thread's right sidebar (live-updating file explorer) via \"$T3LITE_BIN\" panel open <path>.",
						FilePath: skillPath,
					})
				}
			}
		}
		if s.orchestratorUsesMCP() {
			if srv, ok := s.orchestratorMCPServer(r.MCPToken); ok {
				req.MCPServers = append(req.MCPServers, srv)
			}
		} else if bin := s.mcpBinaryPath(); bin != "" && r.MCPToken != "" && (s.mcpURL != "" || s.internalSockPath != "") {
			if skillPath, err := s.ensureOrchestratorSkillFile(); err == nil {
				availableSkills = append(availableSkills, provider.AvailableSkillEntry{
					ID:       "t3lite-tasks",
					Name:     "Subagent tasks",
					Summary:  "Delegate async child subagent threads (completion wakes this thread automatically) via \"$T3LITE_BIN\" task CLI.",
					FilePath: skillPath,
				})
			}
		}
		if s.Plugins != nil {
			meta := plugins.MCPCallMeta{
				ThreadID:           r.ThreadID,
				RunID:              r.RunID,
				Cwd:                r.Cwd,
				ProviderInstanceID: r.ProviderInstanceID,
				Model:              r.Model,
			}
			for _, sk := range s.Plugins.SkillEntries(s.ctx, meta) {
				for k, v := range sk.Env {
					extraEnv[k] = v
				}
				availableSkills = append(availableSkills, provider.AvailableSkillEntry{
					ID:       sk.ID,
					Name:     sk.Name,
					Summary:  sk.Summary,
					FilePath: sk.SkillFilePath,
				})
			}
			specs := s.Plugins.MCPServers(s.ctx, meta)
			if len(specs) > 0 {
				for _, spec := range specs {
					req.MCPServers = append(req.MCPServers, provider.MCPServer{
						Name:              spec.Name,
						Command:           spec.Command,
						Args:              spec.Args,
						Env:               spec.Env,
						PluginID:          spec.PluginID,
						PluginName:        spec.PluginName,
						Description:       spec.Description,
						AgentInstructions: spec.AgentInstructions,
					})
				}
			}
		}
		req.ExtraEnv = extraEnv
		var activeSkills []provider.SkillInstruction
		if s.Skills != nil {
			for _, sk := range s.Skills.ActiveForTurn(r.ThreadID, r.Prompt) {
				activeSkills = append(activeSkills, provider.SkillInstruction{
					ID:          sk.ID,
					Name:        sk.Name,
					Description: sk.Description,
					FilePath:    sk.FilePath,
					Content:     sk.Content,
				})
			}
		}
		req.HostInstructions = provider.BuildHostInstructions(provider.HostInstructionsInput{
			HostLabel:       s.Config.Label,
			Driver:          orchestration.Text(r.Instance["driver"]),
			Model:           r.Model,
			InteractionMode: r.InteractionMode,
			Cwd:             r.Cwd,
			MCPServers:      req.MCPServers,
			AvailableSkills: availableSkills,
			ActiveSkills:    activeSkills,
		})
	}
	if r.Fork != nil {
		req.Fork = &provider.ForkSource{SessionID: r.Fork.SessionID, TurnID: r.Fork.TurnID, NativePrompt: r.Fork.NativePrompt}
	}
	return req, nil
}

func (s *Server) Descriptor() Object {
	arch := runtime.GOARCH
	if arch == "amd64" {
		arch = "x64"
	}
	if arch != "arm64" && arch != "x64" {
		arch = "other"
	}
	return Object{"environmentId": s.Config.EnvironmentID, "label": s.Config.Label, "platform": Object{"os": runtime.GOOS, "arch": arch}, "serverVersion": "0.1.0-go", "orchestrationProtocolVersion": 2, "capabilities": Object{"serverBrowser": false, "repositoryIdentity": false, "connectionProbe": true, "accessTokenRenewal": true, "attachmentUploads": true, "fileAttachments": Object{"maxUploadBytes": 50 << 20}, "inlineMessageContext": true, "projectOrganization": true, "threadAutoSettleOptOut": true, "threadSettlement": true, "threadStop": true, "threadForceStop": true, "databaseStorage": true, "sideChats": true, "freshContext": true, "commandOutputStreaming": true}}
}
func usageContext(ctx context.Context) context.Context {
	if session := auth.CurrentSession(ctx); session != nil && session.HasScope("diagnostics:read") {
		return provider.WithUsageRead(ctx)
	}
	return ctx
}
func (s *Server) serverConfig(ctx context.Context) (Object, error) {
	providers, err := s.Providers.Snapshot(usageContext(ctx), s.providerInstances())
	if err != nil {
		return nil, err
	}
	hostname, _ := os.Hostname()
	bindings := s.System.Keybindings()
	var pluginList []plugins.Summary
	if s.Plugins != nil {
		pluginList = s.Plugins.List()
	} else {
		pluginList = []plugins.Summary{}
	}
	var skillList []skills.Summary
	if s.Skills != nil {
		skillList = s.Skills.List()
	} else {
		skillList = []skills.Summary{}
	}
	return Object{"environment": s.Descriptor(), "auth": s.Auth.Descriptor(), "cwd": s.Config.Cwd, "hostname": hostname, "keybindingsConfigPath": s.System.KeybindingsConfigPath(), "keybindings": bindings["keybindings"], "issues": bindings["issues"], "providers": providers, "availableEditors": []any{}, "observability": Object{"logsDirectoryPath": filepath.Join(s.Config.BaseDir, "userdata", "logs"), "localTracingEnabled": false, "otlpTracesEnabled": false, "otlpMetricsEnabled": false, "otlpLogsEnabled": false}, "settings": s.Settings.Public(), "plugins": pluginList, "skills": skillList, "serverTime": orchestration.Now(), "shellResumeCompletionMarker": true, "threadResumeCompletionMarker": true, "threadSnapshotPagination": true}, nil
}
func jsonResponse(w http.ResponseWriter, status int, value any) {
	writeJSONResponse(w, nil, status, value)
}
func readObject(w http.ResponseWriter, r *http.Request) (Object, error) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<20)
	d := json.NewDecoder(r.Body)
	var p Object
	if err := d.Decode(&p); err != nil {
		return nil, err
	}
	if p == nil {
		return nil, errors.New("object required")
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		return nil, errors.New("unexpected extra JSON")
	}
	return p, nil
}
func (s *Server) httpError(w http.ResponseWriter, status int, code, reason string) {
	tags := map[int]string{400: "EnvironmentRequestInvalidError", 401: "EnvironmentAuthInvalidError", 403: "EnvironmentOperationForbiddenError", 404: "EnvironmentResourceNotFoundError", 500: "EnvironmentInternalError"}
	jsonResponse(w, status, Object{"_tag": tags[status], "code": code, "reason": reason, "traceId": orchestration.ID()})
}
func (s *Server) answer(w http.ResponseWriter, value any, err error, reason string) {
	s.answerReq(w, nil, value, err, reason)
}
func (s *Server) answerReq(w http.ResponseWriter, r *http.Request, value any, err error, reason string) {
	if err == nil {
		writeJSONResponse(w, r, 200, value)
		return
	}
	var ae *auth.Error
	if errors.As(err, &ae) {
		auth.WriteError(w, err)
		return
	}
	if errors.Is(err, store.ErrNotFound) {
		s.httpError(w, 404, "not_found", "thread_not_found")
		return
	}
	s.httpError(w, 400, "invalid_request", reason)
}
func (s *Server) protect(mux *http.ServeMux, pattern, scope string, h http.HandlerFunc) {
	mux.Handle(pattern, s.Auth.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/orchestration/") && r.Header.Get("x-t3-orchestration-protocol") != "2" {
			jsonResponse(w, 426, Object{"code": "orchestration_protocol_incompatible", "message": "This server requires orchestration protocol 2.", "orchestrationProtocolVersion": 2})
			return
		}
		if err := auth.RequireScopes(auth.CurrentSession(r.Context()), scope); err != nil {
			auth.WriteError(w, err)
			return
		}
		h(w, r)
	})))
}

// Each replay item waits for a client ACK. Bound shell recovery so an old cache
// cannot turn thousands of historical events into thousands of network round trips.
const maxShellResumeEvents = 64

func (s *Server) httpShell(w http.ResponseWriter, r *http.Request) {
	var v Object
	var err error
	if after, parseErr := strconv.ParseInt(r.URL.Query().Get("resumeFrom"), 10, 64); parseErr == nil && after >= 0 {
		v, err = s.Engine.ShellWithResume(r.Context(), after, maxShellResumeEvents)
	} else {
		v, err = s.Engine.Shell(r.Context())
	}
	s.answerReq(w, r, v, err, "orchestration_snapshot_failed")
}
func (s *Server) httpThread(w http.ResponseWriter, r *http.Request) {
	id, view := r.PathValue("threadId"), r.PathValue("view")
	q := r.URL.Query()
	switch view {
	case "bounded":
		if after, parseErr := strconv.ParseInt(q.Get("resumeFrom"), 10, 64); parseErr == nil && after > 0 {
			if resumable, rErr := s.Engine.CanResumeBoundedThread(r.Context(), id, after); rErr == nil && resumable {
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		maxUserTurns, _ := strconv.Atoi(q.Get("maxUserTurns"))
		maxBytes, _ := strconv.Atoi(q.Get("maxBytes"))
		v, err := s.Engine.GetBoundedThread(r.Context(), id, orchestration.BoundedThreadOptions{
			DeferWork:        q.Get("deferWork") == "1",
			CompactTurnItems: q.Get("compactTurnItems") == "1",
			DedupeBodies:     q.Get("dedupeBodies") == "1",
			CompactIds:       q.Get("compactIds") == "1",
			MaxUserTurns:     maxUserTurns,
			MaxEncodedBytes:  maxBytes,
		})
		s.answerReq(w, r, v, err, "orchestration_thread_snapshot_failed")
		return
	case "board":
		afterSeq, _ := strconv.ParseInt(q.Get("afterSeq"), 10, 64)
		limit, _ := strconv.Atoi(q.Get("limit"))
		msgs, err := s.Store.ListBoardMessages(r.Context(), id, afterSeq, limit)
		s.answerReq(w, r, Object{"threadId": id, "messages": msgs}, err, "orchestration_thread_board_failed")
		return
	case "history":
		cursor := q.Get("cursor")
		if cursor == "" {
			s.httpError(w, 400, "invalid_request", "invalid_history_cursor")
			return
		}
		v, err := s.Engine.GetThreadHistoryPage(r.Context(), id, orchestration.ThreadHistoryOptions{
			Cursor:         cursor,
			ThroughEntryID: q.Get("throughEntryId"),
			View:           q.Get("view"),
			DeferWork:      q.Get("deferWork") == "1",
			CompactIds:     q.Get("compactIds") == "1",
		})
		if errors.Is(err, orchestration.ErrInvalidHistoryCursor) {
			s.httpError(w, 400, "invalid_request", "invalid_history_cursor")
			return
		}
		if errors.Is(err, orchestration.ErrInvalidHistoryView) {
			s.httpError(w, 400, "invalid_request", "invalid_command")
			return
		}
		s.answerReq(w, r, v, err, "orchestration_thread_history_failed")
		return
	}
	v, err := s.Engine.GetThread(r.Context(), id)
	if err != nil {
		s.answerReq(w, r, nil, err, "orchestration_thread_snapshot_failed")
		return
	}
	p := orchestration.Obj(v["projection"])
	switch view {
	case "":
		v["projection"] = orchestration.ProjectThreadProjectionForWire(p)
	case "transcript":
		v = Object{"threadId": id, "title": orchestration.Obj(p["thread"])["title"], "updatedAt": p["updatedAt"], "items": p["visibleTurnItems"]}
	default:
		http.NotFound(w, r)
		return
	}
	writeJSONResponse(w, r, 200, v)
}
func (s *Server) static(w http.ResponseWriter, r *http.Request) {
	if s.Config.WebRoot == "" {
		http.NotFound(w, r)
		return
	}
	root, err := os.OpenRoot(s.Config.WebRoot)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer root.Close()
	rel := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	if rel == "" {
		rel = "index.html"
	}
	isEntry := rel == "index.html" || rel == "t3lite-assets-sw.js"
	f, err := root.Open(rel)
	if err != nil {
		if strings.HasPrefix(rel, "assets/") {
			http.NotFound(w, r)
			return
		}
		f, err = root.Open("index.html")
		isEntry = true
	}
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil || stat.IsDir() {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	switch {
	case isEntry:
		w.Header().Set("Cache-Control", "no-store")
	case strings.HasPrefix(rel, "assets/"):
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	default:
		w.Header().Set("Cache-Control", "public, no-cache")
	}
	http.ServeContent(staticWriter{w}, r, stat.Name(), stat.ModTime(), f)
}
func (s *Server) cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/rtc/offer" || r.URL.Path == "/api/rtc/tailcat" {
			w.Header().Set("Cache-Control", "no-store")
			next.ServeHTTP(w, r)
			return
		}
		origin := r.Header.Get("Origin")
		if u, err := url.Parse(origin); err == nil && u.Host != "" && (u.Scheme == "http" || u.Scheme == "https") {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Add("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			w.Header().Set("Access-Control-Allow-Headers", "authorization,content-type,dpop,x-t3-orchestration-protocol,x-t3-client-capabilities,b3,traceparent,tracestate")
			w.Header().Set("Access-Control-Allow-Methods", "GET,POST,OPTIONS")
		}
		if r.Method == "OPTIONS" {
			w.WriteHeader(204)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) unary(ctx context.Context, method string, p Object) (any, error) {
	if !s.drain.TryRLock() {
		return nil, errDraining
	}
	defer s.drain.RUnlock()
	if strings.HasPrefix(method, "peerLinks.") {
		return s.Peer.Dispatch(ctx, method, p)
	}
	if value, handled, err := s.retainedUnary(ctx, method, p); handled {
		return value, err
	}
	if value, handled, err := s.answerUnary(ctx, method, p); handled {
		return value, err
	}
	if value, handled, err := s.Workbench.Dispatch(ctx, method, p); handled {
		return value, err
	}
	if s.Plugins != nil {
		if value, handled, err := s.Plugins.Dispatch(ctx, method, p); handled {
			return value, err
		}
	}
	if s.Skills != nil {
		if value, handled, err := s.Skills.Dispatch(ctx, method, p); handled {
			return value, err
		}
	}
	if assets.HasMethod(method) {
		return s.Assets.Dispatch(ctx, method, p)
	}
	if sharing.HasMethod(method) {
		return s.Sharing.Dispatch(ctx, method, p)
	}
	if value, handled, err := s.Providers.Dispatch(ctx, method, p); handled {
		return value, err
	}
	if value, handled, err := s.System.Dispatch(ctx, method, p); handled {
		return value, err
	}
	if workspace.HasMethod(method) {
		return s.Workspace.Dispatch(ctx, method, p)
	}
	if terminal.HasMethod(method) {
		return s.Terminal.Dispatch(ctx, method, p)
	}
	if value, handled, err := disabled.Unary(method, p); handled {
		return value, err
	}
	switch method {
	case "server.probe":
		return Object{"serverTime": orchestration.Now()}, nil
	case "server.getConfig":
		return s.serverConfig(ctx)
	case "server.getSettings":
		return s.Settings.Public(), nil
	case "server.updateSettings":
		mutation, _ := p["providerInstanceMutation"].(map[string]any)
		return s.Settings.Update(orchestration.Obj(p["patch"]), mutation)
	case "server.renameThreadLabel":
		return s.renameThreadLabel(ctx, p)
	case "server.refreshProviders":
		v, err := s.Providers.RefreshProviders(usageContext(ctx), s.providerInstances(), p)
		return Object{"providers": v}, err
	case "server.reportClientActivity":
		return nil, nil
	case "projects.mutate":
		return s.Engine.MutateProject(ctx, p)
	case "orchestration.dispatchCommand":
		if s.Sharing.HandlesCommand(p) {
			return s.Sharing.DispatchCommand(ctx, p)
		}
		return s.Engine.Dispatch(ctx, p)
	case "orchestration.launchThread":
		return s.launchThread(ctx, p)
	case "orchestration.getThreadFamily":
		return s.Engine.Family(ctx, orchestration.Text(p["threadId"]))
	case "orchestration.getWorktreeThreadIds":
		return s.Engine.WorktreeThreads(ctx, orchestration.Text(p["worktreePath"]))
	case "orchestration.getOlderSettledThreads":
		return s.Engine.OlderSettled(ctx, p)
	case "orchestration.searchThreads":
		return s.Engine.SearchThreads(ctx, p)
	case "orchestration.getTurnDiff":
		return s.threadDiff(ctx, p, false)
	case "orchestration.getFullThreadDiff":
		return s.threadDiff(ctx, p, true)
	case "orchestration.searchThread":
		return s.Engine.Find(ctx, p)
	case "orchestration.getThreadProjection":
		v, err := s.Engine.GetThread(ctx, orchestration.Text(p["threadId"]))
		if err != nil {
			return nil, err
		}
		return orchestration.ProjectThreadProjectionForWire(orchestration.Obj(v["projection"])), nil
	case "orchestration.getArchivedShellSnapshot":
		v, err := s.Engine.ArchivedShell(ctx)
		if err != nil {
			return nil, err
		}
		return v, nil
	case "orchestration.getThreadTitles":
		return s.Engine.ThreadTitles(ctx, orchestration.Arr(p["threadIds"]))
	case "orchestration.getTurnItem":
		v, err := s.Engine.GetThread(ctx, orchestration.Text(p["threadId"]))
		if err != nil {
			return nil, err
		}
		for _, item := range orchestration.Arr(orchestration.Obj(v["projection"])["turnItems"]) {
			if orchestration.Obj(item)["id"] == p["itemId"] {
				return Object{"item": orchestration.ProjectTurnItemForDetail(orchestration.Obj(item))}, nil
			}
		}
		return Object{"item": nil}, nil
	default:
		return nil, &UnsupportedRPCError{Method: method}
	}
}

func (s *Server) renameThreadLabel(ctx context.Context, p Object) (Object, error) {
	oldTag, err := orchestration.ValidateThreadTag(orchestration.Text(p["oldTag"]))
	if err != nil {
		return nil, err
	}
	newTag, err := orchestration.ValidateThreadTag(orchestration.Text(p["newTag"]))
	if err != nil {
		return nil, err
	}
	if oldTag == newTag {
		return nil, errors.New("new label must differ from old label")
	}
	s.renameLabelMu.Lock()
	defer s.renameLabelMu.Unlock()
	currentSettings := s.Settings.Get()
	if config.HasTagInSlice(currentSettings["folderThreadTags"], newTag) ||
		config.HasTagInSlice(currentSettings["hiddenThreadTags"], newTag) {
		return nil, fmt.Errorf("label %q already exists", newTag)
	}
	settingsHasOld := config.HasTagInSlice(currentSettings["folderThreadTags"], oldTag) ||
		config.HasTagInSlice(currentSettings["hiddenThreadTags"], oldTag)
	renamedCount, err := s.Engine.RenameThreadLabel(ctx, oldTag, newTag, settingsHasOld)
	if err != nil {
		return nil, err
	}
	updatedSettings, err := s.Settings.RenameThreadLabel(oldTag, newTag)
	if err != nil {
		return nil, err
	}
	return Object{
		"oldTag":             oldTag,
		"newTag":             newTag,
		"renamedThreadCount": renamedCount,
		"settings":           updatedSettings,
	}, nil
}
