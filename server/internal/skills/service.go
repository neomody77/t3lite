package skills

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	skillFileName      = "SKILL.md"
	stateFileName      = "state.json"
	maxCopyFiles       = 500
	maxCopyBytes       = 20 << 20
	maxInjectedBytes   = 64 << 10
	gitCloneTimeout    = 60 * time.Second
	defaultScanDirName = "skills"
)

type persistedRecord struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Description    string `json:"description,omitempty"`
	DefaultEnabled bool   `json:"defaultEnabled"`
	Source         Source `json:"source"`
	InstalledAt    string `json:"installedAt"`
	UpdatedAt      string `json:"updatedAt"`
	ContentHash    string `json:"contentHash"`
}

type persistedState struct {
	Version         int                        `json:"version"`
	Skills          map[string]persistedRecord `json:"skills"`
	ThreadOverrides map[string]map[string]bool `json:"threadOverrides,omitempty"`
}

type Service struct {
	managedDir string
	statePath  string

	mu              sync.Mutex
	records         map[string]persistedRecord
	threadOverrides map[string]map[string]bool
	listeners       map[chan struct{}]struct{}
}

func New(baseDir string) (*Service, error) {
	if strings.TrimSpace(baseDir) == "" {
		return nil, errors.New("skills: baseDir is required")
	}
	baseAbs, err := filepath.Abs(baseDir)
	if err != nil {
		return nil, err
	}
	managedDir := filepath.Join(baseAbs, "skills")
	if err := os.MkdirAll(managedDir, 0o755); err != nil {
		return nil, err
	}
	s := &Service{
		managedDir:      managedDir,
		statePath:       filepath.Join(managedDir, stateFileName),
		records:         map[string]persistedRecord{},
		threadOverrides: map[string]map[string]bool{},
		listeners:       map[chan struct{}]struct{}{},
	}
	if err := s.loadAndReconcile(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Service) ManagedDir() string {
	return s.managedDir
}

func (s *Service) Subscribe() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	s.mu.Lock()
	s.listeners[ch] = struct{}{}
	s.mu.Unlock()
	return ch, func() {
		s.mu.Lock()
		delete(s.listeners, ch)
		s.mu.Unlock()
	}
}

