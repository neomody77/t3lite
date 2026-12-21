package provider

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

const (
	antigravityAppDataDirName  = "antigravity-acp"
	antigravityMaxModels       = 200
	antigravityProbeMinTimeout = 30 * time.Second
	antigravityMaxArchiveBytes = 512 << 20
)

var (
	antigravityManifestBase    = "https://antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests"
	antigravityDownloadPrefix  = "https://storage.googleapis.com/antigravity-public/antigravity-cli/"
	antigravityTempMaxAge      = 24 * time.Hour
	antigravityHTTPClient      = &http.Client{Timeout: 5 * time.Minute}
	antigravityAuthURLPattern  = regexp.MustCompile(`https://accounts\.google\.com/[^\s"'<>]+`)
	antigravityBinaryOverride  string
	antigravityVersionOverride func() (string, string, bool, error)
)

type antigravityManifest struct {
	Version string `json:"version"`
	URL     string `json:"url"`
	SHA512  string `json:"sha512"`
}

type antigravityModelsCache struct {
	CheckedAt string         `json:"checkedAt"`
	Version   string         `json:"version,omitempty"`
	Models    []acpModelInfo `json:"models"`
}

func antigravityBinaryName() string {
	if runtime.GOOS == "windows" {
		return "agy.exe"
	}
	return "antigravity"
}

func antigravityManagedBinDir(baseDir string) string {
	return filepath.Join(baseDir, "provider-managed", "antigravity", "bin")
}

func antigravityManagedBinaryPath(baseDir string) string {
	return filepath.Join(antigravityManagedBinDir(baseDir), antigravityBinaryName())
}

func antigravityDefaultBinary(baseDir string) string {
	if antigravityBinaryOverride != "" {
		return antigravityBinaryOverride
	}
	managed := antigravityManagedBinaryPath(baseDir)
	if info, err := os.Stat(managed); err == nil && !info.IsDir() {
		return managed
	}
	return antigravityBinaryName()
}

func antigravityProfileSlug(instanceID string) string {
	clean := strings.TrimSpace(instanceID)
	if clean == "" || clean == "antigravity" {
		return "antigravity"
	}
	var b strings.Builder
	for _, r := range clean {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	sum := sha256.Sum256([]byte(clean))
	return b.String() + "-" + hex.EncodeToString(sum[:4])
}

func antigravityProfileDir(baseDir, instanceID, explicitHome string) string {
	if explicitHome != "" {
		return explicitHome
	}
	return filepath.Join(baseDir, "userdata", "providers", "antigravity", antigravityProfileSlug(instanceID))
}

func antigravityTokenPath(profile string) string {
	return filepath.Join(profile, antigravityAppDataDirName, "acp_token.json")
}

func antigravityModelsCachePath(profile string) string {
	return filepath.Join(profile, antigravityAppDataDirName, "models-cache.json")
}

var errAntigravityAuthRequired = errors.New("Antigravity authentication required")

func antigravityCLITokenPath(profile string) string {
	return filepath.Join(profile, antigravityAppDataDirName, "antigravity-oauth-token")
}

func antigravityHasStoredToken(profile string) bool {
	for _, path := range []string{antigravityCLITokenPath(profile), antigravityTokenPath(profile)} {
		if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() && info.Size() > 0 {
			return true
		}
	}
	return false
}

func antigravityHasConfiguredAPIKey(cfg instanceConfig) bool {
	for _, entry := range cfg.env {
		if key, val, ok := strings.Cut(entry, "="); ok && key == "GEMINI_API_KEY" && strings.TrimSpace(val) != "" {
			return true
		}
	}
	return false
}

func antigravityConfiguredAuthMethod(cfg instanceConfig) string {
	method := strings.TrimSpace(str(cfg.raw["authMethod"]))
	if method == "" {
		if config := obj(cfg.raw["config"]); config != nil {
			method = strings.TrimSpace(str(config["authMethod"]))
		}
	}
	return method
}

func ensureAntigravityProfile(profile string) error {
	if err := privateDirectory(profile); err != nil {
		return err
	}
	if err := privateDirectory(filepath.Join(profile, antigravityAppDataDirName)); err != nil {
		return err
	}
	settingsPath := filepath.Join(profile, "settings.json")
	if _, err := os.Stat(settingsPath); errors.Is(err, os.ErrNotExist) {
		if err := os.WriteFile(settingsPath, []byte("{}\n"), 0o600); err != nil {
			return err
		}
	}
	return nil
}

func sweepAntigravityTempRoot(tmpRoot string) {
	entries, err := os.ReadDir(tmpRoot)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-antigravityTempMaxAge)
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		info, err := entry.Info()
		if err == nil && info.ModTime().Before(cutoff) {
			_ = os.RemoveAll(filepath.Join(tmpRoot, entry.Name()))
		}
	}
}

