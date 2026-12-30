package config

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"t3lite.local/server/internal/compat"
)

type Object = map[string]any

type Service struct {
	mu        sync.RWMutex
	path      string
	saved     Object
	listeners map[chan struct{}]struct{}
}

func New(baseDir string) (*Service, error) {
	p := filepath.Join(baseDir, "userdata", "settings.json")
	if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		return nil, err
	}
	s := &Service{path: p, saved: Object{}, listeners: map[chan struct{}]struct{}{}}
	b, err := os.ReadFile(p)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if len(b) > 0 {
		if err = json.Unmarshal(b, &s.saved); err != nil {
			return nil, err
		}
	}
	return s, nil
}
func clone(v Object) Object {
	b, _ := json.Marshal(v)
	out := Object{}
	_ = json.Unmarshal(b, &out)
	return out
}
func merge(dst, src Object) {
	for k, v := range src {
		sm, ok := v.(map[string]any)
		dm, ok2 := dst[k].(map[string]any)
		if ok && ok2 {
			merge(dm, sm)
		} else {
			dst[k] = v
		}
	}
}
func (s *Service) Get() Object {
	s.mu.RLock()
	defer s.mu.RUnlock()
	v := compat.DefaultServerSettings()
	merge(v, clone(s.saved))
	normalizeIdleCompaction(v, idleCompaction(v))
	return v
}
func (s *Service) Public() Object {
	v := s.Get()
	sanitizePublic(v)
	redact(v)
	return v
}

func isDisallowedModelSlug(slug string) bool {
	s := strings.ToLower(strings.TrimSpace(slug))
	return s == "agy-cli" || strings.HasPrefix(s, "agy-cli/") ||
		strings.HasPrefix(s, "antigravity/")
}

func asSlice(v any) []any {
	switch items := v.(type) {
	case []any:
		return items
	case []Object:
		out := make([]any, len(items))
		for i, item := range items {
			out[i] = item
		}
		return out
	case []string:
		out := make([]any, len(items))
		for i, item := range items {
			out[i] = item
		}
		return out
	default:
		return nil
	}
}

func modelEntrySlug(entry any) string {
	switch v := entry.(type) {
	case string:
		return v
	case map[string]any:
		s, _ := v["slug"].(string)
		return s
	default:
		return ""
	}
}

func containsDisallowedModel(list any) bool {
	for _, entry := range asSlice(list) {
		if isDisallowedModelSlug(modelEntrySlug(entry)) {
			return true
		}
	}
	return false
}

func containsDisallowedFavorite(list any) bool {
	for _, item := range asSlice(list) {
		fav := object(item)
		modelID, _ := fav["model"].(string)
		if isDisallowedModelSlug(modelID) {
			return true
		}
	}
	return false
}

func filterAllowedModelList(list any) ([]any, bool) {
	items := asSlice(list)
	if items == nil {
		return nil, false
	}
	out := make([]any, 0, len(items))
	changed := false
	for _, entry := range items {
		if isDisallowedModelSlug(modelEntrySlug(entry)) {
			changed = true
			continue
		}
		out = append(out, entry)
	}
	return out, changed
}