func (s *Service) notify() {
	s.mu.Lock()
	listeners := make([]chan struct{}, 0, len(s.listeners))
	for ch := range s.listeners {
		listeners = append(listeners, ch)
	}
	s.mu.Unlock()
	for _, ch := range listeners {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (s *Service) loadAndReconcile() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if data, err := os.ReadFile(s.statePath); err == nil {
		var st persistedState
		if err := json.Unmarshal(data, &st); err == nil {
			if st.Skills != nil {
				s.records = st.Skills
			}
			if st.ThreadOverrides != nil {
				s.threadOverrides = st.ThreadOverrides
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	dirty := false
	for id := range s.records {
		if !SkillIDPattern.MatchString(id) {
			delete(s.records, id)
			dirty = true
			continue
		}
		if _, ok := findSkillMarkdown(filepath.Join(s.managedDir, id)); !ok {
			delete(s.records, id)
			dirty = true
		}
	}
	for threadID, ov := range s.threadOverrides {
		for id := range ov {
			if _, exists := s.records[id]; !exists {
				delete(ov, id)
				dirty = true
			}
		}
		if len(ov) == 0 {
			delete(s.threadOverrides, threadID)
			dirty = true
		}
	}

	entries, err := os.ReadDir(s.managedDir)
	if err != nil {
		return err
	}
	now := nowISO()
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		id := entry.Name()
		if !SkillIDPattern.MatchString(id) {
			continue
		}
		dir := filepath.Join(s.managedDir, id)
		mdPath, ok := findSkillMarkdown(dir)
		if !ok {
			continue
		}
		if _, exists := s.records[id]; exists {
			continue
		}
		raw, err := os.ReadFile(mdPath)
		if err != nil {
			continue
		}
		name, desc := parseSkillMarkdown(string(raw), id)
		hash, err := computeDirHash(dir)
		if err != nil {
			continue
		}
		s.records[id] = persistedRecord{
			ID:             id,
			Name:           name,
			Description:    desc,
			DefaultEnabled: false,
			Source:         Source{Kind: "manual"},
			InstalledAt:    now,
			UpdatedAt:      now,
			ContentHash:    hash,
		}
		dirty = true
	}
	if dirty {
		return s.saveLocked()
	}
	return nil
}

func (s *Service) saveLocked() error {
	st := persistedState{
		Version:         1,
		Skills:          s.records,
		ThreadOverrides: s.threadOverrides,
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(s.managedDir, ".state-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, s.statePath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

func (s *Service) summaryFromRecord(rec persistedRecord) Summary {
	return Summary{
		ID:             rec.ID,
		Name:           rec.Name,
		Description:    rec.Description,
		DefaultEnabled: rec.DefaultEnabled,
		Source:         rec.Source,
		ManagedPath:    filepath.Join(s.managedDir, rec.ID),
		InstalledAt:    rec.InstalledAt,
		UpdatedAt:      rec.UpdatedAt,
		ContentHash:    rec.ContentHash,
	}
}

func (s *Service) listLocked() []Summary {
	out := make([]Summary, 0, len(s.records))
	for _, rec := range s.records {
		out = append(out, s.summaryFromRecord(rec))
	}
	sort.Slice(out, func(i, j int) bool {
		li, lj := strings.ToLower(out[i].Name), strings.ToLower(out[j].Name)
		if li != lj {
			return li < lj
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func (s *Service) List() []Summary {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listLocked()
}

func (s *Service) Get(skillID string) (Detail, error) {
	id := strings.TrimSpace(skillID)
	if !SkillIDPattern.MatchString(id) {
		return Detail{}, skillError(id, "Invalid skill id.")
	}
	s.mu.Lock()
	rec, ok := s.records[id]
	s.mu.Unlock()
	if !ok {
		return Detail{}, skillError(id, fmt.Sprintf("Skill %q is not installed.", id))
	}
	dir := filepath.Join(s.managedDir, id)
	mdPath, ok := findSkillMarkdown(dir)
	if !ok {
		return Detail{}, skillError(id, fmt.Sprintf("SKILL.md is missing for %q.", id))
	}
	raw, err := os.ReadFile(mdPath)
	if err != nil {
		return Detail{}, skillError(id, err.Error())
	}
	files, err := listSkillFiles(dir)
	if err != nil {
		return Detail{}, skillError(id, err.Error())
	}
	return Detail{
		Summary: s.summaryFromRecord(rec),
		Content: string(raw),
		Files:   files,
	}, nil
}

func (s *Service) Install(ctx context.Context, req InstallRequest) (Summary, []Summary, error) {
	kind := strings.TrimSpace(req.SourceKind)
	var (
		stagedDir string
		srcMeta   Source
		fallback  string
		err       error
	)
	defer func() {
		if stagedDir != "" {
			_ = os.RemoveAll(stagedDir)
		}
	}()

	switch kind {
	case "local":
		stagedDir, srcMeta, fallback, err = s.stageLocal(req.LocalPath)
	case "git":
		stagedDir, srcMeta, fallback, err = s.stageGit(ctx, req.URL, req.Ref, req.Subpath)
	case "manual":
		stagedDir, srcMeta, fallback, err = s.stageManual(req.Name, req.Description, req.Content)
	default:
		return Summary{}, nil, skillError(req.ID, fmt.Sprintf("Unsupported source kind %q.", kind))
	}
	if err != nil {
		return Summary{}, nil, err
	}

	mdPath, ok := findSkillMarkdown(stagedDir)
	if !ok {
		return Summary{}, nil, skillError(req.ID, "Skill directory does not contain SKILL.md.")
	}
	raw, err := os.ReadFile(mdPath)
	if err != nil {
		return Summary{}, nil, skillError(req.ID, err.Error())
	}
	name, desc := parseSkillMarkdown(string(raw), fallback)
	if strings.TrimSpace(req.Name) != "" && kind == "manual" {
		name = strings.TrimSpace(req.Name)
	}
	if strings.TrimSpace(req.Description) != "" && kind == "manual" {
		desc = strings.TrimSpace(req.Description)
	}

	id := strings.TrimSpace(req.ID)
	if id == "" {
		id = slugifySkillID(name)
	}
	if id == "" {
		id = slugifySkillID(fallback)
	}
	if !SkillIDPattern.MatchString(id) {
		return Summary{}, nil, skillError(id, "Skill id must start with a lowercase letter or digit and contain only lowercase letters, digits, '-' or '_'.")
	}

	hash, err := computeDirHash(stagedDir)
	if err != nil {
		return Summary{}, nil, skillError(id, err.Error())
	}

	s.mu.Lock()
	existing, exists := s.records[id]
	if exists && !req.Overwrite {
		s.mu.Unlock()
		return Summary{}, nil, skillError(id, fmt.Sprintf("Skill %q is already installed.", id))
	}
	targetDir := filepath.Join(s.managedDir, id)
	if err := swapDir(stagedDir, targetDir); err != nil {
		s.mu.Unlock()
		return Summary{}, nil, skillError(id, err.Error())
	}
	stagedDir = ""
	now := nowISO()
	installedAt := now
	defaultEnabled := req.DefaultEnabled
	if exists {
		installedAt = existing.InstalledAt
	}
	rec := persistedRecord{
		ID:             id,
		Name:           name,
		Description:    desc,
		DefaultEnabled: defaultEnabled,
		Source:         srcMeta,
		InstalledAt:    installedAt,
		UpdatedAt:      now,
		ContentHash:    hash,
	}
	s.records[id] = rec
	if err := s.saveLocked(); err != nil {
		s.mu.Unlock()
		return Summary{}, nil, skillError(id, err.Error())
	}
	summary := s.summaryFromRecord(rec)
	all := s.listLocked()
	s.mu.Unlock()
	s.notify()
	return summary, all, nil
}

func (s *Service) Refresh(ctx context.Context, skillID string) (Summary, []Summary, error) {
	id := strings.TrimSpace(skillID)
	if !SkillIDPattern.MatchString(id) {
		return Summary{}, nil, skillError(id, "Invalid skill id.")
	}
	s.mu.Lock()
	existing, ok := s.records[id]
	s.mu.Unlock()
	if !ok {
		return Summary{}, nil, skillError(id, fmt.Sprintf("Skill %q is not installed.", id))
	}

	if existing.Source.Kind == "manual" {
		dir := filepath.Join(s.managedDir, id)
		mdPath, ok := findSkillMarkdown(dir)
		if !ok {
			return Summary{}, nil, skillError(id, fmt.Sprintf("SKILL.md is missing for %q.", id))
		}
		raw, err := os.ReadFile(mdPath)
		if err != nil {
			return Summary{}, nil, skillError(id, err.Error())
		}
		hash, err := computeDirHash(dir)
		if err != nil {
			return Summary{}, nil, skillError(id, err.Error())
		}
		name, desc := parseSkillMarkdown(string(raw), existing.Name)
		s.mu.Lock()
		rec, exists := s.records[id]
		if !exists {
			s.mu.Unlock()
			return Summary{}, nil, skillError(id, fmt.Sprintf("Skill %q is not installed.", id))
		}
		rec.Name = name
		rec.Description = desc
		rec.ContentHash = hash
		rec.UpdatedAt = nowISO()
		s.records[id] = rec
		if err := s.saveLocked(); err != nil {
			s.mu.Unlock()
			return Summary{}, nil, skillError(id, err.Error())
		}
		summary := s.summaryFromRecord(rec)
		all := s.listLocked()
		s.mu.Unlock()
		s.notify()
		return summary, all, nil
	}

	var (
		stagedDir string
		fallback  string
		err       error
	)
	defer func() {
		if stagedDir != "" {
			_ = os.RemoveAll(stagedDir)
		}
	}()
	switch existing.Source.Kind {
	case "local":
		stagedDir, _, fallback, err = s.stageLocal(existing.Source.LocalPath)
	case "git":
		stagedDir, _, fallback, err = s.stageGit(ctx, existing.Source.URL, existing.Source.Ref, existing.Source.Subpath)
	default:
		return Summary{}, nil, skillError(id, fmt.Sprintf("Unsupported source kind %q.", existing.Source.Kind))
	}
	if err != nil {
		return Summary{}, nil, skillError(id, err.Error())
	}
	mdPath, ok := findSkillMarkdown(stagedDir)
	if !ok {
		return Summary{}, nil, skillError(id, "Refreshed source does not contain SKILL.md.")
	}
	raw, err := os.ReadFile(mdPath)
	if err != nil {
		return Summary{}, nil, skillError(id, err.Error())
	}
	name, desc := parseSkillMarkdown(string(raw), fallback)
	hash, err := computeDirHash(stagedDir)
	if err != nil {
		return Summary{}, nil, skillError(id, err.Error())
	}

	s.mu.Lock()
	rec, exists := s.records[id]
	if !exists {
		s.mu.Unlock()
		return Summary{}, nil, skillError(id, fmt.Sprintf("Skill %q is not installed.", id))
	}
	if err := swapDir(stagedDir, filepath.Join(s.managedDir, id)); err != nil {
		s.mu.Unlock()
		return Summary{}, nil, skillError(id, err.Error())
	}
	stagedDir = ""
	rec.Name = name
	rec.Description = desc
	rec.ContentHash = hash
	rec.UpdatedAt = nowISO()
	s.records[id] = rec
	if err := s.saveLocked(); err != nil {
		s.mu.Unlock()
		return Summary{}, nil, skillError(id, err.Error())
	}
	summary := s.summaryFromRecord(rec)
	all := s.listLocked()
	s.mu.Unlock()
	s.notify()
	return summary, all, nil
}

func (s *Service) UpdateContent(skillID, content string) (Summary, []Summary, error) {
	id := strings.TrimSpace(skillID)
	if !SkillIDPattern.MatchString(id) {
		return Summary{}, nil, skillError(id, "Invalid skill id.")
	}
	if strings.TrimSpace(content) == "" {
		return Summary{}, nil, skillError(id, "SKILL.md content cannot be empty.")
	}
	s.mu.Lock()
	rec, exists := s.records[id]
	if !exists {
		s.mu.Unlock()
		return Summary{}, nil, skillError(id, fmt.Sprintf("Skill %q is not installed.", id))
	}
	dir := filepath.Join(s.managedDir, id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		s.mu.Unlock()
		return Summary{}, nil, skillError(id, err.Error())
	}
	mdPath := filepath.Join(dir, skillFileName)
	tmp, err := os.CreateTemp(dir, ".SKILL-*.tmp")
	if err != nil {
		s.mu.Unlock()
		return Summary{}, nil, skillError(id, err.Error())
	}
	tmpPath := tmp.Name()
	if _, err := tmp.WriteString(content); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		s.mu.Unlock()
		return Summary{}, nil, skillError(id, err.Error())
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		s.mu.Unlock()
		return Summary{}, nil, skillError(id, err.Error())
	}
	if err := os.Rename(tmpPath, mdPath); err != nil {
		_ = os.Remove(tmpPath)
		s.mu.Unlock()
		return Summary{}, nil, skillError(id, err.Error())
	}
	name, desc := parseSkillMarkdown(content, rec.Name)
	hash, err := computeDirHash(dir)
	if err != nil {
		s.mu.Unlock()
		return Summary{}, nil, skillError(id, err.Error())
	}
	rec.Name = name
	rec.Description = desc
	rec.ContentHash = hash
	rec.UpdatedAt = nowISO()
	s.records[id] = rec
	if err := s.saveLocked(); err != nil {
		s.mu.Unlock()
		return Summary{}, nil, skillError(id, err.Error())
	}
	summary := s.summaryFromRecord(rec)
	all := s.listLocked()
	s.mu.Unlock()
	s.notify()
	return summary, all, nil
}

func (s *Service) SetDefaultEnabled(skillID string, defaultEnabled bool) (Summary, []Summary, error) {
	id := strings.TrimSpace(skillID)
	if !SkillIDPattern.MatchString(id) {
		return Summary{}, nil, skillError(id, "Invalid skill id.")
	}
	s.mu.Lock()
	rec, exists := s.records[id]
	if !exists {
		s.mu.Unlock()
		return Summary{}, nil, skillError(id, fmt.Sprintf("Skill %q is not installed.", id))
	}
	rec.DefaultEnabled = defaultEnabled
	s.records[id] = rec
	for threadID, ov := range s.threadOverrides {
		if val, ok := ov[id]; ok && val == defaultEnabled {
			delete(ov, id)
			if len(ov) == 0 {
				delete(s.threadOverrides, threadID)
			}
		}
	}
	if err := s.saveLocked(); err != nil {
		s.mu.Unlock()
		return Summary{}, nil, skillError(id, err.Error())
	}
	summary := s.summaryFromRecord(rec)
	all := s.listLocked()
	s.mu.Unlock()
	s.notify()
	return summary, all, nil
}

func (s *Service) Remove(skillID string) ([]Summary, error) {
	id := strings.TrimSpace(skillID)
	if !SkillIDPattern.MatchString(id) {
		return nil, skillError(id, "Invalid skill id.")
	}
	s.mu.Lock()
	if _, exists := s.records[id]; !exists {
		s.mu.Unlock()
		return nil, skillError(id, fmt.Sprintf("Skill %q is not installed.", id))
	}
	delete(s.records, id)
	for threadID, ov := range s.threadOverrides {
		delete(ov, id)
		if len(ov) == 0 {
			delete(s.threadOverrides, threadID)
		}
	}
	if err := os.RemoveAll(filepath.Join(s.managedDir, id)); err != nil {
		s.mu.Unlock()
		return nil, skillError(id, err.Error())
	}
	if err := s.saveLocked(); err != nil {
		s.mu.Unlock()
		return nil, skillError(id, err.Error())
	}
	all := s.listLocked()
	s.mu.Unlock()
	s.notify()
	return all, nil
}

func (s *Service) ScanLocal(extraRoots []string) []LocalCandidate {
	var roots []string
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		roots = append(roots,
			filepath.Join(home, ".agents", defaultScanDirName),
			filepath.Join(home, ".claude", defaultScanDirName),
			filepath.Join(home, ".codex", defaultScanDirName),
			filepath.Join(home, ".cursor", defaultScanDirName),
		)
	}
	for _, root := range extraRoots {
		if expanded, err := expandPath(root); err == nil && expanded != "" {
			roots = append(roots, expanded)
		}
	}

	s.mu.Lock()
	byPath := map[string]string{}
	byID := map[string]string{}
	for id, rec := range s.records {
		byID[id] = id
		if rec.Source.LocalPath != "" {
			byPath[filepath.Clean(rec.Source.LocalPath)] = id
		}
	}
	managedAbs := filepath.Clean(s.managedDir)
	s.mu.Unlock()

	seenRoots := map[string]bool{}
	seenPaths := map[string]bool{}
	candidates := []LocalCandidate{}
	for _, root := range roots {
		cleanRoot := filepath.Clean(root)
		if seenRoots[cleanRoot] || cleanRoot == managedAbs {
			continue
		}
		seenRoots[cleanRoot] = true
		entries, err := os.ReadDir(cleanRoot)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), ".") {
				continue
			}
			full := filepath.Join(cleanRoot, entry.Name())
			info, err := os.Stat(full)
			if err != nil || !info.IsDir() {
				continue
			}
			cleanFull := filepath.Clean(full)
			if cleanFull == managedAbs || seenPaths[cleanFull] {
				continue
			}
			mdPath, ok := findSkillMarkdown(cleanFull)
			if !ok {
				continue
			}
			seenPaths[cleanFull] = true
			raw, err := os.ReadFile(mdPath)
			if err != nil {
				continue
			}
			name, desc := parseSkillMarkdown(string(raw), entry.Name())
			id := slugifySkillID(entry.Name())
			if id == "" {
				id = slugifySkillID(name)
			}
			installedID := byPath[cleanFull]
			if installedID == "" {
				installedID = byID[id]
			}
			candidates = append(candidates, LocalCandidate{
				ID:               id,
				Name:             name,
				Description:      desc,
				LocalPath:        cleanFull,
				SourceRoot:       cleanRoot,
				AlreadyInstalled: installedID != "",
				InstalledSkillID: installedID,
			})
		}
	}
	sort.Slice(candidates, func(i, j int) bool {
		li, lj := strings.ToLower(candidates[i].Name), strings.ToLower(candidates[j].Name)
		if li != lj {
			return li < lj
		}
		return candidates[i].LocalPath < candidates[j].LocalPath
	})
	return candidates
}

func (s *Service) threadStateLocked(threadID string) ThreadState {
	raw := s.threadOverrides[threadID]
	overrides := map[string]bool{}
	for id, val := range raw {
		if rec, ok := s.records[id]; ok && val != rec.DefaultEnabled {
			overrides[id] = val
		}
	}
	enabled := []string{}
	for _, sum := range s.listLocked() {
		if val, ok := overrides[sum.ID]; ok {
			if val {
				enabled = append(enabled, sum.ID)
			}
		} else if sum.DefaultEnabled {
			enabled = append(enabled, sum.ID)
		}
	}
	return ThreadState{
		ThreadID:        threadID,
		Overrides:       overrides,
		EnabledSkillIDs: enabled,
	}
}

func (s *Service) GetThread(threadID string) (ThreadState, error) {
	tid := strings.TrimSpace(threadID)
	if tid == "" {
		return ThreadState{}, skillError("", "Thread id is required.")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.threadStateLocked(tid), nil
}

func (s *Service) SetThread(threadID string, overrides map[string]bool, reset bool) (ThreadState, error) {
	tid := strings.TrimSpace(threadID)
	if tid == "" {
		return ThreadState{}, skillError("", "Thread id is required.")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if reset || len(overrides) == 0 {
		delete(s.threadOverrides, tid)
	} else {
		cleaned := map[string]bool{}
		for id, val := range overrides {
			if rec, ok := s.records[id]; ok && val != rec.DefaultEnabled {
				cleaned[id] = val
			}
		}
		if len(cleaned) == 0 {
			delete(s.threadOverrides, tid)
		} else {
			s.threadOverrides[tid] = cleaned
		}
	}
	if err := s.saveLocked(); err != nil {
		return ThreadState{}, skillError("", err.Error())
	}
	return s.threadStateLocked(tid), nil
}

var inlineSkillTokenPattern = regexp.MustCompile(`(?:^|\s)\$([a-zA-Z0-9][a-zA-Z0-9_-]{0,63})(?:\s|$|[.,!?;:)\]}"'])`)

func hasASCIILetter(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
			return true
		}
	}
	return false
}

func extractPromptSkillIDs(prompt string) map[string]bool {
	if !strings.ContainsRune(prompt, '$') {
		return nil
	}
	matches := inlineSkillTokenPattern.FindAllStringSubmatch(prompt, -1)
	if len(matches) == 0 {
		return nil
	}
	out := make(map[string]bool, len(matches))
	for _, m := range matches {
		if len(m) < 2 {
			continue
		}
		tok := m[1]
		// Skip currency/amount literals such as $100 or $50k / $1.5m.
		if isCurrencyAmountToken(tok) || !hasASCIILetter(tok) {
			continue
		}
		out[strings.ToLower(tok)] = true
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func isCurrencyAmountToken(tok string) bool {
	if tok == "" || tok[0] < '0' || tok[0] > '9' {
		return false
	}
	i := 0
	for i < len(tok) && ((tok[i] >= '0' && tok[i] <= '9') || tok[i] == '_') {
		i++
	}
	if i == len(tok) {
		return true
	}
	rest := tok[i:]
	if len(rest) == 1 {
		switch rest[0] {
		case 'k', 'K', 'm', 'M', 'b', 'B', 't', 'T':
			return true
		}
	}
	if (rest[0] == 'e' || rest[0] == 'E') && len(rest) > 1 {
		allDigits := true
		for j := 1; j < len(rest); j++ {
			if rest[j] < '0' || rest[j] > '9' {
				allDigits = false
				break
			}
		}
		return allDigits
	}
	return false
}

func (s *Service) ActiveForThread(threadID string) []ActiveSkill {
	return s.ActiveForTurn(threadID, "")
}

func (s *Service) ActiveForTurn(threadID, prompt string) []ActiveSkill {
	tid := strings.TrimSpace(threadID)
	mentioned := extractPromptSkillIDs(prompt)
	s.mu.Lock()
	var selected []persistedRecord
	ov := s.threadOverrides[tid]
	for _, sum := range s.listLocked() {
		enabled := sum.DefaultEnabled
		if val, ok := ov[sum.ID]; ok {
			enabled = val
		}
		if enabled || mentioned[strings.ToLower(sum.ID)] {
			selected = append(selected, s.records[sum.ID])
		}
	}
	s.mu.Unlock()

	if len(selected) == 0 {
		return nil
	}
	out := make([]ActiveSkill, 0, len(selected))
	for _, rec := range selected {
		dir := filepath.Join(s.managedDir, rec.ID)
		mdPath, ok := findSkillMarkdown(dir)
		if !ok {
			continue
		}
		raw, err := os.ReadFile(mdPath)
		if err != nil {
			continue
		}
		content := string(raw)
		if len(content) > maxInjectedBytes {
			content = content[:maxInjectedBytes] + "\n\n[Truncated at 64 KiB; read the managed file path above for the full content.]"
		}
		out = append(out, ActiveSkill{
			ID:          rec.ID,
			Name:        rec.Name,
			Description: rec.Description,
			FilePath:    mdPath,
			Content:     content,
		})
	}
	return out
}

func (s *Service) Dispatch(ctx context.Context, method string, p map[string]any) (any, bool, error) {
	switch method {
	case "skills.list":
		return map[string]any{
			"skills":     s.List(),
			"managedDir": s.managedDir,
		}, true, nil
	case "skills.get":
		detail, err := s.Get(textVal(p["skillId"]))
		if err != nil {
			return nil, true, err
		}
		return map[string]any{"skill": detail}, true, nil
	case "skills.install":
		defaultEnabled, _ := p["defaultEnabled"].(bool)
		overwrite, _ := p["overwrite"].(bool)
		skill, all, err := s.Install(ctx, InstallRequest{
			SourceKind:     textVal(p["sourceKind"]),
			ID:             textVal(p["id"]),
			Name:           textVal(p["name"]),
			Description:    textVal(p["description"]),
			URL:            textVal(p["url"]),
			Ref:            textVal(p["ref"]),
			Subpath:        textVal(p["subpath"]),
			LocalPath:      textVal(p["localPath"]),
			Content:        rawString(p["content"]),
			DefaultEnabled: defaultEnabled,
			Overwrite:      overwrite,
		})
		if err != nil {
			return nil, true, err
		}
		return map[string]any{"skill": skill, "skills": all}, true, nil
	case "skills.refresh":
		skill, all, err := s.Refresh(ctx, textVal(p["skillId"]))
		if err != nil {
			return nil, true, err
		}
		return map[string]any{"skill": skill, "skills": all}, true, nil
	case "skills.updateContent":
		skill, all, err := s.UpdateContent(textVal(p["skillId"]), rawString(p["content"]))
		if err != nil {
			return nil, true, err
		}
		return map[string]any{"skill": skill, "skills": all}, true, nil
	case "skills.setDefaultEnabled":
		enabled, _ := p["defaultEnabled"].(bool)
		skill, all, err := s.SetDefaultEnabled(textVal(p["skillId"]), enabled)
		if err != nil {
			return nil, true, err
		}
		return map[string]any{"skill": skill, "skills": all}, true, nil
	case "skills.remove":
		all, err := s.Remove(textVal(p["skillId"]))
		if err != nil {
			return nil, true, err
		}
		return map[string]any{"skills": all}, true, nil
	case "skills.scanLocal":
		var roots []string
		if raw, ok := p["roots"].([]any); ok {
			for _, item := range raw {
				if str := textVal(item); str != "" {
					roots = append(roots, str)
				}
			}
		}
		return map[string]any{"candidates": s.ScanLocal(roots)}, true, nil
	case "skills.getThread":
		state, err := s.GetThread(textVal(p["threadId"]))
		if err != nil {
			return nil, true, err
		}
		return state, true, nil
	case "skills.setThread":
		reset, _ := p["reset"].(bool)
		overrides := map[string]bool{}
		if raw, ok := p["overrides"].(map[string]any); ok {
			for k, v := range raw {
				if b, ok := v.(bool); ok {
					overrides[k] = b
				}
			}
		}
		state, err := s.SetThread(textVal(p["threadId"]), overrides, reset)
		if err != nil {
			return nil, true, err
		}
		return state, true, nil
	default:
		return nil, false, nil
	}
}

func (s *Service) stageLocal(rawPath string) (string, Source, string, error) {
	abs, err := expandPath(rawPath)
	if err != nil || abs == "" {
		return "", Source{}, "", skillError("", "Local path is required.")
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", Source{}, "", skillError("", fmt.Sprintf("Cannot read local path %q: %v", abs, err))
	}
	staged, err := os.MkdirTemp(s.managedDir, ".staging-*")
	if err != nil {
		return "", Source{}, "", skillError("", err.Error())
	}
	ok := false
	defer func() {
		if !ok {
			_ = os.RemoveAll(staged)
		}
	}()
	var fallback string
	if info.IsDir() {
		if _, found := findSkillMarkdown(abs); !found {
			return "", Source{}, "", skillError("", fmt.Sprintf("Directory %q does not contain SKILL.md.", abs))
		}
		if err := copySkillDir(abs, staged); err != nil {
			return "", Source{}, "", skillError("", err.Error())
		}
		fallback = filepath.Base(abs)
	} else {
		if err := copyFile(abs, filepath.Join(staged, skillFileName), 0o644); err != nil {
			return "", Source{}, "", skillError("", err.Error())
		}
		base := filepath.Base(abs)
		if strings.EqualFold(base, skillFileName) {
			fallback = filepath.Base(filepath.Dir(abs))
		} else {
			fallback = strings.TrimSuffix(base, filepath.Ext(base))
		}
	}
	ok = true
	return staged, Source{Kind: "local", LocalPath: abs}, fallback, nil
}

func (s *Service) stageManual(name, description, content string) (string, Source, string, error) {
	if strings.TrimSpace(content) == "" {
		return "", Source{}, "", skillError("", "SKILL.md content is required.")
	}
	finalContent := content
	trimmed := strings.TrimLeft(content, "\ufeff \t\r\n")
	if !strings.HasPrefix(trimmed, "---") && (strings.TrimSpace(name) != "" || strings.TrimSpace(description) != "") {
		var header []string
		header = append(header, "---")
		if n := strings.TrimSpace(name); n != "" {
			header = append(header, "name: "+quoteYAML(n))
		}
		if d := strings.TrimSpace(description); d != "" {
			header = append(header, "description: "+quoteYAML(d))
		}
		header = append(header, "---", "")
		finalContent = strings.Join(header, "\n") + content
	}
	staged, err := os.MkdirTemp(s.managedDir, ".staging-*")
	if err != nil {
		return "", Source{}, "", skillError("", err.Error())
	}
	if err := os.WriteFile(filepath.Join(staged, skillFileName), []byte(finalContent), 0o644); err != nil {
		_ = os.RemoveAll(staged)
		return "", Source{}, "", skillError("", err.Error())
	}
	fallback := strings.TrimSpace(name)
	if fallback == "" {
		fallback = "skill"
	}
	return staged, Source{Kind: "manual"}, fallback, nil
}

func (s *Service) stageGit(ctx context.Context, rawURL, rawRef, rawSubpath string) (string, Source, string, error) {
	parsedURL, ref, subpath, err := parseGitSource(rawURL, rawRef, rawSubpath)
	if err != nil {
		return "", Source{}, "", skillError("", err.Error())
	}
	cloneDir, err := os.MkdirTemp("", "t3lite-skill-git-*")
	if err != nil {
		return "", Source{}, "", skillError("", err.Error())
	}
	defer os.RemoveAll(cloneDir)

	cloneCtx, cancel := context.WithTimeout(ctx, gitCloneTimeout)
	defer cancel()
	args := []string{"clone", "--depth", "1"}
	if ref != "" {
		args = append(args, "--branch", ref)
	}
	args = append(args, parsedURL, cloneDir)
	cmd := exec.CommandContext(cloneCtx, "git", args...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	output, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(output))
		if msg == "" {
			msg = err.Error()
		}
		return "", Source{}, "", skillError("", fmt.Sprintf("Failed to clone %q: %s", parsedURL, msg))
	}

	targetDir, resolvedSubpath, err := locateSkillInRepo(cloneDir, subpath)
	if err != nil {
		return "", Source{}, "", skillError("", err.Error())
	}
	staged, err := os.MkdirTemp(s.managedDir, ".staging-*")
	if err != nil {
		return "", Source{}, "", skillError("", err.Error())
	}
	if err := copySkillDir(targetDir, staged); err != nil {
		_ = os.RemoveAll(staged)
		return "", Source{}, "", skillError("", err.Error())
	}
	fallback := filepath.Base(targetDir)
	if targetDir == cloneDir {
		base := filepath.Base(strings.TrimSuffix(parsedURL, ".git"))
		if base != "" && base != "." && base != "/" {
			fallback = base
		}
	}
	src := Source{
		Kind:    "git",
		URL:     parsedURL,
		Ref:     ref,
		Subpath: resolvedSubpath,
	}
	return staged, src, fallback, nil
}

func parseGitSource(rawURL, rawRef, rawSubpath string) (string, string, string, error) {
	u := strings.TrimSpace(rawURL)
	ref := strings.TrimSpace(rawRef)
	subpath := strings.Trim(strings.TrimSpace(rawSubpath), "/")
	if u == "" {
		return "", "", "", errors.New("Git URL or GitHub owner/repo is required.")
	}
	if strings.Contains(u, "://") || strings.HasPrefix(u, "git@") || filepath.IsAbs(u) {
		for _, prefix := range []string{"https://github.com/", "http://github.com/"} {
			if strings.HasPrefix(u, prefix) {
				rest := strings.TrimPrefix(u, prefix)
				rest = strings.TrimSuffix(rest, "/")
				parts := strings.Split(rest, "/")
				if len(parts) >= 4 && (parts[2] == "tree" || parts[2] == "blob") {
					repoURL := fmt.Sprintf("https://github.com/%s/%s.git", parts[0], strings.TrimSuffix(parts[1], ".git"))
					if ref == "" {
						ref = parts[3]
					}
					if subpath == "" && len(parts) > 4 {
						subParts := parts[4:]
						if parts[2] == "blob" && strings.EqualFold(subParts[len(subParts)-1], skillFileName) {
							subParts = subParts[:len(subParts)-1]
						}
						subpath = strings.Join(subParts, "/")
					}
					return repoURL, ref, cleanSubpath(subpath), nil
				}
			}
		}
		return u, ref, cleanSubpath(subpath), nil
	}
	parts := strings.Split(strings.Trim(u, "/"), "/")
	if len(parts) >= 2 && !strings.Contains(parts[0], ":") && !strings.Contains(parts[0], ".") {
		repoURL := fmt.Sprintf("https://github.com/%s/%s.git", parts[0], strings.TrimSuffix(parts[1], ".git"))
		if subpath == "" && len(parts) > 2 {
			subpath = strings.Join(parts[2:], "/")
		}
		return repoURL, ref, cleanSubpath(subpath), nil
	}
	return "", "", "", fmt.Errorf("Invalid git URL %q.", u)
}

func cleanSubpath(p string) string {
	trimmed := strings.Trim(strings.TrimSpace(p), "/")
	if trimmed == "" || trimmed == "." {
		return ""
	}
	cleaned := filepath.ToSlash(filepath.Clean(trimmed))
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return ""
	}
	return cleaned
}

func locateSkillInRepo(repoDir, subpath string) (string, string, error) {
	if subpath != "" {
		clean := cleanSubpath(subpath)
		if clean == "" {
			return "", "", fmt.Errorf("Invalid skill subpath %q.", subpath)
		}
		candidate := filepath.Join(repoDir, filepath.FromSlash(clean))
		if _, ok := findSkillMarkdown(candidate); !ok {
			return "", "", fmt.Errorf("Subpath %q does not contain SKILL.md.", subpath)
		}
		return candidate, clean, nil
	}
	if _, ok := findSkillMarkdown(repoDir); ok {
		return repoDir, "", nil
	}
	var found []string
	_ = filepath.WalkDir(repoDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() && (d.Name() == ".git" || d.Name() == "node_modules") {
			return filepath.SkipDir
		}
		if !d.IsDir() && strings.EqualFold(d.Name(), skillFileName) {
			rel, err := filepath.Rel(repoDir, filepath.Dir(path))
			if err == nil && rel != "." {
				found = append(found, filepath.ToSlash(rel))
			}
		}
		return nil
	})
	sort.Strings(found)
	if len(found) == 1 {
		return filepath.Join(repoDir, filepath.FromSlash(found[0])), found[0], nil
	}
	if len(found) > 1 {
		limit := len(found)
		if limit > 8 {
			limit = 8
		}
		return "", "", fmt.Errorf("Repository contains multiple skills; specify a subpath (found: %s).", strings.Join(found[:limit], ", "))
	}
	return "", "", errors.New("Repository does not contain a SKILL.md file.")
}

func copySkillDir(srcDir, dstDir string) error {
	srcReal, err := filepath.EvalSymlinks(srcDir)
	if err != nil {
		return err
	}
	srcReal = filepath.Clean(srcReal)
	fileCount := 0
	var totalBytes int64
	normalizedRootMD := false

	err = filepath.WalkDir(srcReal, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == srcReal {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if name == ".git" || name == "node_modules" {
				return filepath.SkipDir
			}
			rel, err := filepath.Rel(srcReal, path)
			if err != nil {
				return err
			}
			return os.MkdirAll(filepath.Join(dstDir, rel), 0o755)
		}
		if name == ".DS_Store" {
			return nil
		}
		rel, err := filepath.Rel(srcReal, path)
		if err != nil {
			return err
		}
		if d.Type()&os.ModeSymlink != 0 {
			resolved, err := filepath.EvalSymlinks(path)
			if err != nil {
				return nil
			}
			resolvedClean := filepath.Clean(resolved)
			if resolvedClean != srcReal && !strings.HasPrefix(resolvedClean, srcReal+string(os.PathSeparator)) {
				return fmt.Errorf("Refusing to copy symlink %q pointing outside the skill directory.", rel)
			}
			info, err := os.Stat(resolvedClean)
			if err != nil || info.IsDir() {
				return nil
			}
			path = resolvedClean
		}
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		fileCount++
		if fileCount > maxCopyFiles {
			return fmt.Errorf("Skill exceeds maximum file count (%d).", maxCopyFiles)
		}
		totalBytes += info.Size()
		if totalBytes > maxCopyBytes {
			return fmt.Errorf("Skill exceeds maximum size (%d MiB).", maxCopyBytes>>20)
		}
		dstRel := rel
		if !strings.ContainsRune(rel, os.PathSeparator) && strings.EqualFold(name, skillFileName) && !normalizedRootMD {
			dstRel = skillFileName
			normalizedRootMD = true
		}
		return copyFile(path, filepath.Join(dstDir, dstRel), info.Mode().Perm())
	})
	return err
}

func copyFile(src, dst string, perm fs.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if perm == 0 {
		perm = 0o644
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, perm)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func swapDir(stagedDir, targetDir string) error {
	backup := ""
	if _, err := os.Stat(targetDir); err == nil {
		backup = targetDir + ".bak-" + fmt.Sprintf("%d", time.Now().UnixNano())
		if err := os.Rename(targetDir, backup); err != nil {
			return err
		}
	}
	if err := os.Rename(stagedDir, targetDir); err != nil {
		if backup != "" {
			_ = os.Rename(backup, targetDir)
		}
		return err
	}
	if backup != "" {
		_ = os.RemoveAll(backup)
	}
	return nil
}

func computeDirHash(dir string) (string, error) {
	files, err := listSkillFiles(dir)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	for _, rel := range files {
		_, _ = h.Write([]byte(rel))
		_, _ = h.Write([]byte{0})
		data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
		if err != nil {
			return "", err
		}
		_, _ = h.Write(data)
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func listSkillFiles(dir string) ([]string, error) {
	var files []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" || d.Name() == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Name() == ".DS_Store" {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	return files, nil
}

func findSkillMarkdown(dir string) (string, bool) {
	exact := filepath.Join(dir, skillFileName)
	if info, err := os.Stat(exact); err == nil && !info.IsDir() {
		return exact, true
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", false
	}
	for _, entry := range entries {
		if !entry.IsDir() && strings.EqualFold(entry.Name(), skillFileName) {
			return filepath.Join(dir, entry.Name()), true
		}
	}
	return "", false
}

func parseSkillMarkdown(content, fallbackName string) (string, string) {
	clean := strings.TrimPrefix(content, "\ufeff")
	lines := strings.Split(strings.ReplaceAll(clean, "\r\n", "\n"), "\n")
	var name, desc string
	bodyStart := 0
	if len(lines) > 0 && strings.TrimSpace(lines[0]) == "---" {
		end := -1
		for i := 1; i < len(lines); i++ {
			if strings.TrimSpace(lines[i]) == "---" {
				end = i
				break
			}
		}
		if end > 0 {
			bodyStart = end + 1
			for i := 1; i < end; i++ {
				line := strings.TrimSpace(lines[i])
				if line == "" || strings.HasPrefix(line, "#") {
					continue
				}
				colon := strings.IndexByte(line, ':')
				if colon <= 0 {
					continue
				}
				key := strings.ToLower(strings.TrimSpace(line[:colon]))
				val := strings.TrimSpace(line[colon+1:])
				if val == "|" || val == ">" || val == "|-" || val == ">-" {
					var parts []string
					for i+1 < end && (strings.HasPrefix(lines[i+1], " ") || strings.HasPrefix(lines[i+1], "\t")) {
						i++
						parts = append(parts, strings.TrimSpace(lines[i]))
					}
					val = strings.Join(parts, " ")
				} else {
					val = unquoteYAML(val)
				}
				switch key {
				case "name":
					if name == "" {
						name = val
					}
				case "description":
					if desc == "" {
						desc = val
					}
				}
			}
		}
	}
	if name == "" {
		for _, line := range lines[bodyStart:] {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "# ") {
				name = strings.TrimSpace(strings.TrimPrefix(trimmed, "# "))
				break
			}
		}
	}
	if name == "" {
		name = strings.TrimSpace(fallbackName)
	}
	if name == "" {
		name = "skill"
	}
	return name, desc
}

func unquoteYAML(val string) string {
	if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
		return val[1 : len(val)-1]
	}
	return val
}

func quoteYAML(val string) string {
	escaped := strings.ReplaceAll(val, `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `"`, `\"`)
	return `"` + escaped + `"`
}

func slugifySkillID(raw string) string {
	lower := strings.ToLower(strings.TrimSpace(raw))
	var b strings.Builder
	prevDash := false
	for _, r := range lower {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevDash = false
		} else if r == '_' && b.Len() > 0 {
			b.WriteRune(r)
			prevDash = false
		} else if b.Len() > 0 && !prevDash {
			b.WriteByte('-')
			prevDash = true
		}
		if b.Len() >= 64 {
			break
		}
	}
	out := strings.Trim(b.String(), "-_")
	if len(out) > 64 {
		out = strings.Trim(out[:64], "-_")
	}
	return out
}

func expandPath(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if trimmed == "~" || strings.HasPrefix(trimmed, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		if trimmed == "~" {
			return filepath.Abs(home)
		}
		trimmed = filepath.Join(home, trimmed[2:])
	}
	return filepath.Abs(trimmed)
}

func textVal(v any) string {
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

func rawString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func nowISO() string {
	return time.Now().UTC().Format(time.RFC3339Nano)
}