func setupAntigravityRuntime(baseDir, instanceID string, cfg instanceConfig, forLogin bool) (instanceConfig, string, func(), error) {
	profile := antigravityProfileDir(baseDir, instanceID, cfg.home)
	if err := ensureAntigravityProfile(profile); err != nil {
		return cfg, profile, nil, err
	}
	tmpRoot := filepath.Join(baseDir, "userdata", "antigravity-tmp")
	if err := privateDirectory(tmpRoot); err != nil {
		return cfg, profile, nil, err
	}
	sweepAntigravityTempRoot(tmpRoot)

	seed := fmt.Sprintf("%s:%d", instanceID, time.Now().UnixNano())
	sum := sha256.Sum256([]byte(seed))
	tmpDir := filepath.Join(tmpRoot, hex.EncodeToString(sum[:6]))
	if err := privateDirectory(tmpDir); err != nil {
		return cfg, profile, nil, err
	}
	cleanup := func() {
		_ = os.RemoveAll(tmpDir)
	}

	out := cfg
	out.home = profile
	out.env = filterAntigravityEnv(cfg.env, profile, tmpDir, forLogin || antigravityConfiguredAuthMethod(cfg) == "oauth-personal" || (antigravityConfiguredAuthMethod(cfg) == "" && antigravityHasStoredToken(profile)))
	return out, profile, cleanup, nil
}

