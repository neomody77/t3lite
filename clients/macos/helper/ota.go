package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	nativeBridgeVersion = 1
	otaSchemaVersion    = 1
	maxManifestBytes    = 8 * 1024 * 1024
	maxAssetFileBytes   = 64 * 1024 * 1024
	maxTotalBundleBytes = 256 * 1024 * 1024
	maxBundleFileCount  = 10000
	downloadConcurrency = 8
	localIndexWorkers   = 4
	maxRedirects        = 3
)

var (
	officialUpdateHosts = []string{"expo.dev", "expo.io", "exp.host", "eas.sh", "t3.codes"}
	hex64Pattern        = regexp.MustCompile(`^[a-f0-9]{64}$`)
	safeSegmentPattern  = regexp.MustCompile(`^[A-Za-z0-9._@+-]+$`)
	excludedExtPattern  = regexp.MustCompile(`(?i)\.(?:map|pem|key)$`)
	tailcatWasmPattern  = regexp.MustCompile(`(?i)tailcat.*\.wasm$`)
	dirNamePattern      = regexp.MustCompile(`^[a-f0-9]{16}$`)
)

type dynamicStaticHandler struct {
	current atomic.Pointer[http.Handler]
}

func newDynamicStaticHandler(initial http.Handler) *dynamicStaticHandler {
	h := &dynamicStaticHandler{}
	h.Swap(initial)
	return h
}

func (d *dynamicStaticHandler) Swap(next http.Handler) {
	d.current.Store(&next)
}

func (d *dynamicStaticHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ptr := d.current.Load()
	if ptr == nil || *ptr == nil {
		http.Error(w, "web bundle unavailable", http.StatusServiceUnavailable)
		return
	}
	(*ptr).ServeHTTP(w, r)
}

type otaConfig struct {
	bundledWebDir  string
	dataDir        string
	updateURL      string
	allowLocalHTTP bool
	onState        func(otaStateSnapshot)
}

type otaManifestFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

type otaManifest struct {
	SchemaVersion    int               `json:"schemaVersion"`
	ID               string            `json:"id"`
	BundleHash       string            `json:"bundleHash"`
	IndexSHA256      string            `json:"indexSha256"`
	Version          string            `json:"version"`
	Commit           string            `json:"commit"`
	CreatedAt        string            `json:"createdAt"`
	MinBridgeVersion int               `json:"minBridgeVersion"`
	AssetBaseURL     string            `json:"assetBaseUrl"`
	TotalBytes       int64             `json:"totalBytes"`
	Files            []otaManifestFile `json:"files"`
}

type otaWebMeta struct {
	SchemaVersion int    `json:"schemaVersion"`
	BundleHash    string `json:"bundleHash"`
	IndexSHA256   string `json:"indexSha256"`
	Version       string `json:"version"`
	Commit        string `json:"commit"`
	BuiltAt       string `json:"builtAt"`
	BridgeVersion int    `json:"bridgeVersion"`
}

type otaBundleInfo struct {
	Source     string `json:"source"`
	ID         string `json:"id,omitempty"`
	BundleHash string `json:"bundleHash"`
	Version    string `json:"version,omitempty"`
	Commit     string `json:"commit,omitempty"`
	CreatedAt  string `json:"createdAt,omitempty"`
}

type otaReleaseInfo struct {
	ID         string `json:"id"`
	BundleHash string `json:"bundleHash"`
	Version    string `json:"version"`
	Commit     string `json:"commit,omitempty"`
	CreatedAt  string `json:"createdAt"`
	TotalBytes int64  `json:"totalBytes"`
	FileCount  int    `json:"fileCount"`
}

type otaProgress struct {
	DownloadedFiles int   `json:"downloadedFiles"`
	TotalFiles      int   `json:"totalFiles"`
	ReusedFiles     int   `json:"reusedFiles"`
	DownloadedBytes int64 `json:"downloadedBytes"`
	TotalBytes      int64 `json:"totalBytes"`
}

type otaStateSnapshot struct {
	Enabled       bool            `json:"enabled"`
	Status        string          `json:"status"`
	BridgeVersion int             `json:"bridgeVersion"`
	Current       *otaBundleInfo  `json:"current,omitempty"`
	Available     *otaReleaseInfo `json:"available,omitempty"`
	Pending       *otaReleaseInfo `json:"pending,omitempty"`
	Progress      *otaProgress    `json:"progress,omitempty"`
	CheckedAt     string          `json:"checkedAt,omitempty"`
	Error         string          `json:"error,omitempty"`
}

type otaReleaseRecord struct {
	ID         string `json:"id"`
	BundleHash string `json:"bundleHash"`
	Version    string `json:"version"`
	Commit     string `json:"commit,omitempty"`
	CreatedAt  string `json:"createdAt"`
	TotalBytes int64  `json:"totalBytes"`
	FileCount  int    `json:"fileCount"`
	DirName    string `json:"dirName"`
}

func (r *otaReleaseRecord) info() *otaReleaseInfo {
	if r == nil {
		return nil
	}
	return &otaReleaseInfo{
		ID:         r.ID,
		BundleHash: r.BundleHash,
		Version:    r.Version,
		Commit:     r.Commit,
		CreatedAt:  r.CreatedAt,
		TotalBytes: r.TotalBytes,
		FileCount:  r.FileCount,
	}
}

func (r *otaReleaseRecord) bundleInfo() *otaBundleInfo {
	if r == nil {
		return nil
	}
	return &otaBundleInfo{
		Source:     "ota",
		ID:         r.ID,
		BundleHash: r.BundleHash,
		Version:    r.Version,
		Commit:     r.Commit,
		CreatedAt:  r.CreatedAt,
	}
}

