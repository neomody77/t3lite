package tshell

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

//go:embed launcher.html
var launcherHTML []byte

const maxManifestFetchBytes = 64 * 1024

type LauncherAppState struct {
	Manifest    AppManifest `json:"manifest"`
	Running     bool        `json:"running"`
	Origin      string      `json:"origin,omitempty"`
	TunnelCount int         `json:"tunnelCount"`
	Connecting  bool        `json:"connecting"`
	LastError   string      `json:"lastError,omitempty"`
}

type LauncherLinkCandidate struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Icon   string `json:"icon,omitempty"`
	Accent string `json:"accent,omitempty"`
	Target string `json:"target,omitempty"`
}

type LauncherPendingLinkView struct {
	ID         string                  `json:"id"`
	Kind       DeepLinkKind            `json:"kind"`
	Action     string                  `json:"action,omitempty"`
	Error      string                  `json:"error,omitempty"`
	Candidates []LauncherLinkCandidate `json:"candidates,omitempty"`
}

type LauncherHooks struct {
	ShellName            string
	GatewayDomain        string
	GetStates            func() []LauncherAppState
	GetPendingLink       func() *LauncherPendingLinkView
	OnAppSaved           func(m AppManifest)
	OnDeleteApp          func(id string) error
	OnLaunchApp          func(id string) error
	OnCloseApp           func(id string) error
	OnResetApp           func(id string) (AppManifest, error)
	OnClearApp           func(id string) error
	OnChoosePendingLink  func(promptID, appID string) error
	OnDismissPendingLink func(promptID string)
}

type LauncherServer struct {
	registry   *Registry
	hooks      LauncherHooks
	httpClient *http.Client

	mu       sync.RWMutex
	origin   string
	server   *http.Server
	listener net.Listener
}

func NewLauncherServer(registry *Registry, hooks LauncherHooks) *LauncherServer {
	return &LauncherServer{
		registry: registry,
		hooks:    hooks,
		httpClient: &http.Client{
			Timeout:   10 * time.Second,
			Transport: newSmartTransport(),
		},
	}
}

func (s *LauncherServer) Start(port int) error {
	listener, err := listenLoopback(port)
	if err != nil {
		return err
	}
	origin := "http://" + listener.Addr().String()
	s.mu.Lock()
	s.listener = listener
	s.origin = origin
	s.server = &http.Server{Handler: s}
	s.mu.Unlock()

	go func() {
		_ = s.server.Serve(listener)
	}()
	return nil
}

func (s *LauncherServer) AttachOrigin(origin string) {
	s.mu.Lock()
	s.origin = strings.TrimRight(strings.TrimSpace(origin), "/")
	s.mu.Unlock()
}

func (s *LauncherServer) Origin() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.origin
}

func (s *LauncherServer) URL() string {
	return s.Origin() + "/"
}

func (s *LauncherServer) Shutdown(ctx context.Context) error {
	s.mu.RLock()
	srv := s.server
	s.mu.RUnlock()
	if srv == nil {
		return nil
	}
	return srv.Shutdown(ctx)
}

func (s *LauncherServer) checkOrigin(r *http.Request, requireOrigin bool) bool {
	if strings.EqualFold(r.Header.Get("Sec-Fetch-Site"), "cross-site") {
		return false
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return !requireOrigin
	}
	return sameOrigin(origin, s.Origin())
}

func (s *LauncherServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	switch {
	case path == "/" || path == "/index.html":
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = w.Write(launcherHTML)
		}
		return

	case path == "/__launcher/api/state":
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !s.checkOrigin(r, false) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "forbidden origin"})
			return
		}
		s.handleState(w)
		return

	case path == "/__launcher/api/apps":
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !s.checkOrigin(r, true) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "forbidden origin"})
			return
		}
		s.handleUpsertApp(w, r)
		return

	case path == "/__launcher/api/import-manifest":
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !s.checkOrigin(r, true) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "forbidden origin"})
			return
		}
		s.handleImportManifest(w, r)
		return

	case path == "/__launcher/api/describe-tailcat":
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !s.checkOrigin(r, true) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "forbidden origin"})
			return
		}
		s.handleDescribeTailcat(w, r)
		return

	case path == "/__launcher/api/pending-link/choose":
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !s.checkOrigin(r, true) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "forbidden origin"})
			return
		}
		s.handleChoosePendingLink(w, r)
		return

	case path == "/__launcher/api/pending-link/dismiss":
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !s.checkOrigin(r, true) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "forbidden origin"})
			return
		}
		s.handleDismissPendingLink(w, r)
		return

	case strings.HasPrefix(path, "/__launcher/api/apps/"):
		if !s.checkOrigin(r, true) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "forbidden origin"})
			return
		}
		s.handleAppAction(w, r, strings.TrimPrefix(path, "/__launcher/api/apps/"))
		return

	default:
		http.NotFound(w, r)
	}
}