func isScrubbedAntigravityEnvKey(key string) bool {
	for _, prefix := range []string{"ANTHROPIC_", "OPENAI_", "CODEX_", "CLAUDE_", "XDG_"} {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}

func filterAntigravityEnv(existing []string, profile, tmpDir string, forLogin bool) []string {
	merged := map[string]string{}
	var order []string
	set := func(k, v string) {
		if _, ok := merged[k]; !ok {
			order = append(order, k)
		}
		merged[k] = v
	}
	for _, entry := range existing {
		k, v, ok := strings.Cut(entry, "=")
		if !ok || k == "" || isScrubbedAntigravityEnvKey(k) {
			continue
		}
		if forLogin && (k == "DISPLAY" || k == "WAYLAND_DISPLAY" || k == "GEMINI_API_KEY" || k == "GOOGLE_API_KEY") {
			continue
		}
		set(k, v)
	}
	set("GEMINI_HOME", profile)
	set("TMPDIR", tmpDir)
	set("TEMP", tmpDir)
	set("TMP", tmpDir)
	set("AGY_ACP_FORCE_FILE_STORAGE", "1")
	if forLogin {
		set("SSH_CONNECTION", "127.0.0.1 0 127.0.0.1 0")
	}
	out := make([]string, 0, len(order))
	for _, k := range order {
		if forLogin && (k == "DISPLAY" || k == "WAYLAND_DISPLAY" || k == "GEMINI_API_KEY" || k == "GOOGLE_API_KEY") {
			continue
		}
		out = append(out, k+"="+merged[k])
	}
	return out
}

func antigravityFlavor(profile string) acpFlavor {
	return acpFlavor{
		driver:      "antigravity",
		displayName: "Antigravity",
		startArgs: func(cfg instanceConfig) []string {
			args := []string{
				"acp",
				"--gemini-dir", profile,
				"--app-data-dir", antigravityAppDataDirName,
			}
			return append(args, cfg.args...)
		},
		clientCapabilities: map[string]any{
			"fs":       map[string]any{"readTextFile": false, "writeTextFile": false},
			"terminal": false,
		},
		clientInfo: map[string]any{
			"name":    "t3lite",
			"title":   "T3lite",
			"version": "0.1.0",
		},
		supportsLoadSession:   true,
		supportsResumeSession: true,
		preferAuthMethod: func(cfg instanceConfig, available []string) string {
			configured := antigravityConfiguredAuthMethod(cfg)
			if configured != "" && hasString(available, configured) {
				return configured
			}
			if antigravityHasConfiguredAPIKey(cfg) && hasString(available, "gemini-api-key") && !antigravityHasStoredToken(profile) {
				return "gemini-api-key"
			}
			if hasString(available, "oauth-personal") {
				return "oauth-personal"
			}
			if len(available) > 0 {
				return available[0]
			}
			return ""
		},
		resolveMode: func(runtimeMode, interactionMode string, availableModes []string) (string, bool) {
			if interactionMode == "plan" && hasString(availableModes, "plan") {
				return "plan", true
			}
			// Antigravity ACP rejects "yolo" and "auto_edit"; enforce full-access /
			// auto-accept-edits in session/request_permission instead.
			if runtimeMode == "auto" && hasString(availableModes, "auto") {
				return "auto", true
			}
			if len(availableModes) == 0 || hasString(availableModes, "default") {
				return "default", true
			}
			return availableModes[0], true
		},
		autoApprove: func(runtimeMode string, toolCall map[string]any, options []acpOption) (string, bool) {
			switch runtimeMode {
			case "full-access", "auto":
				if id, ok := pickACPOptionByKinds(options, "allow_always", "allow_once"); ok {
					return id, true
				}
				for _, opt := range options {
					if !strings.HasPrefix(opt.Kind, "reject") {
						return opt.OptionID, true
					}
				}
			case "auto-accept-edits":
				if strings.EqualFold(str(toolCall["kind"]), "edit") {
					if id, ok := pickACPOptionByKinds(options, "allow_once", "allow_always"); ok {
						return id, true
					}
					for _, opt := range options {
						if !strings.HasPrefix(opt.Kind, "reject") {
							return opt.OptionID, true
						}
					}
				}
			}
			return "", false
		},
		parseQuestion: func(toolCall map[string]any, options []acpOption) (map[string]any, bool) {
			tcID := str(toolCall["toolCallId"])
			if !strings.HasPrefix(tcID, "interaction_") {
				return nil, false
			}
			title := str(toolCall["title"])
			if title == "" {
				title = "Choose an option"
			}
			header := str(toolCall["kind"])
			if header == "" {
				header = "Question"
			}
			qOpts := make([]any, 0, len(options))
			for _, opt := range options {
				label := opt.Name
				if label == "" {
					label = opt.OptionID
				}
				entry := map[string]any{
					"id":    opt.OptionID,
					"label": label,
				}
				if opt.Description != "" {
					entry["description"] = opt.Description
				}
				qOpts = append(qOpts, entry)
			}
			if len(qOpts) == 0 {
				return nil, false
			}
			return map[string]any{
				"title": title,
				"questions": []any{map[string]any{
					"id":       tcID,
					"header":   header,
					"question": title,
					"options":  qOpts,
				}},
			}, true
		},
	}
}

func (m *Manager) runAntigravity(ctx context.Context, req Request, cfg instanceConfig, run *activeRun, emit eventSink) error {
	preparedCfg, profile, cleanup, err := setupAntigravityRuntime(m.config.BaseDir, req.ProviderInstanceID, cfg, false)
	if err != nil {
		return err
	}
	defer cleanup()
	return m.runACP(ctx, req, preparedCfg, run, emit, antigravityFlavor(profile))
}

func (m *Manager) probeAntigravityControlVersion(ctx context.Context, id string, cfg instanceConfig) (string, error) {
	timeout := antigravityProbeMinTimeout
	if deadline, ok := ctx.Deadline(); ok {
		if rem := time.Until(deadline); rem > timeout {
			timeout = rem
		}
	}
	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	preparedCfg, _, cleanup, err := setupAntigravityRuntime(m.config.BaseDir, id, cfg, false)
	if err != nil {
		return "", err
	}
	defer cleanup()
	return m.probeControl(probeCtx, controlCommand(preparedCfg, m.config.BaseDir, "--version"))
}

func probeAntigravityVersion(ctx context.Context, baseDir, id string, cfg instanceConfig) (string, error) {
	timeout := antigravityProbeMinTimeout
	if deadline, ok := ctx.Deadline(); ok {
		if rem := time.Until(deadline); rem > timeout {
			timeout = rem
		}
	}
	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	preparedCfg, _, cleanup, err := setupAntigravityRuntime(baseDir, id, cfg, false)
	if err != nil {
		return "", err
	}
	defer cleanup()
	return collect(probeCtx, preparedCfg, baseDir, []string{"--version"})
}

func probeAntigravityModels(ctx context.Context, baseDir, id string, cfg instanceConfig) ([]acpModelInfo, error) {
	timeout := antigravityProbeMinTimeout
	if deadline, ok := ctx.Deadline(); ok {
		if rem := time.Until(deadline); rem > timeout {
			timeout = rem
		}
	}
	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	preparedCfg, profile, cleanup, err := setupAntigravityRuntime(baseDir, id, cfg, false)
	if err != nil {
		return nil, err
	}
	defer cleanup()

	cwd := filepath.Join(baseDir, "userdata", "antigravity-tmp")
	_ = privateDirectory(cwd)
	flavor := antigravityFlavor(profile)
	oauth := antigravityConfiguredAuthMethod(cfg) == "oauth-personal" || (antigravityConfiguredAuthMethod(cfg) == "" && antigravityHasStoredToken(profile))
	if oauth {
		flavor.preferAuthMethod = nil
	} // status checks never start a new OAuth flow
	s, err := startACPSession(probeCtx, preparedCfg, cwd, flavor, "", "approval-required", nil, nil)
	if err != nil {
		if oauth && errors.Is(err, errAntigravityAuthRequired) && probeCtx.Err() == nil {
			_ = saveAntigravityStatus(profile, id, cfg, "unauthenticated")
			_ = os.Remove(antigravityModelsCachePath(profile))
		}
		return nil, err
	}
	models := normalizeACPModelList(s.setup.Models)
	s.p.cancelProcess()
	s.p.close()

	if err := probeCtx.Err(); err != nil {
		return nil, err
	}
	if oauth {
		if err := saveAntigravityStatus(profile, id, cfg, "authenticated"); err != nil {
			oauthStage("status", "save_failed")
		}
	}
	if len(models) > 0 {
		_ = saveAntigravityCachedModels(baseDir, id, cfg, "", models)
	}
	return models, nil
}

func normalizeACPModelList(in []acpModelInfo) []acpModelInfo {
	if len(in) == 0 {
		return nil
	}
	out := make([]acpModelInfo, 0, min(len(in), antigravityMaxModels))
	seen := map[string]bool{}
	for _, m := range in {
		slug := strings.TrimSpace(m.ID)
		if slug == "" || seen[slug] || IsDisallowedModelSlug(slug) {
			continue
		}
		seen[slug] = true
		name := strings.TrimSpace(m.DisplayName)
		if name == "" {
			name = slug
		}
		out = append(out, acpModelInfo{
			ID:          slug,
			DisplayName: name,
			Description: strings.TrimSpace(m.Description),
		})
		if len(out) >= antigravityMaxModels {
			break
		}
	}
	return out
}

func loadAntigravityCachedModels(baseDir, id string, cfg instanceConfig) []map[string]any {
	profile := antigravityProfileDir(baseDir, id, cfg.home)
	raw, err := os.ReadFile(antigravityModelsCachePath(profile))
	if err != nil {
		return nil
	}
	var cache antigravityModelsCache
	if err := json.Unmarshal(raw, &cache); err != nil {
		return nil
	}
	normalized := normalizeACPModelList(cache.Models)
	if len(normalized) == 0 {
		return nil
	}
	out := make([]map[string]any, 0, len(normalized))
	for _, m := range normalized {
		item := map[string]any{
			"slug":              m.ID,
			"name":              m.DisplayName,
			"isCustom":          false,
			"supportsReasoning": true,
		}
		if m.Description != "" {
			item["description"] = m.Description
		}
		out = append(out, item)
	}
	return out
}

func saveAntigravityCachedModels(baseDir, id string, cfg instanceConfig, version string, models []acpModelInfo) error {
	profile := antigravityProfileDir(baseDir, id, cfg.home)
	if err := ensureAntigravityProfile(profile); err != nil {
		return err
	}
	normalized := normalizeACPModelList(models)
	if len(normalized) == 0 {
		return nil
	}
	payload := antigravityModelsCache{
		CheckedAt: time.Now().UTC().Format(time.RFC3339Nano),
		Version:   version,
		Models:    normalized,
	}
	data, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	cachePath := antigravityModelsCachePath(profile)
	tmp := cachePath + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, cachePath)
}