func sanitizePublic(v Object) {
	if favs := asSlice(v["favorites"]); favs != nil {
		filtered := make([]any, 0, len(favs))
		for _, item := range favs {
			fav := object(item)
			modelID, _ := fav["model"].(string)
			if isDisallowedModelSlug(modelID) {
				continue
			}
			filtered = append(filtered, item)
		}
		v["favorites"] = filtered
	}
	if instances, ok := v["providerInstances"].(map[string]any); ok {
		for _, rawInst := range instances {
			inst, ok := rawInst.(map[string]any)
			if !ok {
				continue
			}
			cfg, ok := inst["config"].(map[string]any)
			if !ok {
				continue
			}
			for _, key := range []string{"customModels", "models"} {
				if filtered, changed := filterAllowedModelList(cfg[key]); changed {
					cfg[key] = filtered
				}
			}
		}
	}
}
func redact(v any) {
	switch o := v.(type) {
	case map[string]any:
		for k, value := range o {
			if k == "environment" {
				if vars, ok := value.([]any); ok {
					for _, entry := range vars {
						if m, ok := entry.(map[string]any); ok && m["sensitive"] == true {
							if s, ok := m["value"].(string); ok && s != "" {
								m["value"] = ""
								m["valueRedacted"] = true
							}
						}
					}
				}
			}
			switch strings.ToLower(k) {
			case "apikey", "api_key", "accesstoken", "refreshtoken", "pass" + "word", "clientsecret":
				if s, ok := value.(string); ok && s != "" {
					o[k] = ""
				}
			}
			redact(value)
		}
	case []any:
		for _, x := range o {
			redact(x)
		}
	}
}
func (s *Service) Subscribe() (<-chan struct{}, func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := make(chan struct{}, 1)
	s.listeners[c] = struct{}{}
	return c, func() { s.mu.Lock(); delete(s.listeners, c); s.mu.Unlock() }
}
func (s *Service) Update(patch Object, mutation Object) (Object, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := clone(s.saved)
	if mutation != nil {
		id, _ := mutation["instanceId"].(string)
		operation, _ := mutation["operation"].(string)
		if id == "" {
			return nil, errors.New("instanceId is required")
		}
		instances, _ := next["providerInstances"].(map[string]any)
		if instances == nil {
			instances = Object{}
			next["providerInstances"] = instances
		}
		switch operation {
		case "create":
			if _, exists := instances[id]; exists {
				return nil, errors.New("provider instance already exists")
			}
			fallthrough
		case "upsert":
			v, ok := mutation["instance"].(map[string]any)
			if !ok {
				return nil, errors.New("provider instance is required")
			}
			driver, _ := v["driver"].(string)
			if driver == "" {
				return nil, errors.New("provider driver is required")
			}
			cfg := object(v["config"])
			if containsDisallowedModel(cfg["customModels"]) || containsDisallowedModel(cfg["models"]) {
				return nil, errors.New("agy-cli models are not supported in t3lite")
			}
			instances[id] = v
		case "remove":
			delete(instances, id)
		default:
			return nil, errors.New("invalid provider instance operation")
		}
	}
	for _, value := range object(patch["providerInstances"]) {
		cfg := object(object(value)["config"])
		if containsDisallowedModel(cfg["customModels"]) || containsDisallowedModel(cfg["models"]) {
			return nil, errors.New("agy-cli models are not supported in t3lite")
		}
	}
	if containsDisallowedFavorite(patch["favorites"]) || containsDisallowedFavorite(object(patch["migrateModelPreferences"])["favorites"]) {
		return nil, errors.New("agy-cli models are not supported in t3lite")
	}
	for _, value := range asSlice(patch["setModelFavorites"]) {
		change := object(value)
		if change["favorite"] == true {
			modelID, _ := change["model"].(string)
			if isDisallowedModelSlug(modelID) {
				return nil, errors.New("agy-cli models are not supported in t3lite")
			}
		}
	}
	if rawSel, ok := patch["defaultModelSelection"]; ok && rawSel != nil {
		sel := object(rawSel)
		selModel, _ := sel["model"].(string)
		if isDisallowedModelSlug(selModel) {
			return nil, errors.New("agy-cli models are not supported in t3lite")
		}
	}
	applyPatch(next, patch)
	raw, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(filepath.Dir(s.path), ".settings-*.json")
	if err != nil {
		return nil, err
	}
	temp := f.Name()
	defer os.Remove(temp)
	if err = f.Chmod(0600); err != nil {
		f.Close()
		return nil, err
	}
	if _, err = f.Write(append(raw, '\n')); err != nil {
		f.Close()
		return nil, err
	}
	if err = f.Sync(); err != nil {
		f.Close()
		return nil, err
	}
	if err = f.Close(); err != nil {
		return nil, err
	}
	if err = os.Rename(temp, s.path); err != nil {
		return nil, err
	}
	s.saved = next
	for c := range s.listeners {
		select {
		case c <- struct{}{}:
		default:
		}
	}
	out := compat.DefaultServerSettings()
	merge(out, clone(next))
	sanitizePublic(out)
	redact(out)
	return out, nil
}

func HasTagInSlice(raw any, target string) bool {
	trimmedTarget := strings.TrimSpace(target)
	if trimmedTarget == "" {
		return false
	}
	for _, entry := range asSlice(raw) {
		s, ok := entry.(string)
		if ok && strings.TrimSpace(s) == trimmedTarget {
			return true
		}
	}
	return false
}

func replaceTagInSlice(raw any, oldTag, newTag string) ([]any, bool) {
	items := asSlice(raw)
	if items == nil {
		return nil, false
	}
	out := make([]any, 0, len(items))
	seen := make(map[string]bool, len(items))
	changed := false
	for _, entry := range items {
		s, ok := entry.(string)
		if !ok {
			out = append(out, entry)
			continue
		}
		trimmed := strings.TrimSpace(s)
		if trimmed == oldTag {
			changed = true
			if !seen[newTag] {
				seen[newTag] = true
				out = append(out, newTag)
			}
			continue
		}
		if trimmed != "" {
			if seen[trimmed] {
				changed = true
				continue
			}
			seen[trimmed] = true
		}
		out = append(out, s)
	}
	return out, changed
}

func (s *Service) RenameThreadLabel(oldTag, newTag string) (Object, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := clone(s.saved)
	changed := false
	for _, key := range []string{"folderThreadTags", "hiddenThreadTags"} {
		if updated, didChange := replaceTagInSlice(next[key], oldTag, newTag); didChange {
			next[key] = updated
			changed = true
		}
	}
	if changed {
		raw, err := json.MarshalIndent(next, "", "  ")
		if err != nil {
			return nil, err
		}
		f, err := os.CreateTemp(filepath.Dir(s.path), ".settings-*.json")
		if err != nil {
			return nil, err
		}
		temp := f.Name()
		defer os.Remove(temp)
		if err = f.Chmod(0600); err != nil {
			f.Close()
			return nil, err
		}
		if _, err = f.Write(append(raw, '\n')); err != nil {
			f.Close()
			return nil, err
		}
		if err = f.Sync(); err != nil {
			f.Close()
			return nil, err
		}
		if err = f.Close(); err != nil {
			return nil, err
		}
		if err = os.Rename(temp, s.path); err != nil {
			return nil, err
		}
		s.saved = next
		for c := range s.listeners {
			select {
			case c <- struct{}{}:
			default:
			}
		}
	}
	out := compat.DefaultServerSettings()
	merge(out, clone(s.saved))
	sanitizePublic(out)
	redact(out)
	return out, nil
}