func (s *LauncherServer) handleState(w http.ResponseWriter) {
	var apps []LauncherAppState
	if s.hooks.GetStates != nil {
		apps = s.hooks.GetStates()
	} else {
		list := s.registry.List()
		apps = make([]LauncherAppState, len(list))
		for i, m := range list {
			apps[i] = LauncherAppState{Manifest: m}
		}
	}
	shellName := s.hooks.ShellName
	if shellName == "" {
		shellName = "TShell"
	}
	var pendingLink *LauncherPendingLinkView
	if s.hooks.GetPendingLink != nil {
		pendingLink = s.hooks.GetPendingLink()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"shellName":     shellName,
		"gatewayDomain": s.hooks.GatewayDomain,
		"apps":          apps,
		"pendingLink":   pendingLink,
	})
}

func (s *LauncherServer) handleChoosePendingLink(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4*1024)
	var req struct {
		ID    string `json:"id"`
		AppID string `json:"appId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.ID) == "" || strings.TrimSpace(req.AppID) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request body"})
		return
	}
	if s.hooks.OnChoosePendingLink != nil {
		if err := s.hooks.OnChoosePendingLink(req.ID, req.AppID); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *LauncherServer) handleDismissPendingLink(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4*1024)
	var req struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request body"})
		return
	}
	if s.hooks.OnDismissPendingLink != nil {
		s.hooks.OnDismissPendingLink(req.ID)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *LauncherServer) handleUpsertApp(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxManifestFetchBytes)
	var req AppManifest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid app JSON"})
		return
	}
	saved, err := s.registry.Upsert(req)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if s.hooks.OnAppSaved != nil {
		s.hooks.OnAppSaved(saved)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "app": saved})
}

func (s *LauncherServer) handleAppAction(w http.ResponseWriter, r *http.Request, rest string) {
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		http.NotFound(w, r)
		return
	}
	appID := parts[0]

	if len(parts) == 1 && r.Method == http.MethodDelete {
		if s.hooks.OnDeleteApp != nil {
			if err := s.hooks.OnDeleteApp(appID); err != nil {
				status := http.StatusBadRequest
				if strings.Contains(err.Error(), "pinned") {
					status = http.StatusForbidden
				}
				writeJSON(w, status, map[string]any{"error": err.Error()})
				return
			}
		} else {
			if err := s.registry.Delete(appID); err != nil {
				status := http.StatusBadRequest
				if strings.Contains(err.Error(), "pinned") {
					status = http.StatusForbidden
				}
				writeJSON(w, status, map[string]any{"error": err.Error()})
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}

	if len(parts) != 2 || r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	action := parts[1]
	switch action {
	case "launch":
		if s.hooks.OnLaunchApp != nil {
			if err := s.hooks.OnLaunchApp(appID); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	case "close":
		if s.hooks.OnCloseApp != nil {
			if err := s.hooks.OnCloseApp(appID); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	case "reset":
		var saved AppManifest
		var err error
		if s.hooks.OnResetApp != nil {
			saved, err = s.hooks.OnResetApp(appID)
		} else {
			saved, err = s.registry.ResetURL(appID)
		}
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "app": saved})
	case "clear-cache":
		if s.hooks.OnClearApp != nil {
			if err := s.hooks.OnClearApp(appID); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	default:
		http.NotFound(w, r)
	}
}

func (s *LauncherServer) handleImportManifest(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 8*1024)
	var req struct {
		URL string `json:"url"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request body"})
		return
	}
	manifestURL, err := NormalizeWebURL(req.URL)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	httpReq, err := http.NewRequestWithContext(r.Context(), http.MethodGet, manifestURL, nil)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	httpReq.Header.Set("Accept", "application/json")
	resp, err := s.httpClient.Do(httpReq)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": fmt.Sprintf("failed to fetch manifest: %v", err)})
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": fmt.Sprintf("manifest returned HTTP %d", resp.StatusCode)})
		return
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxManifestFetchBytes+1))
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "failed to read manifest body"})
		return
	}
	if len(body) > maxManifestFetchBytes {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "manifest exceeds 64 KB limit"})
		return
	}
	draft, err := ParseExternalManifestJSON(body)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	draft.ManifestURL = manifestURL
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "draft": draft})
}

func (s *LauncherServer) handleDescribeTailcat(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 24*1024)
	var req struct {
		Address string `json:"address"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request body"})
		return
	}
	desc, err := DescribeTailcatAddress(strings.TrimSpace(req.Address))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"description": desc})
}