func antigravityPassiveAuth(baseDir, id string, cfg instanceConfig) map[string]any {
	profile := antigravityProfileDir(baseDir, id, cfg.home)
	configured := antigravityConfiguredAuthMethod(cfg)
	status := "unauthenticated"
	method := configured
	switch {
	case configured == "gemini-api-key" || (configured == "" && !antigravityHasStoredToken(profile) && antigravityHasConfiguredAPIKey(cfg)):
		method = "gemini-api-key"
		if antigravityHasConfiguredAPIKey(cfg) {
			status = "authenticated"
		}
	case configured == "oauth-personal" || (configured == "" && antigravityHasStoredToken(profile)):
		method = "oauth-personal"
		status = antigravityLastStatus(profile, id, cfg)
		if status == "unknown" && antigravityHasStoredToken(profile) {
			status = "authenticated"
		}
	case configured != "":
		status = "unknown"
	}
	out := map[string]any{"status": status}
	if method != "" {
		out["type"] = method
	}
	return out
}

var antigravityCode = regexp.MustCompile(`^[\w./~-]+$`)

func extractAntigravityOAuthCode(raw string) string {
	value := strings.TrimSpace(raw)
	if strings.HasPrefix(value, "http://") || strings.HasPrefix(value, "https://") {
		parsed, err := url.Parse(value)
		if err != nil || len(parsed.Query()["code"]) != 1 {
			return ""
		}
		value = parsed.Query().Get("code")
	}
	if len(value) > 2048 || !antigravityCode.MatchString(value) {
		return ""
	}
	return value
}

