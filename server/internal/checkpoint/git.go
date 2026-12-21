package checkpoint

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

type repository struct{ cwd, top, common, index string }
type leaseKey struct{}
type outputBuffer struct {
	bytes.Buffer
	limit    int
	overflow bool
}

func (b *outputBuffer) Write(p []byte) (int, error) {
	n := len(p)
	remaining := b.limit - b.Len()
	if len(p) > remaining {
		b.overflow = true
		p = p[:max(remaining, 0)]
	}
	_, e := b.Buffer.Write(p)
	return n, e
}

var objectPattern = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

func objectID(s string) bool { return objectPattern.MatchString(s) }
func gitEnvironment(extra map[string]string) []string {
	env := []string{}
	for _, v := range os.Environ() {
		key, _, _ := strings.Cut(v, "=")
		if strings.HasPrefix(key, "GIT_") && key != "GIT_CONFIG_GLOBAL" && key != "GIT_CONFIG_NOSYSTEM" {
			continue
		}
		if _, ok := extra[key]; ok {
			continue
		}
		if key == "LC_ALL" {
			continue
		}
		env = append(env, v)
	}
	env = append(env, "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0", "GIT_NO_LAZY_FETCH=1", "GIT_NO_REPLACE_OBJECTS=1", "LC_ALL=C")
	for k, v := range extra {
		env = append(env, k+"="+v)
	}
	return env
}
func runGit(ctx context.Context, cwd string, env map[string]string, input []byte, maxBytes int, args ...string) ([]byte, error) {
	if e := ctx.Err(); e != nil {
		return nil, errAt("CheckpointGitError", "cancelled", args[0], cwd, e)
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	configs := []string{"-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null", "-c", "core.splitIndex=false", "-c", "splitIndex.sharedIndexExpire=never", "-c", "gc.auto=0", "-c", "maintenance.auto=false", "-c", "core.quotePath=true", "-c", "core.fsync=objects,reference", "-c", "core.fsyncMethod=fsync"}
	cmd := exec.CommandContext(ctx, "git", append(configs, args...)...)
	cmd.Dir = cwd
	cmd.Env = gitEnvironment(env)
	cmd.Stdin = bytes.NewReader(input)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		e := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(e, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return e
	}
	cmd.WaitDelay = time.Second
	if file, ok := ctx.Value(leaseKey{}).(*os.File); ok {
		cmd.ExtraFiles = []*os.File{file}
	}
	stdout := &outputBuffer{limit: maxBytes}
	stderr := &outputBuffer{limit: 64 * 1024}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if e := cmd.Run(); e != nil {
		category := "command_failed"
		if ctx.Err() != nil {
			category = "cancelled"
		}
		if strings.Contains(stderr.String(), "not a git repository") {
			category = "not_a_repository"
		}
		return nil, errAt("CheckpointGitError", category, args[0], cwd, e)
	}
	if stdout.overflow {
		return stdout.Bytes(), errAt("CheckpointGitError", "output_limit_exceeded", args[0], cwd, nil)
	}
	return stdout.Bytes(), nil
}
func gitText(ctx context.Context, cwd string, env map[string]string, args ...string) (string, error) {
	b, e := runGit(ctx, cwd, env, nil, 1<<20, args...)
	return strings.TrimSpace(string(b)), e
}
func gitInputText(ctx context.Context, cwd string, env map[string]string, input []byte, args ...string) (string, error) {
	b, e := runGit(ctx, cwd, env, input, 1<<20, args...)
	return strings.TrimSpace(string(b)), e
}
func discover(ctx context.Context, cwd string) (repository, error) {
	top, e := gitText(ctx, cwd, nil, "rev-parse", "--show-toplevel")
	if e != nil {
		var ge *Error
		if errors.As(e, &ge) && ge.Category == "not_a_repository" {
			return repository{}, errAt("NotGitRepositoryError", "not_a_repository", "discover", cwd, e)
		}
		return repository{}, e
	}
	common, e := gitText(ctx, cwd, nil, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if e != nil {
		return repository{}, e
	}
	index, e := gitText(ctx, cwd, nil, "rev-parse", "--path-format=absolute", "--git-path", "index")
	if e != nil {
		return repository{}, e
	}
	return repository{cwd: cwd, top: top, common: common, index: index}, nil
}
func headCommit(ctx context.Context, repo repository) (string, error) {
	headPath, e := gitText(ctx, repo.cwd, nil, "rev-parse", "--path-format=absolute", "--git-path", "HEAD")
	if e != nil {
		return "", e
	}
	head, e := os.ReadFile(headPath)
	if e != nil {
		return "", errAt("CheckpointGitError", "head_unreadable", "resolve_head", repo.cwd, e)
	}
	v := strings.TrimSpace(string(head))
	if strings.HasPrefix(v, "ref: ") {
		ref := strings.TrimPrefix(v, "ref: ")
		sha, exists, e := existingRef(ctx, repo, ref)
		if e != nil {
			return "", e
		}
		if !exists {
			return "", nil
		}
		return sha, nil
	}
	if !objectID(v) {
		return "", errAt("CheckpointGitError", "head_invalid", "resolve_head", repo.cwd, nil)
	}
	sha, e := gitText(ctx, repo.cwd, nil, "rev-parse", "--verify", "--end-of-options", v+"^{commit}")
	return sha, e
}
func existingRef(ctx context.Context, repo repository, ref string) (string, bool, error) {
	if !strings.HasPrefix(ref, "refs/") || strings.ContainsAny(ref, "\x00\r\n") {
		return "", false, errAt("CheckpointInputError", "invalid_reference", "lookup", repo.cwd, nil)
	}
	b, e := runGit(ctx, repo.cwd, nil, nil, 1<<20, "for-each-ref", "--format=%(refname)%00%(objectname)", ref)
	if e != nil {
		return "", false, e
	}
	for _, line := range strings.Split(string(b), "\n") {
		name, sha, ok := strings.Cut(line, "\x00")
		if ok && name == ref {
			if !objectID(sha) {
				return "", false, errAt("CheckpointGitError", "invalid_reference_object", "lookup", repo.cwd, nil)
			}
			return sha, true, nil
		}
	}
	return "", false, nil
}
func quoteAlternate(path string) string { return strconv.Quote(filepath.ToSlash(path)) }
func copyIndex(source, target string) error {
	f, e := os.Open(source)
	if e != nil {
		return e
	}
	defer f.Close()
	st, e := f.Stat()
	if e != nil {
		return e
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("index is not a regular file")
	}
	out, e := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	_, copyErr := io.Copy(out, f)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	earlier := st.ModTime().Add(-time.Second)
	return os.Chtimes(target, earlier, earlier)
}
func scopedArgs(prefix []string, from, to string, extra ...string) []string {
	args := append([]string(nil), prefix...)
	args = append(args, "--no-ext-diff", "--no-textconv", "--no-renames", "--relative")
	args = append(args, extra...)
	args = append(args, from, to, "--", ".")
	return args
}
func fileStats(ctx context.Context, repo repository, from, to string) ([]FileSummary, FileTotals, error) {
	if !objectID(from) || !objectID(to) {
		return nil, FileTotals{}, errAt("CheckpointInputError", "invalid_comparison_objects", "stats", repo.cwd, nil)
	}
	b, e := runGit(ctx, repo.cwd, nil, nil, DefaultMaxDiffBytes, scopedArgs([]string{"diff", "--numstat", "-z"}, from, to)...)
	if e != nil {
		return nil, FileTotals{}, e
	}
	status, e := runGit(ctx, repo.cwd, nil, nil, DefaultMaxDiffBytes, scopedArgs([]string{"diff", "--name-status", "-z"}, from, to)...)
	if e != nil {
		return nil, FileTotals{}, e
	}
	kinds := map[string]string{}
	fields := strings.Split(string(status), "\x00")
	for i := 0; i+1 < len(fields); i += 2 {
		kind := "modified"
		if fields[i] == "A" {
			kind = "added"
		}
		if fields[i] == "D" {
			kind = "deleted"
		}
		kinds[fields[i+1]] = kind
	}
	files := []FileSummary{}
	totals := FileTotals{}
	for _, record := range strings.Split(string(b), "\x00") {
		v := strings.SplitN(record, "\t", 3)
		if len(v) != 3 {
			continue
		}
		add, e := parseCount(v[0])
		if e != nil {
			return nil, FileTotals{}, e
		}
		del, e := parseCount(v[1])
		if e != nil {
			return nil, FileTotals{}, e
		}
		kind := kinds[v[2]]
		if kind == "" {
			return nil, FileTotals{}, errAt("CheckpointGitError", "file_status_missing", "stats", repo.cwd, nil)
		}
		files = append(files, FileSummary{Path: v[2], Kind: kind, Additions: add, Deletions: del})
		totals.Additions += add
		totals.Deletions += del
	}
	totals.Count = len(files)
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return files, totals, nil
}
func parseCount(v string) (int, error) {
	if v == "-" {
		return 0, nil
	}
	n, e := strconv.Atoi(v)
	if e != nil || n < 0 {
		return 0, errAt("CheckpointGitError", "numstat_invalid", "stats", "", e)
	}
	return n, nil
}
func resolveComparison(ctx context.Context, repo repository, ref, threadID string, trusted []string) (string, error) {
	legacy := false
	for _, allowed := range trusted {
		if allowed == ref && (objectID(ref) || strings.HasPrefix(ref, "refs/t3/orchestration-v2/checkpoints/") || strings.HasPrefix(ref, "refs/t3/checkpoints/")) {
			legacy = true
			break
		}
	}
	if legacy && !objectID(ref) {
		if _, e := runGit(ctx, repo.cwd, nil, nil, 1<<20, "check-ref-format", ref); e != nil {
			return "", errAt("CheckpointRefUnavailableError", "invalid_legacy_checkpoint_ref", "diff", repo.cwd, e)
		}
	}
	if !legacy && !objectID(ref) && !strings.HasPrefix(ref, RefPrefix) {
		return "", errAt("CheckpointRefUnavailableError", "app_checkpoint_required", "diff", repo.cwd, nil)
	}
	sha, e := gitText(ctx, repo.cwd, nil, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
	if e != nil {
		return "", errAt("CheckpointRefUnavailableError", "checkpoint_missing", "diff", repo.cwd, e)
	}
	if legacy {
		return sha, nil
	}
	body, e := gitText(ctx, repo.cwd, nil, "show", "-s", "--format=%B", sha)
	if e != nil {
		return "", e
	}
	var meta commitMetadata
	if !strings.HasPrefix(body, messagePrefix) || json.Unmarshal([]byte(strings.TrimPrefix(body, messagePrefix)), &meta) != nil || meta.Version != 1 || meta.ThreadID != threadID || meta.Cwd != repo.cwd {
		return "", errAt("CheckpointRefUnavailableError", "checkpoint_scope_mismatch", "diff", repo.cwd, nil)
	}
	return sha, nil
}
func (m *Manager) Diff(ctx context.Context, cwd, from, to string, o DiffOptions) (DiffResult, error) {
	if strings.TrimSpace(o.ThreadID) == "" || o.FromTurnCount < 0 || o.ToTurnCount < o.FromTurnCount {
		return DiffResult{}, errAt("CheckpointInputError", "invalid_turn_range", "diff", cwd, nil)
	}
	cwd, e := m.cwd(cwd)
	if e != nil {
		return DiffResult{}, e
	}
	repo, e := discover(ctx, cwd)
	if e != nil {
		return DiffResult{}, e
	}
	a, e := resolveComparison(ctx, repo, from, o.ThreadID, o.TrustedLegacyRefs)
	if e != nil {
		return DiffResult{}, e
	}
	b, e := resolveComparison(ctx, repo, to, o.ThreadID, o.TrustedLegacyRefs)
	if e != nil {
		return DiffResult{}, e
	}
	limit := o.MaxOutputBytes
	if limit == 0 {
		limit = DefaultMaxDiffBytes
	}
	if limit < len(TruncatedMarker) || limit > DefaultMaxDiffBytes {
		return DiffResult{}, errAt("CheckpointInputError", "invalid_output_limit", "diff", cwd, nil)
	}
	extra := []string{"--no-color"}
	if o.IgnoreWhitespace {
		extra = append(extra, "--ignore-all-space")
	}
	patch, e := runGit(ctx, cwd, nil, nil, limit+1, scopedArgs([]string{"diff"}, a, b, extra...)...)
	if e != nil {
		var ge *Error
		if !errors.As(e, &ge) || ge.Category != "output_limit_exceeded" {
			return DiffResult{}, e
		}
	}
	patch = []byte(strings.ToValidUTF8(string(patch), "�"))
	if len(patch) > limit {
		end := limit - len(TruncatedMarker)
		for end > 0 && !utf8.RuneStart(patch[end]) {
			end--
		}
		patch = append(patch[:end], []byte(TruncatedMarker)...)
	}
	return DiffResult{ThreadID: o.ThreadID, FromTurnCount: o.FromTurnCount, ToTurnCount: o.ToTurnCount, Diff: string(patch)}, nil
}
