package system

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"
)

const defaultRegistryURL = "https://cdn.agentclientprotocol.com/registry/v1/latest/registry.json"

var registryAgentID = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,127}$`)
var identityWords = regexp.MustCompile(`[^a-z0-9]+`)

func (s *Service) registryIndex(ctx context.Context) (Object, error) {
	endpoint := s.config.RegistryURL
	if endpoint == "" {
		endpoint = defaultRegistryURL
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if e != nil {
		return nil, registryError("registry_unavailable", "Invalid ACP registry URL.")
	}
	response, e := s.httpClient().Do(req)
	if e == nil {
		defer response.Body.Close()
		if response.StatusCode >= 200 && response.StatusCode < 300 {
			b, e := io.ReadAll(io.LimitReader(response.Body, 1024*1024+1))
			if e == nil && len(b) <= 1024*1024 {
				var index Object
				if json.Unmarshal(b, &index) == nil && text(index["version"]) != "" && len(asArray(index["agents"])) <= 512 {
					_ = atomicWrite(filepath.Join(s.config.BaseDir, "userdata", "cache", "acp-registry", "registry.json"), b)
					return index, nil
				}
			}
		}
	}
	// This cache belongs to the current BaseDir; no other install or provider home is consulted.
	b, e := os.ReadFile(filepath.Join(s.config.BaseDir, "userdata", "cache", "acp-registry", "registry.json"))
	if e == nil && len(b) <= 1024*1024 {
		var index Object
		if json.Unmarshal(b, &index) == nil && text(index["version"]) != "" && len(asArray(index["agents"])) <= 512 {
			return index, nil
		}
	}
	return nil, registryError("registry_unavailable", "Could not read the ACP Registry index.")
}
func registryRank(agent Object, query string) int {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return 100
	}
	id, name, description := strings.ToLower(text(agent["id"])), strings.ToLower(text(agent["name"])), strings.ToLower(text(agent["description"]))
	authorParts := []string{}
	for _, a := range asArray(agent["authors"]) {
		authorParts = append(authorParts, text(a))
	}
	authors := strings.ToLower(strings.Join(authorParts, " "))
	if id == q || name == q {
		return 0
	}
	if strings.HasPrefix(id, q) || strings.HasPrefix(name, q) {
		return 10
	}
	terms := strings.Fields(q)
	every := func(test func(string) bool) bool {
		for _, term := range terms {
			if !test(term) {
				return false
			}
		}
		return true
	}
	tokens := identityWords.Split(id+" "+name, -1)
	if every(func(t string) bool {
		for _, token := range tokens {
			if strings.HasPrefix(token, t) {
				return true
			}
		}
		return false
	}) {
		return 20
	}
	if every(func(t string) bool { return strings.Contains(id, t) || strings.Contains(name, t) }) {
		return 30
	}
	if every(func(t string) bool { return strings.Contains(authors, t) }) {
		return 40
	}
	if every(func(t string) bool { return strings.Contains(id+" "+name+" "+authors+" "+description, t) }) {
		return 50
	}
	return -1
}
func (s *Service) searchRegistry(ctx context.Context, p Object) (Object, error) {
	index, e := s.registryIndex(ctx)
	if e != nil {
		return nil, e
	}
	type ranked struct {
		value Object
		rank  int
	}
	rankedAgents := []ranked{}
	platform := map[string]string{"darwin": "darwin", "linux": "linux", "windows": "windows"}[runtime.GOOS]
	arch := map[string]string{"arm64": "aarch64", "amd64": "x86_64"}[runtime.GOARCH]
	target := platform + "-" + arch
	manager := map[string]bool{}
	for _, raw := range asArray(index["agents"]) {
		a := obj(raw)
		if !validSearchAgent(a) {
			continue
		}
		rank := registryRank(a, text(p["query"]))
		if rank < 0 {
			continue
		}
		distribution := obj(a["distribution"])
		kind, integrity := "", "registry"
		binary := obj(obj(distribution["binary"])[target])
		if binary == nil && target == "windows-aarch64" {
			binary = obj(obj(distribution["binary"])["windows-x86_64"])
		}
		if binary != nil {
			kind = "binary"
			if binary["sha256"] != nil {
				integrity = "sha256"
			}
		} else if obj(distribution["npx"]) != nil {
			kind = "npx"
		} else if obj(distribution["uvx"]) != nil {
			kind = "uvx"
		}
		if kind == "" {
			continue
		}
		if kind != "binary" {
			exe := "npm"
			if kind == "uvx" {
				exe = "uv"
			}
			available, known := manager[exe]
			if !known {
				_, e := s.config.Command(ctx, exe, "--version")
				available = e == nil
				manager[exe] = available
			}
			if !available {
				continue
			}
		}
		v := Object{"id": a["id"], "name": a["name"], "version": a["version"], "description": text(a["description"]), "authors": []any{}, "license": nil, "website": nil, "repository": nil, "icon": nil, "distribution": kind, "integrity": integrity}
		if authors := asArray(a["authors"]); authors != nil {
			if len(authors) > 16 {
				continue
			}
			valid := true
			for _, author := range authors {
				if _, ok := author.(string); !ok || len(text(author)) > 256 {
					valid = false
				}
			}
			if !valid {
				continue
			}
			v["authors"] = authors
		}
		valid := true
		for _, key := range []string{"license", "website", "repository", "icon"} {
			if a[key] != nil {
				value, ok := a[key].(string)
				limit := 2048
				if key == "license" {
					limit = 128
				}
				if !ok || len(value) > limit {
					valid = false
					break
				}
				v[key] = value
			}
		}
		if !valid {
			continue
		}
		rankedAgents = append(rankedAgents, ranked{v, rank})
	}
	sort.Slice(rankedAgents, func(i, j int) bool {
		a, b := rankedAgents[i], rankedAgents[j]
		if a.rank != b.rank {
			return a.rank < b.rank
		}
		an, bn := strings.ToLower(text(a.value["name"])), strings.ToLower(text(b.value["name"]))
		if an == bn {
			return text(a.value["id"]) < text(b.value["id"])
		}
		return an < bn
	})
	limit := 20
	if p["limit"] != nil {
		limit = int(number(p["limit"]))
	}
	limit = max(1, min(512, limit))
	if len(rankedAgents) > limit {
		rankedAgents = rankedAgents[:limit]
	}
	agents := []Object{}
	for _, a := range rankedAgents {
		agents = append(agents, a.value)
	}
	return Object{"agents": agents}, nil
}

func validSearchAgent(a Object) bool {
	if !registryAgentID.MatchString(text(a["id"])) {
		return false
	}
	for key, limit := range map[string]int{"name": 160, "version": 128, "description": 1024} {
		v, ok := a[key].(string)
		if !ok || len(v) > limit || (key != "description" && strings.TrimSpace(v) == "") {
			return false
		}
	}
	if value, present := a["authors"]; present {
		authors, ok := value.([]any)
		if !ok || len(authors) > 16 {
			return false
		}
		for _, author := range authors {
			v, ok := author.(string)
			if !ok || len(v) > 256 {
				return false
			}
		}
	}
	for _, key := range []string{"website", "repository", "icon"} {
		if value, present := a[key]; present {
			v, ok := value.(string)
			if !ok || len(v) > 2048 {
				return false
			}
			u, e := url.Parse(v)
			if e != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
				return false
			}
		}
	}
	if v, present := a["license"]; present {
		value, ok := v.(string)
		if !ok || len(value) > 128 {
			return false
		}
	}
	return obj(a["distribution"]) != nil
}