func antigravityLoginCommand(baseDir, id string, cfg instanceConfig) (ControlCommand, string, func(), error) {
	preparedCfg, profile, cleanup, err := setupAntigravityRuntime(baseDir, id, cfg, true)
	if err != nil {
		return ControlCommand{}, "", nil, err
	}
	return controlCommand(
		preparedCfg,
		baseDir,
		"acp",
		"--login",
		"--gemini-dir", profile,
		"--app-data-dir", antigravityAppDataDirName,
	), profile, cleanup, nil
}

func removeAntigravityAuth(baseDir, id string, cfg instanceConfig) error {
	profile := antigravityProfileDir(baseDir, id, cfg.home)
	for _, path := range []string{antigravityTokenPath(profile), antigravityCLITokenPath(profile), antigravityModelsCachePath(profile), antigravityStatusPath(profile)} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func antigravityPlatformSpec() (platform, exeName string, isTarGz bool, err error) {
	if antigravityVersionOverride != nil {
		return antigravityVersionOverride()
	}
	switch runtime.GOOS + "/" + runtime.GOARCH {
	case "darwin/arm64":
		return "darwin_arm64", "antigravity", true, nil
	case "darwin/amd64":
		return "darwin_amd64", "antigravity", true, nil
	case "linux/amd64":
		return "linux_amd64", "antigravity", true, nil
	case "linux/arm64":
		return "linux_arm64", "antigravity", true, nil
	case "windows/amd64":
		return "windows_amd64", "agy.exe", false, nil
	case "windows/arm64":
		return "windows_arm64", "agy.exe", false, nil
	default:
		return "", "", false, fmt.Errorf("unsupported Antigravity CLI platform %s/%s", runtime.GOOS, runtime.GOARCH)
	}
}

func (m *Manager) installAntigravityCLI(ctx context.Context, progress func(phase, message string)) (string, error) {
	return m.installAntigravityIntoDir(ctx, antigravityManagedBinDir(m.config.BaseDir), func(phase, msg string, _, _ int64) {
		if progress != nil {
			progress(phase, msg)
		}
	})
}

func (m *Manager) installAntigravityIntoDir(ctx context.Context, binDir string, progress func(phase, message string, downloaded, total int64)) (string, error) {
	report := func(phase, msg string, downloaded, total int64) {
		if progress != nil {
			progress(phase, msg, downloaded, total)
		}
	}
	platform, exeName, isTarGz, err := antigravityPlatformSpec()
	if err != nil {
		return "", err
	}
	manifestClient := antigravityManifestClient()
	downloadClient := antigravityDownloadClient()

	report("checking", "Fetching official Antigravity CLI manifest", 0, 0)
	manifestURL := strings.TrimRight(antigravityManifestBase, "/") + "/" + platform + ".json"
	manifest, err := fetchAntigravityManifest(ctx, manifestClient, manifestURL)
	if err != nil {
		return "", err
	}

	if err := privateDirectory(filepath.Join(m.config.BaseDir, "provider-managed")); err != nil {
		return "", err
	}
	if binDir == "" {
		binDir = antigravityManagedBinDir(m.config.BaseDir)
	}
	if err := privateDirectory(filepath.Dir(binDir)); err != nil {
		return "", err
	}
	if err := privateDirectory(binDir); err != nil {
		return "", err
	}

	report("downloading", fmt.Sprintf("Downloading Antigravity CLI %s", manifest.Version), 0, 0)
	downloadTmp, err := os.CreateTemp(binDir, "download-*.part")
	if err != nil {
		return "", err
	}
	downloadPath := downloadTmp.Name()
	defer os.Remove(downloadPath)

	var lastDownloaded, lastTotal int64
	if err := downloadAndVerifyAntigravity(ctx, downloadClient, manifest.URL, manifest.SHA512, downloadTmp, func(downloaded, total int64) {
		lastDownloaded = downloaded
		lastTotal = total
		report("downloading", fmt.Sprintf("Downloading Antigravity CLI %s", manifest.Version), downloaded, total)
	}); err != nil {
		_ = downloadTmp.Close()
		return "", err
	}
	if err := downloadTmp.Close(); err != nil {
		return "", err
	}

	destPath := filepath.Join(binDir, exeName)
	report("extracting", "Extracting verified Antigravity CLI", lastDownloaded, lastTotal)
	if isTarGz {
		if err := extractAntigravityTarGz(downloadPath, binDir, destPath, exeName); err != nil {
			return "", err
		}
	} else {
		stage := destPath + ".tmp"
		_ = os.Remove(stage)
		if err := os.Rename(downloadPath, stage); err != nil {
			return "", err
		}
		if err := os.Chmod(stage, 0o700); err != nil {
			_ = os.Remove(stage)
			return "", err
		}
		if err := os.Rename(stage, destPath); err != nil {
			_ = os.Remove(stage)
			return "", err
		}
	}
	return destPath, nil
}

func antigravityManifestClient() *http.Client {
	base := antigravityHTTPClient
	clone := *base
	clone.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		basePrefix := strings.TrimRight(antigravityManifestBase, "/") + "/"
		if !strings.HasPrefix(req.URL.String(), basePrefix) {
			return fmt.Errorf("disallowed manifest redirect target %q", req.URL.Host)
		}
		return nil
	}
	return &clone
}

