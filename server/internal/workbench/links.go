package workbench

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"t3lite.local/server/internal/store"
)

func issueKey(v Object) string {
	return text(v["tracker"]) + "\x00" + strings.ToLower(strings.TrimSpace(text(v["host"]))) + "\x00" + strings.ToLower(strings.TrimSpace(text(v["scope"]))) + "\x00" + strings.TrimSpace(text(v["key"]))
}
func number(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	}
	return 0
}
func pullKey(v Object) string {
	host := strings.ToLower(strings.TrimSpace(text(v["host"])))
	repo := strings.ToLower(strings.Trim(strings.TrimSpace(text(v["repository"])), "/"))
	repo = strings.TrimSuffix(repo, ".git")
	if authority := text(v["authority"]); authority != "" {
		host = strings.ToLower(strings.TrimSpace(authority))
	} else if u, err := url.Parse(text(v["url"])); err == nil && u.Host != "" {
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		for i, part := range parts {
			if (part == "pull" || part == "pulls" || part == "merge_requests" || part == "pullrequest") && i+1 < len(parts) {
				n, _ := strconv.Atoi(parts[i+1])
				path := strings.TrimSuffix(strings.Join(parts[:i], "/"), "/-")
				if n == number(v["number"]) && strings.EqualFold(path, repo) {
					host = strings.ToLower(u.Host)
				}
				break
			}
		}
	}
	return fmt.Sprintf("%s/%s#%d", host, repo, number(v["number"]))
}
func (s *Service) linkedThreads(ctx context.Context, method string, input Object) (Object, error) {
	issue := method == "issues.linkedThreads"
	key := issueKey(input)
	if !issue {
		reference := clone(input)
		if text(reference["host"]) == "" {
			project, err := s.getProject(ctx, text(input["projectId"]))
			if err == nil {
				identity := obj(project["repositoryIdentity"])
				canonicalKey := text(identity["canonicalKey"])
				host, path, ok := strings.Cut(canonicalKey, "/")
				if ok {
					reference["host"] = host
					if !strings.Contains(text(reference["repository"]), "/") {
						if strings.EqualFold(text(reference["repository"]), text(identity["name"])) || strings.EqualFold(text(reference["repository"]), text(identity["displayName"])) {
							reference["repository"] = path
						} else {
							return Object{"threads": []any{}}, nil
						}
					}
				}
			}
		}
		if text(reference["host"]) == "" {
			return Object{"threads": []any{}}, nil
		}
		key = pullKey(reference)
	}
	type match struct {
		thread  Object
		updated string
	}
	matches := []match{}
	err := s.cfg.Engine.Store.View(ctx, func(tx *store.Tx) error {
		rows, err := tx.ListThreadHeaders()
		if err != nil {
			return err
		}
		for _, p := range rows {
			t := obj(p["thread"])
			if t["deletedAt"] != nil || obj(t["lineage"])["sideChat"] == true {
				continue
			}
			links := arr(t["pullRequests"])
			if issue {
				links = arr(t["issues"])
			}
			for _, v := range links {
				link := obj(v)
				if !issue && (link["source"] == "stack-dismissed" || link["source"] == nil) {
					continue
				}
				other := issueKey(link)
				if !issue {
					other = pullKey(link)
				}
				if other != key {
					continue
				}
				matches = append(matches, match{Object{"id": t["id"], "projectId": t["projectId"], "title": t["title"], "archivedAt": t["archivedAt"], "settled": t["settledAt"] != nil || t["settledOverride"] == "settled"}, text(t["updatedAt"])})
			}
		}
		return nil
	})
	if err != nil {
		tag := "PullRequestOperationError"
		if issue {
			tag = "IssueOperationError"
		}
		return nil, typed(tag, Object{"operation": "linkedThreads", "detail": "Could not load linked threads."}, err)
	}
	sort.SliceStable(matches, func(i, j int) bool {
		if matches[i].updated != matches[j].updated {
			return matches[i].updated > matches[j].updated
		}
		return text(matches[i].thread["id"]) < text(matches[j].thread["id"])
	})
	threads := []any{}
	for _, m := range matches {
		threads = append(threads, m.thread)
	}
	return Object{"threads": threads}, nil
}