type otaPersistedState struct {
	SchemaVersion     int               `json:"schemaVersion"`
	BaseBundledHash   string            `json:"baseBundledHash"`
	BaseBridgeVersion int               `json:"baseBridgeVersion"`
	Active            *otaReleaseRecord `json:"active,omitempty"`
	Pending           *otaReleaseRecord `json:"pending,omitempty"`
}

type webDirInventory struct {
	Files       []otaManifestFile
	BundleHash  string
	IndexSHA256 string
	TotalBytes  int64
}

func disabledOTAState() otaStateSnapshot {
	return otaStateSnapshot{
		Enabled:       false,
		Status:        "idle",
		BridgeVersion: nativeBridgeVersion,
	}
}

func effectivePort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return "443"
	case "http":
		return "80"
	default:
		return ""
	}
}

func sameOrigin(a, b *url.URL) bool {
	if a == nil || b == nil {
		return false
	}
	hostA := strings.TrimSuffix(strings.ToLower(a.Hostname()), ".")
	hostB := strings.TrimSuffix(strings.ToLower(b.Hostname()), ".")
	return strings.EqualFold(a.Scheme, b.Scheme) && hostA == hostB && effectivePort(a) == effectivePort(b)
}

func validateUpdateURL(raw string, allowLocalHTTP bool) (*url.URL, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, errors.New("empty update URL")
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, errors.New("invalid update URL")
	}
	scheme := strings.ToLower(u.Scheme)
	hostname := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if hostname == "" {
		return nil, errors.New("invalid update URL host")
	}
	if u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, errors.New("update URL must not contain credentials, query, or fragment")
	}
	for _, blocked := range officialUpdateHosts {
		if hostname == blocked || strings.HasSuffix(hostname, "."+blocked) {
			return nil, errors.New("update URL host is not permitted")
		}
	}
	loopback := hostname == "localhost" || hostname == "127.0.0.1" || hostname == "::1"
	if scheme != "https" && !(allowLocalHTTP && loopback && scheme == "http") {
		return nil, errors.New("update URL must use HTTPS (or loopback HTTP when enabled)")
	}
	return u, nil
}

// isIncludedWebRelPath matches scripts/build-macos-web-update.ts byte-for-byte.
func isIncludedWebRelPath(rel string) bool {
	if rel == "" || strings.HasPrefix(rel, "/") {
		return false
	}
	if rel == "rtc" || strings.HasPrefix(rel, "rtc/") {
		return false
	}
	segments := strings.Split(rel, "/")
	for _, seg := range segments {
		if seg == "" || seg == "." || seg == ".." || strings.HasPrefix(seg, ".") {
			return false
		}
		if !safeSegmentPattern.MatchString(seg) {
			return false
		}
	}
	base := segments[len(segments)-1]
	if excludedExtPattern.MatchString(base) || tailcatWasmPattern.MatchString(base) {
		return false
	}
	return true
}

func isSkippedWebRelDir(rel string) bool {
	if rel == "rtc" || strings.HasPrefix(rel, "rtc/") {
		return true
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == "" || seg == "." || seg == ".." || strings.HasPrefix(seg, ".") || !safeSegmentPattern.MatchString(seg) {
			return true
		}
	}
	return false
}