func antigravityDownloadClient() *http.Client {
	base := antigravityHTTPClient
	clone := *base
	clone.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		if !strings.HasPrefix(req.URL.String(), antigravityDownloadPrefix) {
			return fmt.Errorf("disallowed download redirect target %q", req.URL.Host)
		}
		return nil
	}
	return &clone
}

type antigravityProgressWriter struct {
	total      int64
	downloaded int64
	lastEmit   int64
	onProgress func(downloaded, total int64)
}

func (w *antigravityProgressWriter) Write(p []byte) (int, error) {
	w.downloaded += int64(len(p))
	if w.onProgress != nil && w.downloaded-w.lastEmit >= 256<<10 {
		w.lastEmit = w.downloaded
		w.onProgress(w.downloaded, w.total)
	}
	return len(p), nil
}

func fetchAntigravityManifest(ctx context.Context, client *http.Client, manifestURL string) (antigravityManifest, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, manifestURL, nil)
	if err != nil {
		return antigravityManifest{}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return antigravityManifest{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return antigravityManifest{}, fmt.Errorf("manifest request returned HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return antigravityManifest{}, err
	}
	var manifest antigravityManifest
	if err := json.Unmarshal(body, &manifest); err != nil {
		return antigravityManifest{}, fmt.Errorf("invalid manifest JSON: %w", err)
	}
	manifest.Version = strings.TrimSpace(manifest.Version)
	manifest.URL = strings.TrimSpace(manifest.URL)
	manifest.SHA512 = strings.ToLower(strings.TrimSpace(manifest.SHA512))
	if manifest.Version == "" {
		return antigravityManifest{}, errors.New("manifest missing version")
	}
	if !strings.HasPrefix(manifest.URL, antigravityDownloadPrefix) {
		return antigravityManifest{}, fmt.Errorf("disallowed Antigravity download URL %q", manifest.URL)
	}
	parsed, err := url.Parse(manifest.URL)
	if err != nil || (parsed.Scheme != "https" && !strings.HasPrefix(manifest.URL, "http://127.0.0.1") && !strings.HasPrefix(manifest.URL, "http://localhost")) {
		return antigravityManifest{}, fmt.Errorf("invalid Antigravity download URL scheme in %q", manifest.URL)
	}
	rawSum, err := hex.DecodeString(manifest.SHA512)
	if err != nil || len(rawSum) != sha512.Size {
		return antigravityManifest{}, errors.New("manifest missing valid sha512 checksum")
	}
	return manifest, nil
}

func downloadAndVerifyAntigravity(ctx context.Context, client *http.Client, rawURL, expectedSHA512 string, out io.Writer, onProgress func(downloaded, total int64)) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download returned HTTP %d", resp.StatusCode)
	}
	total := resp.ContentLength
	if total < 0 {
		total = 0
	}
	if onProgress != nil {
		onProgress(0, total)
	}
	h := sha512.New()
	pw := &antigravityProgressWriter{total: total, onProgress: onProgress}
	limited := io.LimitReader(resp.Body, antigravityMaxArchiveBytes+1)
	written, err := io.Copy(io.MultiWriter(out, h, pw), limited)
	if err != nil {
		return err
	}
	if written > antigravityMaxArchiveBytes {
		return errors.New("Antigravity CLI download exceeds maximum allowed size")
	}
	if onProgress != nil {
		onProgress(written, total)
	}
	actual := hex.EncodeToString(h.Sum(nil))
	if actual != expectedSHA512 {
		return fmt.Errorf("Antigravity CLI checksum mismatch: got %s want %s", actual, expectedSHA512)
	}
	return nil
}

