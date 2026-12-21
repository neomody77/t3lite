// Package workbench implements filesystem project and workspace RPCs.
// Local Git commands belong to the agent's CLI, not this service.
package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"t3lite.local/server/internal/config"
	"t3lite.local/server/internal/orchestration"
	"t3lite.local/server/internal/store"
	"t3lite.local/server/internal/workspace"
)

type Object = map[string]any

type Launch struct {
	Command        string
	Args           []string
	Target, Editor string
	Wait           bool
}
type Config struct {
	BaseDir, Cwd string
	Engine       *orchestration.Engine
	Workspace    *workspace.Service
	Settings     *config.Service
	Launch       func(context.Context, Launch) error
	LookPath     func(string) (string, error)
	// Legacy configuration fields are accepted for callers; Git adapters are never invoked.
	LookupRepository func(context.Context, Object) (Object, error)
	HTTPClient       HTTPClient
	RepositoryToken  func(context.Context, string, string) (string, error)
	PollInterval     time.Duration
}
type Service struct {
	cfg       Config
	done      chan struct{}
	closeOnce sync.Once
}
type Error struct {
	Fields Object
	Cause  error
}

func (e *Error) Error() string {
	for _, k := range []string{"message", "detail"} {
		if v := text(e.Fields[k]); v != "" {
			return v
		}
	}
	return text(e.Fields["_tag"])
}
func (e *Error) Unwrap() error { return e.Cause }
func (e *Error) Wire() Object  { return clone(e.Fields) }
func typed(tag string, fields Object, cause error) error {
	fields["_tag"] = tag
	return &Error{fields, cause}
}
func projectError(message string, cause error) error {
	return typed("OrchestrationDispatchCommandError", Object{"message": message}, cause)
}
func folderError(operation, detail string, cause error) error {
	return typed("WorkspaceFoldersError", Object{"operation": operation, "detail": detail}, cause)
}
func taskError(operation, detail string, cause error) error {
	return typed("TaskFolderError", Object{"operation": operation, "detail": detail}, cause)
}
func New(cfg Config) (*Service, error) {
	if cfg.Engine == nil || cfg.Engine.Store == nil {
		return nil, errors.New("workbench requires an orchestration engine and store")
	}
	if cfg.BaseDir == "" {
		return nil, errors.New("workbench requires BaseDir")
	}
	var err error
	cfg.BaseDir, err = filepath.Abs(cfg.BaseDir)
	if err != nil {
		return nil, err
	}
	if cfg.Cwd == "" {
		cfg.Cwd = cfg.BaseDir
	}
	cfg.Cwd, err = filepath.Abs(cfg.Cwd)
	if err != nil {
		return nil, err
	}
	if cfg.Workspace == nil {
		cfg.Workspace, err = workspace.New(workspace.Config{BaseDir: cfg.BaseDir})
		if err != nil {
			return nil, err
		}
	}
	if cfg.LookPath == nil {
		cfg.LookPath = exec.LookPath
	}
	if cfg.Launch == nil {
		cfg.Launch = launchProcess
	}
	return &Service{cfg: cfg, done: make(chan struct{})}, nil
}
func (s *Service) Close() { s.closeOnce.Do(func() { close(s.done) }) }

var unaryMethods = []string{"projects.ensureScratch", "projects.createNew", "projects.createFromThread", "workspace.listFolders", "workspace.scanFolders", "workspace.taskFolder", "workspace.addTaskFolderRepository", "sourceControl.lookupRepository", "issues.linkedThreads", "pullRequests.linkedThreads", "worktreeSetup.cancel", "shell.openInEditor"}
var streamMethods = []string{"subscribeVcsStatus", "subscribeVcsBranch", "subscribeWorktreeSetup"}

func Methods() []string {
	out := append([]string{}, unaryMethods...)
	return append(out, streamMethods...)
}
func (s *Service) Dispatch(ctx context.Context, method string, p Object) (any, bool, error) {
	var value any
	var err error
	switch method {
	case "projects.ensureScratch":
		value, err = s.ensureScratch(ctx)
	case "projects.createNew":
		value, err = s.createNew(ctx, text(p["name"]))
	case "projects.createFromThread":
		value, err = s.promote(ctx, text(p["threadId"]))
	case "workspace.scanFolders":
		value, err = s.scan(ctx, text(p["workspaceRoot"]), 128)
	case "workspace.listFolders":
		value, err = s.listFolders(ctx, text(p["projectId"]))
	case "workspace.taskFolder":
		var folder Object
		folder, err = s.findTaskFolder(ctx, text(p["worktreePath"]))
		value = Object{"taskFolder": nil}
		if folder != nil {
			value = Object{"taskFolder": folder}
		}
	case "workspace.addTaskFolderRepository":
		err = taskError("add-repository", workspace.GitDisabledMessage, nil)
	case "sourceControl.lookupRepository":
		value, err = s.lookupRepository(ctx, p)
	case "issues.linkedThreads", "pullRequests.linkedThreads":
		value, err = s.linkedThreads(ctx, method, p)
	case "worktreeSetup.cancel":
		value = Object{"cancelled": false}
	case "shell.openInEditor":
		err = s.openEditor(ctx, p)
	default:
		return nil, false, nil
	}
	return value, true, err
}
func (s *Service) Subscribe(ctx context.Context, method string, p Object, emit func(any) error) (bool, error) {
	switch method {
	case "subscribeVcsStatus", "subscribeVcsBranch":
		return true, s.subscribeVCS(ctx, method, p, emit)
	case "subscribeWorktreeSetup":
		return true, s.subscribeSetup(ctx, text(p["threadId"]), emit)
	default:
		return false, nil
	}
}
func text(v any) string { s, _ := v.(string); return s }
func obj(v any) Object {
	o, _ := v.(map[string]any)
	if o == nil {
		return Object{}
	}
	return o
}
func arr(v any) []any {
	switch a := v.(type) {
	case []any:
		return a
	case []Object:
		r := make([]any, len(a))
		for i, v := range a {
			r[i] = v
		}
		return r
	}
	return []any{}
}
func clone(o Object) Object {
	b, _ := json.Marshal(o)
	r := Object{}
	_ = json.Unmarshal(b, &r)
	return r
}
func canonical(path string) string {
	p := filepath.Clean(path)
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real
	}
	parent := filepath.Dir(p)
	if parent == p {
		return p
	}
	return filepath.Join(canonical(parent), filepath.Base(p))
}
func within(path, root string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && (rel == "." || filepath.IsLocal(rel))
}
func (s *Service) path(path string) string {
	if path == "~" || strings.HasPrefix(path, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			path = filepath.Join(home, strings.TrimPrefix(path, "~"))
		}
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(s.cfg.Cwd, path)
	}
	return filepath.Clean(path)
}
func (s *Service) settings() Object {
	if s.cfg.Settings == nil {
		return Object{}
	}
	return s.cfg.Settings.Get()
}
func (s *Service) getProject(ctx context.Context, id string) (Object, error) {
	var p Object
	err := s.cfg.Engine.Store.View(ctx, func(tx *store.Tx) error { var err error; p, err = tx.Get("project", id); return err })
	return p, err
}
func exists(path string) bool { _, err := os.Stat(path); return err == nil }
func ownHistory(path string) bool {
	st, err := os.Stat(filepath.Join(path, ".git"))
	return err == nil && st.IsDir()
}
func repository(path string) bool { return exists(filepath.Join(path, ".git")) }