func hashFileSHA256(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

func computeWebDirInventory(dir string) (*webDirInventory, error) {
	rootAbs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	rootReal, err := filepath.EvalSymlinks(rootAbs)
	if err != nil {
		return nil, err
	}
	rootInfo, err := os.Stat(rootReal)
	if err != nil || !rootInfo.IsDir() {
		return nil, fmt.Errorf("web dir %s is not a directory", rootReal)
	}
	rootPrefix := rootReal + string(filepath.Separator)

	type pendingFile struct {
		rel  string
		full string
	}
	var pending []pendingFile
	seenLower := make(map[string]string)

	var walk func(absDir, relDir string) error
	walk = func(absDir, relDir string) error {
		entries, err := os.ReadDir(absDir)
		if err != nil {
			return err
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		for _, entry := range entries {
			name := entry.Name()
			relPosix := name
			if relDir != "" {
				relPosix = relDir + "/" + name
			}
			candidate := filepath.Join(absDir, name)
			linfo, err := os.Lstat(candidate)
			if err != nil {
				return err
			}
			if linfo.IsDir() {
				if isSkippedWebRelDir(relPosix) {
					continue
				}
				if !safeSegmentPattern.MatchString(name) {
					return fmt.Errorf("unsafe directory name: %s", relPosix)
				}
				realChild, err := filepath.EvalSymlinks(candidate)
				if err != nil {
					return err
				}
				if !strings.HasPrefix(realChild, rootPrefix) {
					return fmt.Errorf("directory escapes web dir: %s", relPosix)
				}
				if err := walk(realChild, relPosix); err != nil {
					return err
				}
				continue
			}
			if !isIncludedWebRelPath(relPosix) {
				continue
			}
			if linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() {
				return fmt.Errorf("web bundle entry must be a regular file: %s", relPosix)
			}
			realFile, err := filepath.EvalSymlinks(candidate)
			if err != nil {
				return err
			}
			if !strings.HasPrefix(realFile, rootPrefix) {
				return fmt.Errorf("file escapes web dir: %s", relPosix)
			}
			lower := strings.ToLower(relPosix)
			if existing, exists := seenLower[lower]; exists {
				return fmt.Errorf("case-insensitive path collision: %s and %s", existing, relPosix)
			}
			seenLower[lower] = relPosix
			pending = append(pending, pendingFile{rel: relPosix, full: realFile})
		}
		return nil
	}

	if err := walk(rootReal, ""); err != nil {
		return nil, err
	}
	sort.Slice(pending, func(i, j int) bool { return pending[i].rel < pending[j].rel })

	inv := &webDirInventory{
		Files: make([]otaManifestFile, 0, len(pending)),
	}
	bundleHasher := sha256.New()
	for _, item := range pending {
		digest, size, err := hashFileSHA256(item.full)
		if err != nil {
			return nil, err
		}
		inv.Files = append(inv.Files, otaManifestFile{
			Path:   item.rel,
			SHA256: digest,
			Size:   size,
		})
		inv.TotalBytes += size
		if item.rel == "index.html" && size > 0 {
			inv.IndexSHA256 = digest
		}
		_, _ = fmt.Fprintf(bundleHasher, "%s\x00%s\x00%d\n", item.rel, digest, size)
	}
	if inv.IndexSHA256 == "" {
		return nil, errors.New("web bundle is missing a non-empty index.html")
	}
	inv.BundleHash = hex.EncodeToString(bundleHasher.Sum(nil))
	return inv, nil
}

func validateManifest(m *otaManifest, updateURL *url.URL) (*url.URL, time.Time, error) {
	if m.SchemaVersion != otaSchemaVersion {
		return nil, time.Time{}, errors.New("unsupported manifest schema version")
	}
	if strings.TrimSpace(m.ID) == "" || len(m.ID) > 128 {
		return nil, time.Time{}, errors.New("invalid manifest id")
	}
	if !hex64Pattern.MatchString(m.BundleHash) {
		return nil, time.Time{}, errors.New("invalid manifest bundleHash")
	}
	if !hex64Pattern.MatchString(m.IndexSHA256) {
		return nil, time.Time{}, errors.New("invalid manifest indexSha256")
	}
	if strings.TrimSpace(m.Version) == "" || len(m.Version) > 64 {
		return nil, time.Time{}, errors.New("invalid manifest version")
	}
	createdAt, err := time.Parse(time.RFC3339Nano, m.CreatedAt)
	if err != nil {
		return nil, time.Time{}, errors.New("invalid manifest createdAt")
	}
	if m.MinBridgeVersion < 1 {
		return nil, time.Time{}, errors.New("invalid manifest minBridgeVersion")
	}
	assetBase, err := url.Parse(strings.TrimSpace(m.AssetBaseURL))
	if err != nil || assetBase.Scheme == "" || assetBase.Host == "" {
		return nil, time.Time{}, errors.New("invalid manifest assetBaseUrl")
	}
	if assetBase.User != nil || assetBase.RawQuery != "" || assetBase.ForceQuery || assetBase.Fragment != "" {
		return nil, time.Time{}, errors.New("assetBaseUrl must not contain credentials, query, or fragment")
	}
	if !sameOrigin(updateURL, assetBase) {
		return nil, time.Time{}, errors.New("assetBaseUrl origin does not match update URL")
	}
	for _, seg := range strings.Split(assetBase.Path, "/") {
		if seg == ".." {
			return nil, time.Time{}, errors.New("assetBaseUrl contains unsafe path segment")
		}
	}
	if len(m.Files) == 0 || len(m.Files) > maxBundleFileCount {
		return nil, time.Time{}, errors.New("invalid manifest file count")
	}

	seen := make(map[string]struct{}, len(m.Files))
	seenLower := make(map[string]struct{}, len(m.Files))
	var sumBytes int64
	hasIndex := false
	for _, f := range m.Files {
		if !isIncludedWebRelPath(f.Path) {
			return nil, time.Time{}, fmt.Errorf("unsafe manifest file path: %s", f.Path)
		}
		if !hex64Pattern.MatchString(f.SHA256) {
			return nil, time.Time{}, fmt.Errorf("invalid file sha256 for %s", f.Path)
		}
		if f.Size < 0 || f.Size > maxAssetFileBytes {
			return nil, time.Time{}, fmt.Errorf("invalid file size for %s", f.Path)
		}
		if _, dup := seen[f.Path]; dup {
			return nil, time.Time{}, fmt.Errorf("duplicate manifest file path: %s", f.Path)
		}
		lower := strings.ToLower(f.Path)
		if _, dup := seenLower[lower]; dup {
			return nil, time.Time{}, fmt.Errorf("case-insensitive duplicate manifest path: %s", f.Path)
		}
		seen[f.Path] = struct{}{}
		seenLower[lower] = struct{}{}
		sumBytes += f.Size
		if sumBytes > maxTotalBundleBytes {
			return nil, time.Time{}, errors.New("manifest total size exceeds limit")
		}
		if f.Path == "index.html" && f.Size > 0 && f.SHA256 == m.IndexSHA256 {
			hasIndex = true
		}
	}
	if !hasIndex {
		return nil, time.Time{}, errors.New("manifest is missing a valid index.html entry")
	}
	return assetBase, createdAt, nil
}

func resolveBundledMeta(bundledWebDir string) (*otaBundleInfo, error) {
	indexPath := filepath.Join(bundledWebDir, "index.html")
	indexHash, indexSize, err := hashFileSHA256(indexPath)
	if err != nil || indexSize <= 0 {
		return nil, fmt.Errorf("missing bundled index.html: %w", err)
	}
	metaPath := filepath.Join(filepath.Dir(bundledWebDir), "web-meta.json")
	if raw, err := os.ReadFile(metaPath); err == nil {
		var meta otaWebMeta
		if json.Unmarshal(raw, &meta) == nil &&
			meta.SchemaVersion == otaSchemaVersion &&
			hex64Pattern.MatchString(meta.BundleHash) &&
			meta.IndexSHA256 == indexHash {
			return &otaBundleInfo{
				Source:     "bundled",
				BundleHash: meta.BundleHash,
				Version:    meta.Version,
				Commit:     meta.Commit,
				CreatedAt:  meta.BuiltAt,
			}, nil
		}
	}
	inv, err := computeWebDirInventory(bundledWebDir)
	if err != nil {
		return nil, err
	}
	return &otaBundleInfo{
		Source:     "bundled",
		BundleHash: inv.BundleHash,
	}, nil
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".ota-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func copyVerifiedLocalFile(src, dst, expectedHash string, expectedSize int64) (bool, error) {
	in, err := os.Open(src)
	if err != nil {
		return false, nil
	}
	defer in.Close()

	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return false, err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return false, err
	}
	h := sha256.New()
	written, err := io.Copy(io.MultiWriter(out, h), io.LimitReader(in, expectedSize+1))
	closeErr := out.Close()
	if err != nil || closeErr != nil || written != expectedSize || hex.EncodeToString(h.Sum(nil)) != expectedHash {
		_ = os.Remove(dst)
		return false, nil
	}
	return true, nil
}

func indexLocalAssets(dirs []string) map[string]string {
	type candidate struct {
		path string
		size int64
	}
	var candidates []candidate
	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		rootAbs, err := filepath.Abs(dir)
		if err != nil {
			continue
		}
		rootReal, err := filepath.EvalSymlinks(rootAbs)
		if err != nil {
			continue
		}
		_ = filepath.WalkDir(rootReal, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return nil
			}
			rel, err := filepath.Rel(rootReal, p)
			if err != nil || rel == "." {
				return nil
			}
			relPosix := filepath.ToSlash(rel)
			if d.IsDir() {
				if isSkippedWebRelDir(relPosix) {
					return filepath.SkipDir
				}
				return nil
			}
			if !isIncludedWebRelPath(relPosix) {
				return nil
			}
			if d.Type()&os.ModeSymlink != 0 || !d.Type().IsRegular() {
				return nil
			}
			info, err := d.Info()
			if err != nil || info.Size() > maxAssetFileBytes {
				return nil
			}
			candidates = append(candidates, candidate{path: p, size: info.Size()})
			return nil
		})
	}

	result := make(map[string]string, len(candidates))
	if len(candidates) == 0 {
		return result
	}
	var mu sync.Mutex
	jobs := make(chan candidate)
	var wg sync.WaitGroup
	workers := localIndexWorkers
	if workers > len(candidates) {
		workers = len(candidates)
	}
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for c := range jobs {
				digest, size, err := hashFileSHA256(c.path)
				if err != nil || size != c.size {
					continue
				}
				mu.Lock()
				if _, exists := result[digest]; !exists {
					result[digest] = c.path
				}
				mu.Unlock()
			}
		}()
	}
	for _, c := range candidates {
		jobs <- c
	}
	close(jobs)
	wg.Wait()
	return result
}