func extractAntigravityTarGz(archivePath, binDir, destPath, exeName string) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("invalid gzip archive: %w", err)
	}
	defer gz.Close()

	stageDir, err := os.MkdirTemp(binDir, "extract-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stageDir)

	tr := tar.NewReader(gz)
	var totalBytes int64
	var candidateExe string
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("invalid tar entry: %w", err)
		}
		if hdr.Typeflag == tar.TypeSymlink || hdr.Typeflag == tar.TypeLink {
			return fmt.Errorf("refusing symlink entry %q in Antigravity archive", hdr.Name)
		}
		rel, err := sanitizeArchiveRelPath(hdr.Name)
		if err != nil {
			return err
		}
		if rel == "." || rel == "" {
			continue
		}
		target := filepath.Join(stageDir, rel)
		if !strings.HasPrefix(target, stageDir+string(os.PathSeparator)) {
			return fmt.Errorf("archive entry escapes target directory: %q", hdr.Name)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o700); err != nil {
				return err
			}
		case tar.TypeReg:
			if hdr.Size < 0 || totalBytes+hdr.Size > antigravityMaxArchiveBytes {
				return errors.New("Antigravity archive extracted size exceeds limit")
			}
			totalBytes += hdr.Size
			if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
				return err
			}
			perm := os.FileMode(0o600)
			if hdr.Mode&0o111 != 0 || filepath.Base(rel) == exeName {
				perm = 0o700
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
			if err != nil {
				return err
			}
			if _, copyErr := io.Copy(out, io.LimitReader(tr, hdr.Size)); copyErr != nil {
				_ = out.Close()
				return copyErr
			}
			if err := out.Close(); err != nil {
				return err
			}
			if filepath.Base(rel) == exeName {
				candidateExe = target
			}
		}
	}
	if candidateExe == "" {
		return fmt.Errorf("Antigravity archive did not contain %q", exeName)
	}
	// If the archive is a multi-file bundle (e.g. shared libs beside the binary),
	// preserve sibling entries inside binDir before atomically swapping destPath.
	bundleDir := filepath.Dir(candidateExe)
	entries, err := os.ReadDir(bundleDir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == filepath.Base(candidateExe) {
			continue
		}
		if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
			return fmt.Errorf("invalid sibling entry name %q", name)
		}
		src := filepath.Join(bundleDir, name)
		dst := filepath.Join(binDir, name)
		_ = os.RemoveAll(dst)
		if err := os.Rename(src, dst); err != nil {
			return err
		}
	}
	stageFinal := destPath + ".tmp"
	_ = os.Remove(stageFinal)
	if err := os.Rename(candidateExe, stageFinal); err != nil {
		return err
	}
	if err := os.Chmod(stageFinal, 0o700); err != nil {
		_ = os.Remove(stageFinal)
		return err
	}
	return os.Rename(stageFinal, destPath)
}

func sanitizeArchiveRelPath(raw string) (string, error) {
	if strings.ContainsRune(raw, '\\') {
		return "", fmt.Errorf("invalid archive path separator in %q", raw)
	}
	if strings.HasPrefix(raw, "/") || filepath.IsAbs(raw) {
		return "", fmt.Errorf("refusing absolute path %q in Antigravity archive", raw)
	}
	cleaned := filepath.Clean(filepath.FromSlash(raw))
	if cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(os.PathSeparator)) {
		return "", fmt.Errorf("refusing path traversal %q in Antigravity archive", raw)
	}
	return cleaned, nil
}
