// Package checkpoint snapshots worktree contents into application-owned Git refs.
// It never restores files or changes the user's HEAD, branches, or index.
package checkpoint

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type Phase string

const (
	BeforeRun           Phase = "before-run"
	AfterRun            Phase = "after-run"
	RefPrefix                 = "refs/t3/orchestration-v2/checkpoints/go/"
	DefaultMaxDiffBytes       = 10_000_000
	TruncatedMarker           = "\n\n[truncated]"
)

type Config struct{ BaseDir string }
type Manager struct{ base string }
type CaptureInput struct {
	Cwd, ThreadID, RunID string
	Phase                Phase
}
type FileSummary struct {
	Path      string `json:"path"`
	Kind      string `json:"kind"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
}
type FileTotals struct {
	Count     int `json:"count"`
	Additions int `json:"additions"`
	Deletions int `json:"deletions"`
}
type Snapshot struct {
	ID             string        `json:"id"`
	ThreadID       string        `json:"threadId"`
	RunID          string        `json:"runId"`
	Phase          Phase         `json:"phase"`
	Cwd            string        `json:"cwd"`
	RepositoryRoot string        `json:"repositoryRoot"`
	GitRef         string        `json:"gitRef"`
	Commit         string        `json:"commit"`
	Tree           string        `json:"tree"`
	Head           string        `json:"head"`
	Baseline       string        `json:"baseline"`
	Status         string        `json:"status"`
	Files          []FileSummary `json:"files"`
	Stat           FileTotals    `json:"stat"`
	CapturedAt     string        `json:"capturedAt"`
}
type CheckpointOptions struct {
	ScopeID, NodeID    string
	OrdinalWithinScope int
	AppRunOrdinal      *int
	ParentCheckpointID *string
}
type Checkpoint struct {
	ID                 string        `json:"id"`
	ThreadID           string        `json:"threadId"`
	ScopeID            string        `json:"scopeId"`
	RunID              *string       `json:"runId"`
	NodeID             string        `json:"nodeId"`
	ParentCheckpointID *string       `json:"parentCheckpointId"`
	OrdinalWithinScope int           `json:"ordinalWithinScope"`
	AppRunOrdinal      *int          `json:"appRunOrdinal"`
	Ref                string        `json:"ref"`
	Status             string        `json:"status"`
	Files              []FileSummary `json:"files"`
	CapturedAt         string        `json:"capturedAt"`
}
type DiffOptions struct {
	ThreadID                   string
	FromTurnCount, ToTurnCount int
	IgnoreWhitespace           bool
	MaxOutputBytes             int
	// Exact refs/OIDs read from an authorized imported projection; never populate this from RPC input.
	TrustedLegacyRefs []string
}
type DiffResult struct {
	ThreadID      string `json:"threadId"`
	FromTurnCount int    `json:"fromTurnCount"`
	ToTurnCount   int    `json:"toTurnCount"`
	Diff          string `json:"diff"`
}
type Error struct {
	Tag, Category, Operation, Cwd string
	Cause                         error
}

func (e *Error) Error() string { return fmt.Sprintf("%s: %s (%s)", e.Tag, e.Category, e.Operation) }
func (e *Error) Unwrap() error { return e.Cause }
func (e *Error) Wire(method string) map[string]any {
	tag := "OrchestrationGetTurnDiffError"
	if method == "orchestration.getFullThreadDiff" || strings.HasSuffix(method, "getFullThreadDiff") {
		tag = "OrchestrationGetFullThreadDiffError"
	}
	return map[string]any{"_tag": tag, "message": e.Error()}
}
func errAt(tag, category, op, cwd string, cause error) error {
	return &Error{Tag: tag, Category: category, Operation: op, Cwd: cwd, Cause: cause}
}
func New(c Config) (*Manager, error) {
	if c.BaseDir == "" {
		c.BaseDir = "."
	}
	base, e := filepath.Abs(c.BaseDir)
	if e != nil {
		return nil, e
	}
	base, e = filepath.EvalSymlinks(base)
	if e != nil {
		return nil, e
	}
	st, e := os.Stat(base)
	if e != nil {
		return nil, e
	}
	if !st.IsDir() {
		return nil, errAt("CheckpointConfigurationError", "base_not_directory", "new", base, nil)
	}
	return &Manager{base: base}, nil
}
func (m *Manager) cwd(cwd string) (string, error) {
	if strings.TrimSpace(cwd) == "" || strings.ContainsRune(cwd, 0) {
		return "", errAt("CheckpointInputError", "cwd_required", "resolve", cwd, nil)
	}
	if !filepath.IsAbs(cwd) {
		cwd = filepath.Join(m.base, cwd)
	}
	return filepath.EvalSymlinks(cwd)
}
func canonicalPhase(p Phase) (Phase, error) {
	switch p {
	case BeforeRun, "before":
		return BeforeRun, nil
	case AfterRun, "after":
		return AfterRun, nil
	}
	return "", errAt("CheckpointInputError", "invalid_phase", "capture", "", nil)
}
func digest(s string) string { b := sha256.Sum256([]byte(s)); return hex.EncodeToString(b[:]) }
func Ref(threadID, runID string, phase Phase) (string, error) {
	p, e := canonicalPhase(phase)
	if e != nil {
		return "", e
	}
	if strings.TrimSpace(threadID) == "" || strings.TrimSpace(runID) == "" {
		return "", errAt("CheckpointInputError", "identifiers_required", "reference", "", nil)
	}
	return RefPrefix + digest(threadID) + "/" + digest(runID) + "/" + string(p), nil
}
func (s Snapshot) Checkpoint(o CheckpointOptions) (Checkpoint, error) {
	if s.Status != "ready" || s.GitRef == "" || o.ScopeID == "" || o.NodeID == "" || o.OrdinalWithinScope < 0 || o.AppRunOrdinal != nil && *o.AppRunOrdinal < 1 {
		return Checkpoint{}, errAt("CheckpointInputError", "invalid_checkpoint_projection", "wire", s.Cwd, nil)
	}
	var run *string
	if s.Phase == AfterRun {
		value := s.RunID
		run = &value
	}
	return Checkpoint{ID: s.ID, ThreadID: s.ThreadID, ScopeID: o.ScopeID, RunID: run, NodeID: o.NodeID, ParentCheckpointID: o.ParentCheckpointID, OrdinalWithinScope: o.OrdinalWithinScope, AppRunOrdinal: o.AppRunOrdinal, Ref: s.GitRef, Status: s.Status, Files: s.Files, CapturedAt: s.CapturedAt}, nil
}

type commitMetadata struct {
	Version    int    `json:"version"`
	ThreadID   string `json:"threadId"`
	RunID      string `json:"runId"`
	Phase      Phase  `json:"phase"`
	Cwd        string `json:"cwd"`
	CapturedAt string `json:"capturedAt"`
	Head       string `json:"head"`
	Baseline   string `json:"baseline"`
}

const messagePrefix = "t3lite checkpoint v1\n\n"

func (m *Manager) Capture(ctx context.Context, in CaptureInput) (snapshot Snapshot, resultErr error) {
	cwd, e := m.cwd(in.Cwd)
	if e != nil {
		return Snapshot{}, errAt("CheckpointCaptureError", "cwd_unavailable", "capture", in.Cwd, e)
	}
	phase, e := canonicalPhase(in.Phase)
	if e != nil {
		return Snapshot{}, e
	}
	in.Phase = phase
	ref, e := Ref(in.ThreadID, in.RunID, phase)
	if e != nil {
		return Snapshot{}, e
	}
	repo, e := discover(ctx, cwd)
	if e != nil {
		return Snapshot{}, e
	}
	scratch, e := acquireScratch(ctx, repo.common)
	if e != nil {
		return Snapshot{}, errAt("CheckpointStorageError", "temporary_storage_failed", "capture", cwd, e)
	}
	defer func() {
		if e := scratch.Close(); e != nil && resultErr == nil {
			snapshot = Snapshot{}
			resultErr = errAt("CheckpointStorageError", "temporary_cleanup_failed", "capture", cwd, e)
		}
	}()
	ctx = context.WithValue(ctx, leaseKey{}, scratch.lease)
	if sha, exists, e := existingRef(ctx, repo, ref); e != nil {
		return Snapshot{}, e
	} else if exists {
		return loadSnapshot(ctx, repo, ref, sha, in)
	}
	baseline := ""
	if phase == AfterRun {
		before, _ := Ref(in.ThreadID, in.RunID, BeforeRun)
		sha, exists, e := existingRef(ctx, repo, before)
		if e != nil {
			return Snapshot{}, e
		}
		if !exists {
			return Snapshot{}, errAt("CheckpointBaselineMissingError", "before_run_checkpoint_missing", "capture", cwd, nil)
		}
		prior, e := loadSnapshot(ctx, repo, before, sha, CaptureInput{Cwd: cwd, ThreadID: in.ThreadID, RunID: in.RunID, Phase: BeforeRun})
		if e != nil {
			return Snapshot{}, e
		}
		baseline = prior.Commit
	}
	head, e := headCommit(ctx, repo)
	if e != nil {
		return Snapshot{}, e
	}
	index := filepath.Join(scratch.path, "index")
	objects := filepath.Join(scratch.path, "objects")
	if e = os.Mkdir(objects, 0700); e != nil {
		return Snapshot{}, errAt("CheckpointStorageError", "object_directory_failed", "capture", cwd, e)
	}
	env := map[string]string{"GIT_INDEX_FILE": index, "GIT_OBJECT_DIRECTORY": objects, "GIT_ALTERNATE_OBJECT_DIRECTORIES": quoteAlternate(filepath.Join(repo.common, "objects")), "GIT_QUARANTINE_PATH": objects, "GIT_AUTHOR_NAME": "T3 Lite Checkpoint", "GIT_AUTHOR_EMAIL": "checkpoint@localhost.invalid", "GIT_COMMITTER_NAME": "T3 Lite Checkpoint", "GIT_COMMITTER_EMAIL": "checkpoint@localhost.invalid"}
	privateLFSEnv(env, filepath.Join(scratch.path, "lfs"))
	if e = copyIndex(repo.index, index); e != nil && !errors.Is(e, os.ErrNotExist) {
		return Snapshot{}, errAt("CheckpointStorageError", "private_index_copy_failed", "capture", cwd, e)
	} else if errors.Is(e, os.ErrNotExist) {
		if _, e = runGit(ctx, cwd, env, nil, 1<<20, "read-tree", "--empty"); e != nil {
			return Snapshot{}, e
		}
	}
	if _, e = runGit(ctx, cwd, env, nil, 1<<20, "update-index", "--no-split-index"); e != nil {
		return Snapshot{}, e
	}
	if _, e = runGit(ctx, cwd, env, nil, 1<<20, "add", "--all", "--", "."); e != nil {
		return Snapshot{}, e
	}
	tree, e := gitText(ctx, cwd, env, "write-tree")
	if e != nil {
		return Snapshot{}, e
	}
	if baseline == "" {
		baseline = head
		if baseline == "" {
			emptyTree, emptyErr := gitInputText(ctx, cwd, env, []byte{}, "hash-object", "-w", "-t", "tree", "--stdin")
			if emptyErr != nil {
				return Snapshot{}, emptyErr
			}
			baseline, e = gitText(ctx, cwd, env, "commit-tree", emptyTree, "-m", "t3lite empty baseline")
			if e != nil {
				return Snapshot{}, e
			}
		}
	}
	metadata := commitMetadata{Version: 1, ThreadID: in.ThreadID, RunID: in.RunID, Phase: phase, Cwd: cwd, CapturedAt: time.Now().UTC().Format(time.RFC3339Nano), Head: head, Baseline: baseline}
	encoded, _ := json.Marshal(metadata)
	args := []string{"commit-tree", tree}
	if head != "" {
		args = append(args, "-p", head)
	} else {
		args = append(args, "-p", baseline)
	}
	args = append(args, "-m", messagePrefix+string(encoded))
	sha, e := gitText(ctx, cwd, env, args...)
	if e != nil {
		return Snapshot{}, e
	}
	if !objectID(sha) {
		return Snapshot{}, errAt("CheckpointCaptureError", "invalid_commit_object", "capture", cwd, nil)
	}
	if e = ctx.Err(); e != nil {
		return Snapshot{}, errAt("CheckpointCaptureError", "cancelled", "capture", cwd, e)
	}
	if e = publishLFS(ctx, repo, filepath.Join(scratch.path, "lfs"), captureToken(scratch.path)); e != nil {
		return Snapshot{}, errAt("CheckpointStorageError", "lfs_publication_failed", "capture", cwd, e)
	}
	if e = publishObjects(objects, filepath.Join(repo.common, "objects")); e != nil {
		return Snapshot{}, errAt("CheckpointStorageError", "object_publication_failed", "capture", cwd, e)
	}
	// A competing capture may have published the same phase first. Never overwrite it.
	zero := strings.Repeat("0", len(sha))
	if _, e = runGit(ctx, cwd, nil, nil, 1<<20, "update-ref", "--no-deref", ref, sha, zero); e != nil {
		winner, exists, lookupErr := existingRef(ctx, repo, ref)
		if lookupErr != nil {
			return Snapshot{}, lookupErr
		}
		if !exists {
			return Snapshot{}, e
		}
		sha = winner
	}
	return loadSnapshot(ctx, repo, ref, sha, in)
}
func (m *Manager) Lookup(ctx context.Context, in CaptureInput) (Snapshot, error) {
	cwd, e := m.cwd(in.Cwd)
	if e != nil {
		return Snapshot{}, e
	}
	repo, e := discover(ctx, cwd)
	if e != nil {
		return Snapshot{}, e
	}
	ref, e := Ref(in.ThreadID, in.RunID, in.Phase)
	if e != nil {
		return Snapshot{}, e
	}
	sha, exists, e := existingRef(ctx, repo, ref)
	if e != nil {
		return Snapshot{}, e
	}
	if !exists {
		return Snapshot{}, errAt("CheckpointRefUnavailableError", "checkpoint_missing", "lookup", cwd, nil)
	}
	in.Phase, e = canonicalPhase(in.Phase)
	if e != nil {
		return Snapshot{}, e
	}
	return loadSnapshot(ctx, repo, ref, sha, in)
}
func loadSnapshot(ctx context.Context, repo repository, ref, sha string, in CaptureInput) (Snapshot, error) {
	body, e := gitText(ctx, repo.cwd, nil, "show", "-s", "--format=%B", sha)
	if e != nil {
		return Snapshot{}, e
	}
	if !strings.HasPrefix(body, messagePrefix) {
		return Snapshot{}, errAt("CheckpointCaptureError", "checkpoint_metadata_invalid", "load", repo.cwd, nil)
	}
	var meta commitMetadata
	if e = json.Unmarshal([]byte(strings.TrimPrefix(body, messagePrefix)), &meta); e != nil || meta.Version != 1 || meta.ThreadID != in.ThreadID || meta.RunID != in.RunID || meta.Phase != in.Phase || meta.Cwd != repo.cwd {
		return Snapshot{}, errAt("CheckpointCaptureError", "checkpoint_metadata_mismatch", "load", repo.cwd, e)
	}
	if _, e = time.Parse(time.RFC3339Nano, meta.CapturedAt); e != nil {
		return Snapshot{}, errAt("CheckpointCaptureError", "checkpoint_timestamp_invalid", "load", repo.cwd, e)
	}
	tree, e := gitText(ctx, repo.cwd, nil, "rev-parse", "--verify", sha+"^{tree}")
	if e != nil {
		return Snapshot{}, e
	}
	files, totals, e := fileStats(ctx, repo, meta.Baseline, sha)
	if e != nil {
		return Snapshot{}, e
	}
	return Snapshot{ID: "checkpoint:go:" + digest(ref), ThreadID: meta.ThreadID, RunID: meta.RunID, Phase: meta.Phase, Cwd: repo.cwd, RepositoryRoot: repo.top, GitRef: ref, Commit: sha, Tree: tree, Head: meta.Head, Baseline: meta.Baseline, Status: "ready", Files: files, Stat: totals, CapturedAt: meta.CapturedAt}, nil
}