func cloneStateSnapshot(s otaStateSnapshot) otaStateSnapshot {
	out := s
	if s.Current != nil {
		v := *s.Current
		out.Current = &v
	}
	if s.Available != nil {
		v := *s.Available
		out.Available = &v
	}
	if s.Pending != nil {
		v := *s.Pending
		out.Pending = &v
	}
	if s.Progress != nil {
		v := *s.Progress
		out.Progress = &v
	}
	return out
}

type otaManager struct {
	mu                sync.Mutex
	enabled           bool
	bundledWebDir     string
	bundledMeta       otaBundleInfo
	baseDir           string
	releasesDir       string
	stagingDir        string
	statePath         string
	updateURL         *url.URL
	httpClient        *http.Client
	staticHandler     *dynamicStaticHandler
	onState           func(otaStateSnapshot)
	persisted         otaPersistedState
	activeDir         string
	state             otaStateSnapshot
	availableManifest *otaManifest
	opRunning         bool
}

func newOTAManager(cfg otaConfig) (*otaManager, *dynamicStaticHandler, error) {
	bundledAbs, err := filepath.Abs(cfg.bundledWebDir)
	if err != nil {
		return nil, nil, err
	}
	bundledHandler, err := makeStaticHandler(bundledAbs)
	if err != nil {
		return nil, nil, err
	}
	dyn := newDynamicStaticHandler(bundledHandler)

	var parsedUpdateURL *url.URL
	enabled := false
	if strings.TrimSpace(cfg.updateURL) != "" {
		u, err := validateUpdateURL(cfg.updateURL, cfg.allowLocalHTTP)
		if err != nil {
			return nil, nil, fmt.Errorf("invalid update url: %w", err)
		}
		parsedUpdateURL = u
		enabled = true
	}

	bundledMeta, err := resolveBundledMeta(bundledAbs)
	if err != nil {
		return nil, nil, err
	}

	baseDir := filepath.Join(cfg.dataDir, "web-ota")
	releasesDir := filepath.Join(baseDir, "releases")
	stagingDir := filepath.Join(baseDir, "staging")
	statePath := filepath.Join(baseDir, "state.json")

	mgr := &otaManager{
		enabled:       enabled,
		bundledWebDir: bundledAbs,
		bundledMeta:   *bundledMeta,
		baseDir:       baseDir,
		releasesDir:   releasesDir,
		stagingDir:    stagingDir,
		statePath:     statePath,
		updateURL:     parsedUpdateURL,
		staticHandler: dyn,
		onState:       cfg.onState,
		persisted: otaPersistedState{
			SchemaVersion:     otaSchemaVersion,
			BaseBundledHash:   bundledMeta.BundleHash,
			BaseBridgeVersion: nativeBridgeVersion,
		},
		state: otaStateSnapshot{
			Enabled:       enabled,
			Status:        "idle",
			BridgeVersion: nativeBridgeVersion,
			Current:       bundledMeta,
		},
	}

	if enabled {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.ResponseHeaderTimeout = 30 * time.Second
		transport.TLSHandshakeTimeout = 15 * time.Second
		transport.MaxIdleConnsPerHost = downloadConcurrency
		mgr.httpClient = &http.Client{
			Transport: transport,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= maxRedirects {
					return errors.New("too many redirects")
				}
				if !sameOrigin(parsedUpdateURL, req.URL) {
					return errors.New("redirect to different origin is not allowed")
				}
				return nil
			},
		}
	}

	if err := os.MkdirAll(releasesDir, 0o700); err != nil {
		return nil, nil, err
	}
	_ = os.RemoveAll(stagingDir)

	if err := mgr.loadInitialStateLocked(); err != nil {
		// Fall back cleanly to bundled web dir rather than failing startup.
		mgr.persisted = otaPersistedState{
			SchemaVersion:     otaSchemaVersion,
			BaseBundledHash:   bundledMeta.BundleHash,
			BaseBridgeVersion: nativeBridgeVersion,
		}
		mgr.activeDir = ""
		current := mgr.bundledMeta
		mgr.state.Current = &current
		mgr.state.Pending = nil
		mgr.state.Status = "idle"
		mgr.pruneReleasesLocked()
	}

	return mgr, dyn, nil
}

