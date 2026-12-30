package host

import (
	"context"
	"encoding/json"
	"errors"

	"t3lite.local/server/internal/orchestration"
	"t3lite.local/server/internal/provider"
	"t3lite.local/server/internal/store"
)

func (s *Server) providerInstances() Object {
	instances := Object{
		"codex":       Object{"driver": "codex", "displayName": "Codex", "enabled": true, "config": Object{}},
		"claudeAgent": Object{"driver": "claudeAgent", "displayName": "Claude Code", "enabled": true, "config": Object{}},
		"antigravity": Object{"driver": "antigravity", "displayName": "Antigravity", "enabled": false, "config": Object{}},
		"pi":          Object{"driver": "pi", "displayName": "Pi", "enabled": false, "config": Object{}},
		"grok":        Object{"driver": "grok", "displayName": "Grok", "enabled": false, "config": Object{}},
		"kiro":        Object{"driver": "kiro", "displayName": "Kiro", "enabled": false, "config": Object{}},
		"fx":          Object{"driver": "fx", "displayName": "fx", "enabled": false, "config": Object{}},
		"opencode":    Object{"driver": "opencode", "displayName": "OpenCode", "enabled": false, "config": Object{}},
		"muse":        Object{"driver": "muse", "displayName": "Muse", "enabled": false, "config": Object{}},
		"cursor":      Object{"driver": "cursor", "displayName": "Cursor", "enabled": false, "config": Object{}},
	}
	for id, value := range orchestration.Obj(s.Settings.Get()["providerInstances"]) {
		instances[id] = value
	}
	return instances
}
func (s *Server) providerControl() *provider.ControlConfig {
	return &provider.ControlConfig{
		Instances:        func(ctx context.Context) (map[string]any, error) { return s.providerInstances(), ctx.Err() },
		UpdateInstance:   s.updateProviderInstance,
		StoreCredentials: s.storeProviderCredentials,
		NativeProject:    s.nativeProject,
		NativeProjects: func(ctx context.Context) ([]provider.NativeProject, error) {
			var projects []Object
			if err := s.Store.View(ctx, func(tx *store.Tx) error { var err error; projects, err = tx.List("project"); return err }); err != nil {
				return nil, err
			}
			out := []provider.NativeProject{}
			for _, p := range projects {
				if p["deletedAt"] != nil {
					continue
				}
				project, err := s.nativeProject(ctx, orchestration.Text(p["id"]))
				if err != nil {
					return nil, err
				}
				out = append(out, project)
			}
			return out, nil
		},
		ImportNative: func(ctx context.Context, project provider.NativeProject, history provider.NativeHistory) (bool, error) {
			raw, err := json.Marshal(history)
			if err != nil {
				return false, err
			}
			var data Object
			if err = json.Unmarshal(raw, &data); err != nil {
				return false, err
			}
			return s.Engine.ImportNative(ctx, project.ID, data)
		},
	}
}
func (s *Server) nativeProject(ctx context.Context, id string) (provider.NativeProject, error) {
	var result provider.NativeProject
	err := s.Store.View(ctx, func(tx *store.Tx) error {
		p, err := tx.Get("project", id)
		if err != nil {
			return err
		}
		if p["deletedAt"] != nil {
			return errors.New("project was deleted")
		}
		result = provider.NativeProject{ID: id, Path: orchestration.Text(p["workspaceRoot"]), Title: orchestration.Text(p["title"]), Worktrees: []string{}}
		threads, err := tx.ListThreadHeaders()
		if err != nil {
			return err
		}
		seen := map[string]bool{}
		for _, projection := range threads {
			thread := orchestration.Obj(projection["thread"])
			path := orchestration.Text(thread["worktreePath"])
			if thread["projectId"] == id && thread["deletedAt"] == nil && path != "" && !seen[path] {
				seen[path] = true
				result.Worktrees = append(result.Worktrees, path)
			}
		}
		return nil
	})
	if err != nil {
		return result, err
	}
	result.Imported, err = s.Engine.NativeImports(ctx, id)
	return result, err
}
func (s *Server) storeProviderCredentials(ctx context.Context, id string, values map[string]string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	instance := orchestration.Obj(s.providerInstances()[id])
	if len(instance) == 0 {
		return errors.New("provider instance does not exist")
	}
	environment := orchestration.Arr(instance["environment"])
	for name, value := range values {
		entry := Object{"name": name, "value": value, "sensitive": true}
		found := false
		for i, v := range environment {
			if orchestration.Obj(v)["name"] == name {
				environment[i] = entry
				found = true
				break
			}
		}
		if !found {
			environment = append(environment, entry)
		}
	}
	instance["environment"] = environment
	return s.updateProviderInstance(ctx, id, instance)
}

// Install and login callbacks can outlive the RPC that started them.
func (s *Server) updateProviderInstance(ctx context.Context, id string, instance Object) error {
	if !s.drain.TryRLock() {
		return errDraining
	}
	defer s.drain.RUnlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	_, err := s.Settings.Update(Object{}, Object{"operation": "upsert", "instanceId": id, "instance": instance})
	return err
}
