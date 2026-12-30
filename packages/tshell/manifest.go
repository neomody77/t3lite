package tshell

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/tailscale/tailcat"
)

const (
	DefaultLauncherPort = 49370
	DefaultFirstAppPort = 49372
	ShellURLScheme      = "tshell"
	RegistryFileName    = "apps.json"
	DefaultWindowWidth  = 1280
	DefaultWindowHeight = 860
)

type EntryType string

const (
	EntryTypeURL     EntryType = "url"
	EntryTypeTailcat EntryType = "tailcat"
)

type Permission string

const (
	PermTailcat           Permission = "tailcat"
	PermSecrets           Permission = "secrets"
	PermShellOpenExternal Permission = "shell.openExternal"
	PermShellPickFolder   Permission = "shell.pickFolder"
	PermShellOpenURL      Permission = "shell.openUrl"
	PermShellWindow       Permission = "shell.window"
)

var (
	appIDPattern  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,47}$`)
	schemePattern = regexp.MustCompile(`^[a-z][a-z0-9+.-]{0,31}$`)
	accentPattern = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

	reservedSchemes = map[string]bool{
		"http":         true,
		"https":        true,
		"mailto":       true,
		"file":         true,
		"javascript":   true,
		"data":         true,
		"about":        true,
		"blob":         true,
		ShellURLScheme: true,
	}

	validPermissions = map[Permission]bool{
		PermTailcat:           true,
		PermSecrets:           true,
		PermShellOpenExternal: true,
		PermShellPickFolder:   true,
		PermShellOpenURL:      true,
		PermShellWindow:       true,
	}
)

func DefaultUserPermissions() []Permission {
	return []Permission{PermShellOpenExternal, PermShellWindow}
}

func AllPermissions() []Permission {
	return []Permission{
		PermTailcat,
		PermSecrets,
		PermShellOpenExternal,
		PermShellPickFolder,
		PermShellOpenURL,
		PermShellWindow,
	}
}

func ValidatePermissions(perms []Permission) ([]Permission, error) {
	if len(perms) == 0 {
		return []Permission{}, nil
	}
	seen := make(map[Permission]bool, len(perms))
	out := make([]Permission, 0, len(perms))
	for _, raw := range perms {
		p := Permission(strings.TrimSpace(string(raw)))
		if p == "" {
			continue
		}
		if !validPermissions[p] {
			return nil, fmt.Errorf("unknown permission: %q", p)
		}
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out, nil
}

type TailcatEntry struct {
	Address    string `json:"address"`
	RemotePort int    `json:"remotePort"`
	Path       string `json:"path,omitempty"`
}

type AppManifest struct {
	ID             string        `json:"id"`
	Name           string        `json:"name"`
	Description    string        `json:"description,omitempty"`
	Icon           string        `json:"icon,omitempty"`
	Accent         string        `json:"accent,omitempty"`
	EntryType      EntryType     `json:"entryType"`
	URL            string        `json:"url,omitempty"`
	DefaultURL     string        `json:"defaultUrl,omitempty"`
	Tailcat        *TailcatEntry `json:"tailcat,omitempty"`
	Port           int           `json:"port"`
	Schemes        []string      `json:"schemes,omitempty"`
	Permissions    []Permission  `json:"permissions"`
	LegacyT3Bridge bool          `json:"legacyT3Bridge,omitempty"`
	Builtin        bool          `json:"builtin,omitempty"`
	Pinned         bool          `json:"pinned,omitempty"`
	Width          int           `json:"width,omitempty"`
	Height         int           `json:"height,omitempty"`
	ManifestURL    string        `json:"manifestUrl,omitempty"`
}

func (m AppManifest) HasPermission(p Permission) bool {
	return slices.Contains(m.Permissions, p)
}

func (m AppManifest) Clone() AppManifest {
	out := m
	if m.Tailcat != nil {
		tc := *m.Tailcat
		out.Tailcat = &tc
	}
	if m.Schemes != nil {
		out.Schemes = slices.Clone(m.Schemes)
	}
	if m.Permissions != nil {
		out.Permissions = slices.Clone(m.Permissions)
	}
	return out
}

func NormalizeWebURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("web URL must not be empty")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("invalid web URL: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", errors.New("web URL must use http:// or https://")
	}
	if u.Host == "" {
		return "", errors.New("web URL must include a host")
	}
	if u.User != nil {
		return "", errors.New("web URL must not include credentials")
	}
	u.Scheme = scheme
	u.Fragment = ""
	if u.Path == "/" {
		u.Path = ""
	}
	return u.String(), nil
}

func NormalizeAppID(raw string) (string, error) {
	id := strings.ToLower(strings.TrimSpace(raw))
	if id == "" {
		return "", errors.New("app id must not be empty")
	}
	switch id {
	case "launcher", "__launcher", "install", "app", "open":
		return "", fmt.Errorf("reserved app id: %q", id)
	}
	if !appIDPattern.MatchString(id) {
		return "", errors.New("app id must match [a-z0-9][a-z0-9-]{0,47}")
	}
	return id, nil
}

func ValidateTailcatEntry(tc *TailcatEntry) (*TailcatEntry, error) {
	if tc == nil {
		return nil, errors.New("tailcat configuration is required")
	}
	addr := strings.TrimSpace(tc.Address)
	if len(addr) > 16384 || !strings.HasPrefix(addr, "tc") {
		return nil, errors.New("invalid tailcat address")
	}
	if _, err := tailcat.ParseAddr(tailcat.Addr(addr)); err != nil {
		return nil, fmt.Errorf("invalid tailcat address: %w", err)
	}
	if tc.RemotePort < 1 || tc.RemotePort > 65535 {
		return nil, errors.New("tailcat remotePort must be between 1 and 65535")
	}
	path := strings.TrimSpace(tc.Path)
	if path != "" {
		if !strings.HasPrefix(path, "/") {
			path = "/" + path
		}
		if strings.HasPrefix(path, "//") {
			return nil, errors.New("tailcat path must not start with //")
		}
	}
	return &TailcatEntry{
		Address:    addr,
		RemotePort: tc.RemotePort,
		Path:       path,
	}, nil
}

func normalizeSchemes(schemes []string) ([]string, error) {
	if len(schemes) == 0 {
		return nil, nil
	}
	seen := make(map[string]bool, len(schemes))
	out := make([]string, 0, len(schemes))
	for _, raw := range schemes {
		s := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(raw), "://"))
		s = strings.TrimSuffix(s, ":")
		if s == "" {
			continue
		}
		if reservedSchemes[s] {
			return nil, fmt.Errorf("reserved URL scheme: %q", s)
		}
		if !schemePattern.MatchString(s) {
			return nil, fmt.Errorf("invalid URL scheme: %q", s)
		}
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

func normalizeManifest(m AppManifest) (AppManifest, error) {
	id, err := NormalizeAppID(m.ID)
	if err != nil {
		return AppManifest{}, err
	}
	m.ID = id
	m.Name = strings.TrimSpace(m.Name)
	if m.Name == "" {
		return AppManifest{}, errors.New("app name must not be empty")
	}
	m.Description = strings.TrimSpace(m.Description)
	m.Icon = strings.TrimSpace(m.Icon)
	if accent := strings.TrimSpace(m.Accent); accent != "" {
		if !accentPattern.MatchString(accent) {
			return AppManifest{}, errors.New("accent must be a #RRGGBB hex color")
		}
		m.Accent = strings.ToLower(accent)
	} else {
		m.Accent = ""
	}
	if m.EntryType == "" {
		m.EntryType = EntryTypeURL
	}
	switch m.EntryType {
	case EntryTypeURL:
		normalized, err := NormalizeWebURL(m.URL)
		if err != nil {
			return AppManifest{}, err
		}
		m.URL = normalized
		m.Tailcat = nil
		if strings.TrimSpace(m.DefaultURL) != "" {
			normDef, err := NormalizeWebURL(m.DefaultURL)
			if err != nil {
				return AppManifest{}, fmt.Errorf("invalid defaultUrl: %w", err)
			}
			m.DefaultURL = normDef
		} else {
			m.DefaultURL = ""
		}
	case EntryTypeTailcat:
		tc, err := ValidateTailcatEntry(m.Tailcat)
		if err != nil {
			return AppManifest{}, err
		}
		m.Tailcat = tc
		m.URL = ""
		m.DefaultURL = ""
	default:
		return AppManifest{}, fmt.Errorf("unsupported entryType: %q", m.EntryType)
	}

	schemes, err := normalizeSchemes(m.Schemes)
	if err != nil {
		return AppManifest{}, err
	}
	m.Schemes = schemes

	perms, err := ValidatePermissions(m.Permissions)
	if err != nil {
		return AppManifest{}, err
	}
	m.Permissions = perms

	if m.Width <= 0 {
		m.Width = DefaultWindowWidth
	}
	if m.Height <= 0 {
		m.Height = DefaultWindowHeight
	}
	if m.Port < 0 || m.Port > 65535 {
		return AppManifest{}, errors.New("port must be between 0 and 65535")
	}
	if m.Port == DefaultLauncherPort {
		return AppManifest{}, fmt.Errorf("port %d is reserved for launcher", DefaultLauncherPort)
	}
	if mu := strings.TrimSpace(m.ManifestURL); mu != "" {
		normMU, err := NormalizeWebURL(mu)
		if err != nil {
			return AppManifest{}, fmt.Errorf("invalid manifestUrl: %w", err)
		}
		m.ManifestURL = normMU
	} else {
		m.ManifestURL = ""
	}
	return m, nil
}

func ParseExternalManifestJSON(data []byte) (AppManifest, error) {
	var raw AppManifest
	if err := json.Unmarshal(data, &raw); err != nil {
		return AppManifest{}, fmt.Errorf("invalid manifest JSON: %w", err)
	}
	// Strip privileged fields so untrusted external manifests cannot escalate or hijack ports.
	raw.Builtin = false
	raw.Pinned = false
	raw.LegacyT3Bridge = false
	raw.Port = 0
	raw.DefaultURL = ""
	if raw.Permissions == nil {
		raw.Permissions = DefaultUserPermissions()
	}
	return normalizeManifest(raw)
}

type persistedRegistry struct {
	Apps []AppManifest `json:"apps"`
}

type Registry struct {
	mu           sync.RWMutex
	path         string
	launcherPort int
	apps         []AppManifest
	byID         map[string]int
}

type legacyWebConfig struct {
	WebURL string `json:"webUrl"`
}

func OpenRegistry(dataDir string, builtins []AppManifest, legacyWebConfigPath string) (*Registry, error) {
	return OpenRegistryWithLauncherPort(dataDir, builtins, legacyWebConfigPath, DefaultLauncherPort)
}

func OpenRegistryWithLauncherPort(dataDir string, builtins []AppManifest, legacyWebConfigPath string, launcherPort int) (*Registry, error) {
	if launcherPort <= 0 {
		launcherPort = DefaultLauncherPort
	}
	reg := &Registry{
		path:         filepath.Join(dataDir, RegistryFileName),
		launcherPort: launcherPort,
		byID:         make(map[string]int),
	}

	raw, err := os.ReadFile(reg.path)
	fileExisted := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read registry: %w", err)
	}

	dirty := false
	if fileExisted && len(strings.TrimSpace(string(raw))) > 0 {
		var disk persistedRegistry
		if err := json.Unmarshal(raw, &disk); err != nil {
			return nil, fmt.Errorf("parse registry: %w", err)
		}
		for _, entry := range disk.Apps {
			norm, err := normalizeManifest(entry)
			if err != nil {
				return nil, fmt.Errorf("invalid persisted app %q: %w", entry.ID, err)
			}
			if norm.Port == 0 {
				norm.Port = reg.allocatePortLocked(0)
				dirty = true
			}
			reg.byID[norm.ID] = len(reg.apps)
			reg.apps = append(reg.apps, norm)
		}
	}

	legacyURL := ""
	if !fileExisted && strings.TrimSpace(legacyWebConfigPath) != "" {
		if lraw, lerr := os.ReadFile(legacyWebConfigPath); lerr == nil && len(strings.TrimSpace(string(lraw))) > 0 {
			var cfg legacyWebConfig
			if json.Unmarshal(lraw, &cfg) == nil {
				if norm, nerr := NormalizeWebURL(cfg.WebURL); nerr == nil {
					legacyURL = norm
				}
			}
		}
	}

	for i, rawBuiltin := range builtins {
		b, err := normalizeManifest(rawBuiltin)
		if err != nil {
			return nil, fmt.Errorf("invalid builtin app %q: %w", rawBuiltin.ID, err)
		}
		if idx, exists := reg.byID[b.ID]; exists {
			existing := reg.apps[idx]
			changed := false
			if existing.DefaultURL != b.DefaultURL {
				existing.DefaultURL = b.DefaultURL
				changed = true
			}
			if !existing.Builtin && b.Builtin {
				existing.Builtin = true
				changed = true
			}
			if !existing.Pinned && b.Pinned {
				existing.Pinned = true
				changed = true
			}
			if !existing.LegacyT3Bridge && b.LegacyT3Bridge {
				existing.LegacyT3Bridge = true
				changed = true
			}
			if changed {
				reg.apps[idx] = existing
				dirty = true
			}
			continue
		}
		if i == 0 && legacyURL != "" && b.EntryType == EntryTypeURL {
			b.URL = legacyURL
		}
		if b.Port == 0 || reg.portInUseLocked(b.Port, "") {
			b.Port = reg.allocatePortLocked(0)
		}
		reg.byID[b.ID] = len(reg.apps)
		reg.apps = append(reg.apps, b)
		dirty = true
	}

	if dirty || !fileExisted {
		if err := reg.persistLocked(); err != nil {
			return nil, err
		}
	}
	return reg, nil
}

func (r *Registry) Path() string {
	return r.path
}

func (r *Registry) List() []AppManifest {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]AppManifest, len(r.apps))
	for i, a := range r.apps {
		out[i] = a.Clone()
	}
	return out
}

func (r *Registry) Get(id string) (AppManifest, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	idx, ok := r.byID[strings.ToLower(strings.TrimSpace(id))]
	if !ok {
		return AppManifest{}, false
	}
	return r.apps[idx].Clone(), true
}

func (r *Registry) Upsert(m AppManifest) (AppManifest, error) {
	norm, err := normalizeManifest(m)
	if err != nil {
		return AppManifest{}, err
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	if idx, exists := r.byID[norm.ID]; exists {
		existing := r.apps[idx]
		norm.Builtin = existing.Builtin
		norm.Pinned = existing.Pinned
		norm.LegacyT3Bridge = existing.LegacyT3Bridge
		norm.DefaultURL = existing.DefaultURL
		if norm.Port == 0 {
			norm.Port = existing.Port
		}
	} else {
		// New apps created through Upsert cannot forge privileged flags.
		norm.Builtin = false
		norm.Pinned = false
		norm.LegacyT3Bridge = false
		if norm.Port == 0 || r.portInUseLocked(norm.Port, "") {
			norm.Port = r.allocatePortLocked(0)
		}
	}

	if r.portInUseLocked(norm.Port, norm.ID) {
		return AppManifest{}, fmt.Errorf("port %d is already assigned to another app", norm.Port)
	}
	if err := r.checkSchemeConflictsLocked(norm.ID, norm.Schemes); err != nil {
		return AppManifest{}, err
	}

	prevApps := make([]AppManifest, len(r.apps))
	for i, a := range r.apps {
		prevApps[i] = a.Clone()
	}
	if idx, exists := r.byID[norm.ID]; exists {
		r.apps[idx] = norm.Clone()
	} else {
		r.byID[norm.ID] = len(r.apps)
		r.apps = append(r.apps, norm.Clone())
	}
	if err := r.persistLocked(); err != nil {
		r.apps = prevApps
		r.rebuildIndexLocked()
		return AppManifest{}, err
	}
	return norm.Clone(), nil
}

func (r *Registry) Delete(id string) error {
	target := strings.ToLower(strings.TrimSpace(id))
	r.mu.Lock()
	defer r.mu.Unlock()

	idx, ok := r.byID[target]
	if !ok {
		return fmt.Errorf("app not found: %q", target)
	}
	if r.apps[idx].Pinned {
		return fmt.Errorf("cannot delete pinned app: %q", target)
	}
	prevApps := make([]AppManifest, len(r.apps))
	for i, a := range r.apps {
		prevApps[i] = a.Clone()
	}
	r.apps = append(r.apps[:idx], r.apps[idx+1:]...)
	r.rebuildIndexLocked()
	if err := r.persistLocked(); err != nil {
		r.apps = prevApps
		r.rebuildIndexLocked()
		return err
	}
	return nil
}

func (r *Registry) UpdateURL(id, rawURL string) (AppManifest, error) {
	normalized, err := NormalizeWebURL(rawURL)
	if err != nil {
		return AppManifest{}, err
	}
	target := strings.ToLower(strings.TrimSpace(id))
	r.mu.Lock()
	defer r.mu.Unlock()

	idx, ok := r.byID[target]
	if !ok {
		return AppManifest{}, fmt.Errorf("app not found: %q", target)
	}
	if r.apps[idx].EntryType != EntryTypeURL {
		return AppManifest{}, fmt.Errorf("app %q does not use a URL entry", target)
	}
	prev := r.apps[idx].URL
	r.apps[idx].URL = normalized
	if err := r.persistLocked(); err != nil {
		r.apps[idx].URL = prev
		return AppManifest{}, err
	}
	return r.apps[idx].Clone(), nil
}

func (r *Registry) ResetURL(id string) (AppManifest, error) {
	target := strings.ToLower(strings.TrimSpace(id))
	r.mu.Lock()
	defer r.mu.Unlock()

	idx, ok := r.byID[target]
	if !ok {
		return AppManifest{}, fmt.Errorf("app not found: %q", target)
	}
	def := r.apps[idx].DefaultURL
	if def == "" {
		return AppManifest{}, fmt.Errorf("app %q has no default URL", target)
	}
	prev := r.apps[idx].URL
	r.apps[idx].URL = def
	if err := r.persistLocked(); err != nil {
		r.apps[idx].URL = prev
		return AppManifest{}, err
	}
	return r.apps[idx].Clone(), nil
}

func (r *Registry) FindByScheme(rawURL string) (AppManifest, bool) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return AppManifest{}, false
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return AppManifest{}, false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme == "" || reservedSchemes[scheme] {
		return AppManifest{}, false
	}

	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, app := range r.apps {
		for _, regScheme := range app.Schemes {
			if scheme == regScheme {
				return app.Clone(), true
			}
			// Preserve legacy t3lite-* / t3code-* scheme prefix matching for T3Lite.
			if (regScheme == "t3lite" || regScheme == "t3code") && strings.HasPrefix(scheme, regScheme) {
				return app.Clone(), true
			}
		}
	}
	return AppManifest{}, false
}

func (r *Registry) CanHandleDeepLink(rawURL string) bool {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return false
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return false
	}
	if strings.ToLower(u.Scheme) == ShellURLScheme {
		return true
	}
	_, ok := r.FindByScheme(trimmed)
	return ok
}

func (r *Registry) allocatePortLocked(preferred int) int {
	if preferred > 0 && preferred != r.launcherPort && !r.portInUseLocked(preferred, "") {
		return preferred
	}
	used := make(map[int]bool, len(r.apps)+1)
	used[r.launcherPort] = true
	for _, a := range r.apps {
		used[a.Port] = true
	}
	for p := DefaultFirstAppPort; p <= 65535; p++ {
		if !used[p] {
			return p
		}
	}
	return 0
}

func (r *Registry) portInUseLocked(port int, excludeID string) bool {
	if port == r.launcherPort {
		return true
	}
	for _, a := range r.apps {
		if a.ID != excludeID && a.Port == port {
			return true
		}
	}
	return false
}

func (r *Registry) checkSchemeConflictsLocked(appID string, schemes []string) error {
	if len(schemes) == 0 {
		return nil
	}
	wanted := make(map[string]bool, len(schemes))
	for _, s := range schemes {
		wanted[s] = true
	}
	for _, a := range r.apps {
		if a.ID == appID {
			continue
		}
		for _, s := range a.Schemes {
			if wanted[s] {
				return fmt.Errorf("URL scheme %q is already registered by %q", s, a.ID)
			}
		}
	}
	return nil
}

func (r *Registry) rebuildIndexLocked() {
	clear(r.byID)
	for i, a := range r.apps {
		r.byID[a.ID] = i
	}
}

func (r *Registry) persistLocked() error {
	sorted := make([]AppManifest, len(r.apps))
	copy(sorted, r.apps)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].Pinned != sorted[j].Pinned {
			return sorted[i].Pinned
		}
		return i < j
	})
	encoded, err := json.MarshalIndent(persistedRegistry{Apps: sorted}, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(r.path, encoded, ".apps-*.tmp")
}