func (m *otaManager) setOnState(fn func(otaStateSnapshot)) {
	m.mu.Lock()
	m.onState = fn
	m.mu.Unlock()
}

func (m *otaManager) emit(snapshot otaStateSnapshot) {
	m.mu.Lock()
	fn := m.onState
	m.mu.Unlock()
	if fn != nil {
		fn(snapshot)
	}
}

func (m *otaManager) releaseDirFor(rec *otaReleaseRecord) (string, bool) {
	if rec == nil || !dirNamePattern.MatchString(rec.DirName) {
		return "", false
	}
	return filepath.Join(m.releasesDir, rec.DirName), true
}

func (m *otaManager) loadInitialStateLocked() error {
	raw, err := os.ReadFile(m.statePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			m.pruneReleasesLocked()
			return nil
		}
		return err
	}
	var persisted otaPersistedState
	if err := json.Unmarshal(raw, &persisted); err != nil {
		return err
	}

	dirty := false
	// Newly installed .app supersedes stale OTA caches from an older app bundle.
	if persisted.SchemaVersion != otaSchemaVersion ||
		persisted.BaseBundledHash != m.bundledMeta.BundleHash ||
		persisted.BaseBridgeVersion != nativeBridgeVersion {
		persisted = otaPersistedState{
			SchemaVersion:     otaSchemaVersion,
			BaseBundledHash:   m.bundledMeta.BundleHash,
			BaseBridgeVersion: nativeBridgeVersion,
		}
		dirty = true
	} else if persisted.Pending != nil {
		if dir, ok := m.releaseDirFor(persisted.Pending); ok {
			if _, err := makeStaticHandler(dir); err == nil {
				persisted.Active = persisted.Pending
				persisted.Pending = nil
				dirty = true
			} else {
				persisted.Pending = nil
				dirty = true
			}
		} else {
			persisted.Pending = nil
			dirty = true
		}
	}

	if persisted.Active != nil {
		if dir, ok := m.releaseDirFor(persisted.Active); ok {
			if h, err := makeStaticHandler(dir); err == nil {
				m.staticHandler.Swap(h)
				m.activeDir = dir
				m.state.Current = persisted.Active.bundleInfo()
			} else {
				persisted.Active = nil
				dirty = true
			}
		} else {
			persisted.Active = nil
			dirty = true
		}
	}

	m.persisted = persisted
	if dirty {
		_ = m.saveStateLocked()
	}
	m.pruneReleasesLocked()
	return nil
}

func (m *otaManager) saveStateLocked() error {
	encoded, err := json.Marshal(m.persisted)
	if err != nil {
		return err
	}
	return writeFileAtomic(m.statePath, encoded, 0o600)
}

func (m *otaManager) pruneReleasesLocked() {
	keep := make(map[string]bool)
	if m.persisted.Active != nil && dirNamePattern.MatchString(m.persisted.Active.DirName) {
		keep[m.persisted.Active.DirName] = true
	}
	if m.persisted.Pending != nil && dirNamePattern.MatchString(m.persisted.Pending.DirName) {
		keep[m.persisted.Pending.DirName] = true
	}
	entries, err := os.ReadDir(m.releasesDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if keep[entry.Name()] {
			continue
		}
		_ = os.RemoveAll(filepath.Join(m.releasesDir, entry.Name()))
	}
}

func (m *otaManager) GetState() otaStateSnapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	return cloneStateSnapshot(m.state)
}

func (m *otaManager) Check(ctx context.Context, autoDownload, quiet bool) (otaStateSnapshot, error) {
	m.mu.Lock()
	if !m.enabled {
		snap := cloneStateSnapshot(m.state)
		m.mu.Unlock()
		return snap, nil
	}
	if m.opRunning {
		snap := cloneStateSnapshot(m.state)
		m.mu.Unlock()
		return snap, errors.New("update operation already in progress")
	}
	m.opRunning = true
	m.state.Status = "checking"
	m.state.Error = ""
	m.state.Progress = nil
	checkingSnap := cloneStateSnapshot(m.state)
	m.mu.Unlock()
	m.emit(checkingSnap)

	manifest, snap, done, err := m.runCheckPhase(ctx, quiet)
	if done {
		m.mu.Lock()
		m.opRunning = false
		m.mu.Unlock()
		m.emit(snap)
		return snap, err
	}

	if !autoDownload {
		m.mu.Lock()
		m.opRunning = false
		m.mu.Unlock()
		m.emit(snap)
		return snap, nil
	}

	// Keep opRunning true across check -> download transition.
	finalSnap, dlErr := m.runDownloadPhase(ctx, manifest, quiet)
	m.mu.Lock()
	m.opRunning = false
	m.mu.Unlock()
	return finalSnap, dlErr
}

func (m *otaManager) Download(ctx context.Context) (otaStateSnapshot, error) {
	m.mu.Lock()
	if !m.enabled {
		snap := cloneStateSnapshot(m.state)
		m.mu.Unlock()
		return snap, errors.New("web updates are disabled")
	}
	if m.opRunning {
		snap := cloneStateSnapshot(m.state)
		m.mu.Unlock()
		return snap, errors.New("update operation already in progress")
	}
	m.opRunning = true
	manifest := m.availableManifest
	m.mu.Unlock()

	if manifest == nil {
		m.mu.Lock()
		m.state.Status = "checking"
		m.state.Error = ""
		m.state.Progress = nil
		checkingSnap := cloneStateSnapshot(m.state)
		m.mu.Unlock()
		m.emit(checkingSnap)

		var snap otaStateSnapshot
		var done bool
		var err error
		manifest, snap, done, err = m.runCheckPhase(ctx, false)
		if done {
			m.mu.Lock()
			m.opRunning = false
			m.mu.Unlock()
			m.emit(snap)
			return snap, err
		}
	}

	finalSnap, dlErr := m.runDownloadPhase(ctx, manifest, false)
	m.mu.Lock()
	m.opRunning = false
	m.mu.Unlock()
	return finalSnap, dlErr
}

func (m *otaManager) runCheckPhase(ctx context.Context, quiet bool) (*otaManifest, otaStateSnapshot, bool, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, m.updateURL.String(), nil)
	if err != nil {
		return nil, m.failCheck(quiet, "Could not prepare update request."), true, err
	}
	req.Header.Set("Cache-Control", "no-cache")
	req.Header.Set("User-Agent", "T3Lite-macOS-Helper/1")

	resp, err := m.httpClient.Do(req)
	if err != nil {
		return nil, m.failCheck(quiet, "Could not reach update server."), true, err
	}
	defer resp.Body.Close()

	checkedAt := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")

	if resp.StatusCode == http.StatusNoContent {
		m.mu.Lock()
		m.state.CheckedAt = checkedAt
		m.state.Available = nil
		m.state.Error = ""
		m.state.Progress = nil
		m.availableManifest = nil
		if m.persisted.Pending != nil {
			m.state.Status = "ready"
		} else if quiet {
			m.state.Status = "idle"
		} else {
			m.state.Status = "up-to-date"
		}
		snap := cloneStateSnapshot(m.state)
		m.mu.Unlock()
		return nil, snap, true, nil
	}

	if resp.StatusCode != http.StatusOK {
		return nil, m.failCheck(quiet, fmt.Sprintf("Update server returned HTTP %d.", resp.StatusCode)), true, fmt.Errorf("update server returned HTTP %d", resp.StatusCode)
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxManifestBytes+1))
	if err != nil {
		return nil, m.failCheck(quiet, "Could not read update manifest."), true, err
	}
	if len(raw) > maxManifestBytes {
		return nil, m.failCheck(quiet, "Update manifest is too large."), true, errors.New("update manifest exceeds size limit")
	}

	var manifest otaManifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return nil, m.failCheck(quiet, "Update manifest is invalid."), true, err
	}
	_, manifestTime, err := validateManifest(&manifest, m.updateURL)
	if err != nil {
		return nil, m.failCheck(quiet, "Update manifest failed validation."), true, err
	}

	releaseInfo := &otaReleaseInfo{
		ID:         manifest.ID,
		BundleHash: manifest.BundleHash,
		Version:    manifest.Version,
		Commit:     manifest.Commit,
		CreatedAt:  manifest.CreatedAt,
		TotalBytes: manifest.TotalBytes,
		FileCount:  len(manifest.Files),
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	m.state.CheckedAt = checkedAt
	m.state.Error = ""
	m.state.Progress = nil

	if manifest.MinBridgeVersion > nativeBridgeVersion {
		m.state.Status = "incompatible"
		m.state.Available = releaseInfo
		m.availableManifest = nil
		return nil, cloneStateSnapshot(m.state), true, nil
	}

	if m.state.Current != nil {
		if manifest.BundleHash == m.state.Current.BundleHash {
			m.state.Available = nil
			m.availableManifest = nil
			if quiet {
				m.state.Status = "idle"
			} else {
				m.state.Status = "up-to-date"
			}
			return nil, cloneStateSnapshot(m.state), true, nil
		}
		if m.state.Current.CreatedAt != "" {
			if currentTime, err := time.Parse(time.RFC3339Nano, m.state.Current.CreatedAt); err == nil {
				if !manifestTime.After(currentTime) {
					m.state.Available = nil
					m.availableManifest = nil
					if quiet {
						m.state.Status = "idle"
					} else {
						m.state.Status = "up-to-date"
					}
					return nil, cloneStateSnapshot(m.state), true, nil
				}
			}
		}
	}

	if m.persisted.Pending != nil && m.persisted.Pending.BundleHash == manifest.BundleHash {
		if dir, ok := m.releaseDirFor(m.persisted.Pending); ok {
			if info, err := os.Stat(filepath.Join(dir, "index.html")); err == nil && !info.IsDir() {
				m.state.Status = "ready"
				m.state.Available = nil
				m.availableManifest = nil
				return nil, cloneStateSnapshot(m.state), true, nil
			}
		}
	}

	m.state.Status = "available"
	m.state.Available = releaseInfo
	m.availableManifest = &manifest
	return &manifest, cloneStateSnapshot(m.state), false, nil
}

func (m *otaManager) failCheck(quiet bool, message string) otaStateSnapshot {
	m.mu.Lock()
	if m.persisted.Pending != nil {
		m.state.Status = "ready"
		m.state.Error = ""
	} else if quiet {
		m.state.Status = "idle"
		m.state.Error = ""
	} else {
		m.state.Status = "error"
		m.state.Error = message
	}
	m.state.Progress = nil
	snap := cloneStateSnapshot(m.state)
	m.mu.Unlock()
	return snap
}

func (m *otaManager) runDownloadPhase(ctx context.Context, manifest *otaManifest, quiet bool) (otaStateSnapshot, error) {
	fail := func(message string, err error) (otaStateSnapshot, error) {
		m.mu.Lock()
		if m.persisted.Pending != nil {
			m.state.Status = "ready"
		} else if quiet {
			m.state.Status = "idle"
			m.state.Error = ""
		} else {
			m.state.Status = "error"
			m.state.Error = message
		}
		m.state.Progress = nil
		snap := cloneStateSnapshot(m.state)
		m.mu.Unlock()
		m.emit(snap)
		return snap, err
	}

	assetBase, _, err := validateManifest(manifest, m.updateURL)
	if err != nil {
		return fail("Update manifest failed validation.", err)
	}
	if manifest.MinBridgeVersion > nativeBridgeVersion {
		return fail("This update requires a newer macOS app build.", errors.New("incompatible bridge version"))
	}

	totalFiles := len(manifest.Files)
	totalBytes := manifest.TotalBytes
	if totalBytes <= 0 {
		for _, f := range manifest.Files {
			totalBytes += f.Size
		}
	}

	m.mu.Lock()
	activeDir := m.activeDir
	bundledDir := m.bundledWebDir
	m.state.Status = "downloading"
	m.state.Error = ""
	m.state.Progress = &otaProgress{
		TotalFiles: totalFiles,
		TotalBytes: totalBytes,
	}
	startSnap := cloneStateSnapshot(m.state)
	m.mu.Unlock()
	m.emit(startSnap)

	if err := os.MkdirAll(m.stagingDir, 0o700); err != nil {
		return fail("Could not prepare update staging directory.", err)
	}
	stagePath, err := os.MkdirTemp(m.stagingDir, "bundle-*")
	if err != nil {
		return fail("Could not create update staging directory.", err)
	}
	_ = os.Chmod(stagePath, 0o700)
	cleanupStage := true
	defer func() {
		if cleanupStage {
			_ = os.RemoveAll(stagePath)
		}
	}()

	localSources := []string{}
	if activeDir != "" {
		localSources = append(localSources, activeDir)
	}
	localSources = append(localSources, bundledDir)
	localByHash := indexLocalAssets(localSources)

	var downloadedFiles int
	var reusedFiles int
	var downloadedBytes int64
	missingByHash := make(map[string][]otaManifestFile)

	for _, f := range manifest.Files {
		dst := filepath.Join(stagePath, filepath.FromSlash(f.Path))
		if src, ok := localByHash[f.SHA256]; ok {
			copied, copyErr := copyVerifiedLocalFile(src, dst, f.SHA256, f.Size)
			if copyErr != nil {
				return fail("Could not copy local update file.", copyErr)
			}
			if copied {
				reusedFiles++
				downloadedFiles++
				downloadedBytes += f.Size
				continue
			}
		}
		missingByHash[f.SHA256] = append(missingByHash[f.SHA256], f)
	}

	var progMu sync.Mutex
	lastEmit := time.Now()
	emitProgress := func(force bool) {
		progMu.Lock()
		now := time.Now()
		if !force && now.Sub(lastEmit) < 150*time.Millisecond {
			progMu.Unlock()
			return
		}
		lastEmit = now
		df := downloadedFiles
		rf := reusedFiles
		db := downloadedBytes
		progMu.Unlock()

		m.mu.Lock()
		m.state.Progress = &otaProgress{
			DownloadedFiles: df,
			TotalFiles:      totalFiles,
			ReusedFiles:     rf,
			DownloadedBytes: db,
			TotalBytes:      totalBytes,
		}
		snap := cloneStateSnapshot(m.state)
		m.mu.Unlock()
		m.emit(snap)
	}
	emitProgress(true)

	if len(missingByHash) > 0 {
		type hashJob struct {
			sha256 string
			files  []otaManifestFile
		}
		jobs := make(chan hashJob)
		dlCtx, cancel := context.WithCancel(ctx)
		defer cancel()

		var firstErr error
		var errOnce sync.Once
		recordErr := func(e error) {
			errOnce.Do(func() {
				firstErr = e
				cancel()
			})
		}

		baseTrimmed := strings.TrimRight(assetBase.String(), "/")
		var wg sync.WaitGroup
		workers := downloadConcurrency
		if workers > len(missingByHash) {
			workers = len(missingByHash)
		}
		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for job := range jobs {
					if dlCtx.Err() != nil {
						return
					}
					primary := job.files[0]
					primaryDst := filepath.Join(stagePath, filepath.FromSlash(primary.Path))
					if err := m.fetchAndWriteAsset(dlCtx, baseTrimmed+"/"+job.sha256, primaryDst, job.sha256, primary.Size); err != nil {
						recordErr(err)
						return
					}
					for _, dup := range job.files[1:] {
						dupDst := filepath.Join(stagePath, filepath.FromSlash(dup.Path))
						ok, err := copyVerifiedLocalFile(primaryDst, dupDst, job.sha256, dup.Size)
						if err != nil || !ok {
							if err == nil {
								err = errors.New("failed to duplicate verified asset")
							}
							recordErr(err)
							return
						}
					}
					progMu.Lock()
					downloadedFiles += len(job.files)
					downloadedBytes += int64(len(job.files)) * primary.Size
					progMu.Unlock()
					emitProgress(false)
				}
			}()
		}
		for hash, files := range missingByHash {
			jobs <- hashJob{sha256: hash, files: files}
		}
		close(jobs)
		wg.Wait()

		if firstErr != nil {
			return fail("Could not download update files.", firstErr)
		}
	}

	inv, err := computeWebDirInventory(stagePath)
	if err != nil {
		return fail("Downloaded update failed verification.", err)
	}
	if inv.BundleHash != manifest.BundleHash {
		return fail("Downloaded update checksum mismatch.", errors.New("bundle hash mismatch"))
	}
	if _, err := makeStaticHandler(stagePath); err != nil {
		return fail("Downloaded update is incomplete.", err)
	}

	dirName := manifest.BundleHash[:16]
	targetDir := filepath.Join(m.releasesDir, dirName)
	if _, err := os.Stat(targetDir); err == nil {
		existingInv, invErr := computeWebDirInventory(targetDir)
		if invErr == nil && existingInv.BundleHash == manifest.BundleHash {
			// Already staged cleanly on disk.
			_ = os.RemoveAll(stagePath)
			cleanupStage = false
		} else {
			if err := os.RemoveAll(targetDir); err != nil {
				return fail("Could not replace stale update directory.", err)
			}
		}
	}
	if cleanupStage {
		if err := os.Rename(stagePath, targetDir); err != nil {
			return fail("Could not finalize downloaded update.", err)
		}
		cleanupStage = false
	}

	rec := &otaReleaseRecord{
		ID:         manifest.ID,
		BundleHash: manifest.BundleHash,
		Version:    manifest.Version,
		Commit:     manifest.Commit,
		CreatedAt:  manifest.CreatedAt,
		TotalBytes: totalBytes,
		FileCount:  totalFiles,
		DirName:    dirName,
	}

	m.mu.Lock()
	m.persisted.SchemaVersion = otaSchemaVersion
	m.persisted.BaseBundledHash = m.bundledMeta.BundleHash
	m.persisted.BaseBridgeVersion = nativeBridgeVersion
	m.persisted.Pending = rec
	if err := m.saveStateLocked(); err != nil {
		m.mu.Unlock()
		return fail("Could not save update state.", err)
	}
	m.pruneReleasesLocked()
	m.state.Status = "ready"
	m.state.Available = nil
	m.state.Pending = rec.info()
	m.state.Progress = nil
	m.state.Error = ""
	m.availableManifest = nil
	snap := cloneStateSnapshot(m.state)
	m.mu.Unlock()
	m.emit(snap)
	return snap, nil
}

func (m *otaManager) fetchAndWriteAsset(ctx context.Context, assetURL, dst, expectedHash string, expectedSize int64) error {
	reqCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, assetURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "T3Lite-macOS-Helper/1")
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("asset fetch HTTP %d", resp.StatusCode)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	h := sha256.New()
	written, copyErr := io.Copy(io.MultiWriter(out, h), io.LimitReader(resp.Body, expectedSize+1))
	closeErr := out.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(dst)
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	}
	if written != expectedSize {
		_ = os.Remove(dst)
		return fmt.Errorf("asset size mismatch: got %d want %d", written, expectedSize)
	}
	if actual := hex.EncodeToString(h.Sum(nil)); actual != expectedHash {
		_ = os.Remove(dst)
		return errors.New("asset hash mismatch")
	}
	return nil
}

func (m *otaManager) Apply(onBeforeSwap func()) (otaStateSnapshot, error) {
	m.mu.Lock()
	if m.opRunning {
		snap := cloneStateSnapshot(m.state)
		m.mu.Unlock()
		return snap, errors.New("cannot apply while update operation is in progress")
	}
	if m.persisted.Pending == nil {
		snap := cloneStateSnapshot(m.state)
		m.mu.Unlock()
		return snap, errors.New("no pending web update to apply")
	}
	pendingRec := *m.persisted.Pending
	dir, ok := m.releaseDirFor(&pendingRec)
	if !ok {
		m.mu.Unlock()
		return m.GetState(), errors.New("invalid pending release directory")
	}
	newHandler, err := makeStaticHandler(dir)
	if err != nil {
		m.persisted.Pending = nil
		m.state.Pending = nil
		m.state.Status = "error"
		m.state.Error = "Pending update is unavailable."
		_ = m.saveStateLocked()
		snap := cloneStateSnapshot(m.state)
		m.mu.Unlock()
		m.emit(snap)
		return snap, err
	}
	m.opRunning = true
	m.mu.Unlock()

	if onBeforeSwap != nil {
		onBeforeSwap()
	}
	m.staticHandler.Swap(newHandler)

	m.mu.Lock()
	m.activeDir = dir
	m.persisted.Active = &pendingRec
	m.persisted.Pending = nil
	saveErr := m.saveStateLocked()
	m.pruneReleasesLocked()
	m.state.Status = "idle"
	m.state.Current = pendingRec.bundleInfo()
	m.state.Pending = nil
	m.state.Available = nil
	m.state.Progress = nil
	m.state.Error = ""
	m.availableManifest = nil
	m.opRunning = false
	snap := cloneStateSnapshot(m.state)
	m.mu.Unlock()
	m.emit(snap)
	return snap, saveErr
}

func (m *otaManager) ResetToBundled(onBeforeSwap func()) (otaStateSnapshot, error) {
	m.mu.Lock()
	if m.opRunning {
		snap := cloneStateSnapshot(m.state)
		m.mu.Unlock()
		return snap, errors.New("cannot reset while update operation is in progress")
	}
	bundledHandler, err := makeStaticHandler(m.bundledWebDir)
	if err != nil {
		m.mu.Unlock()
		return m.GetState(), err
	}
	m.opRunning = true
	m.mu.Unlock()

	if onBeforeSwap != nil {
		onBeforeSwap()
	}
	m.staticHandler.Swap(bundledHandler)

	m.mu.Lock()
	m.activeDir = ""
	m.persisted.Active = nil
	m.persisted.Pending = nil
	saveErr := m.saveStateLocked()
	m.pruneReleasesLocked()
	current := m.bundledMeta
	m.state.Status = "idle"
	m.state.Current = &current
	m.state.Pending = nil
	m.state.Available = nil
	m.state.Progress = nil
	m.state.Error = ""
	m.availableManifest = nil
	m.opRunning = false
	snap := cloneStateSnapshot(m.state)
	m.mu.Unlock()
	m.emit(snap)
	return snap, saveErr
}
