package migrate

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"
)

func readProjects(ctx context.Context, tx *sql.Tx) ([]object, error) {
	rows, err := tx.QueryContext(ctx, `SELECT project_id,title,has_custom_title,workspace_root,
 default_model_selection_json,default_thread_env_mode,auto_pull,favicon_path,project_icon_json,
 scripts_json,tracked_folders_json,pinned_at,archived_at,created_at,updated_at,deleted_at
 FROM projection_projects ORDER BY created_at,project_id`)
	if err != nil {
		return nil, errors.New("cannot read projection_projects (current Node schema is required)")
	}
	defer rows.Close()
	keys := []string{"id", "title", "hasCustomTitle", "workspaceRoot", "defaultModelSelection", "defaultThreadEnvMode", "autoPull", "faviconPath", "projectIcon", "scripts", "trackedFolders", "pinnedAt", "archivedAt", "createdAt", "updatedAt", "deletedAt"}
	out := []object{}
	for rows.Next() {
		values := make([]any, len(keys))
		ptrs := make([]any, len(keys))
		for i := range values {
			ptrs[i] = &values[i]
		}
		if err = rows.Scan(ptrs...); err != nil {
			return nil, errors.New("invalid projection_projects row")
		}
		p := object{"repositoryIdentity": nil}
		for i, k := range keys {
			if b, ok := values[i].([]byte); ok {
				values[i] = string(b)
			}
			p[k] = values[i]
		}
		for _, k := range []string{"hasCustomTitle", "autoPull"} {
			v, ok := p[k].(int64)
			if !ok || (v != 0 && v != 1) {
				return nil, errors.New("invalid project boolean")
			}
			p[k] = v == 1
		}
		for _, k := range []string{"defaultModelSelection", "projectIcon", "scripts", "trackedFolders"} {
			if p[k] == nil {
				if k == "scripts" || k == "trackedFolders" {
					return nil, errors.New("missing project collection")
				}
				continue
			}
			var decoded any
			if err = json.Unmarshal([]byte(text(p[k])), &decoded); err != nil {
				return nil, fmt.Errorf("invalid project JSON field: %s", k)
			}
			if k == "scripts" || k == "trackedFolders" {
				if _, ok := decoded.([]any); !ok {
					return nil, fmt.Errorf("invalid project collection: %s", k)
				}
			}
			p[k] = decoded
		}
		if p["defaultModelSelection"] != nil {
			if err := normalizeSelection(p["defaultModelSelection"]); err != nil {
				return nil, errors.New("invalid project model selection")
			}
		}
		if text(p["id"]) == "" {
			return nil, errors.New("missing project identity")
		}
		for _, k := range []string{"createdAt", "updatedAt", "pinnedAt", "archivedAt", "deletedAt"} {
			if p[k] != nil {
				if _, e := time.Parse(time.RFC3339Nano, text(p[k])); e != nil {
					return nil, fmt.Errorf("invalid project date field: %s", k)
				}
			}
		}
		out = append(out, p)
	}
	if rows.Err() != nil {
		return nil, errors.New("cannot finish reading projects")
	}
	return out, nil
}

func assemble(all map[string][]sourceRow, bindings []object) (map[string]object, []sourceRow, error) {
	projections := map[string]object{}
	for _, row := range all["thread"] {
		p := object{"thread": row.payload, "updatedAt": row.payload["updatedAt"], "visibleTurnItems": []object{}}
		for _, spec := range tables {
			if spec.field != "thread" {
				p[spec.field] = []object{}
			}
		}
		projections[row.id] = p
	}
	sessions := map[string][]string{}
	for _, binding := range bindings {
		tid := text(binding["thread"])
		sid := text(binding["session"])
		if projections[tid] == nil {
			return nil, nil, errors.New("provider session binding references missing thread")
		}
		sessions[sid] = append(sessions[sid], tid)
	}
	nodeThreads := map[string]string{}
	subagentThreads := map[string][]string{}
	for _, row := range all["nodes"] {
		nodeThreads[row.id] = text(row.columns["thread_id"])
	}
	for _, row := range all["subagents"] {
		if id := text(row.columns["provider_thread_id"]); id != "" {
			subagentThreads[id] = append(subagentThreads[id], text(row.columns["thread_id"]))
		}
	}
	extras := []sourceRow{}
	foundSessions := map[string]bool{}
	for _, spec := range tables {
		if spec.field == "thread" {
			continue
		}
		for _, row := range all[spec.field] {
			tids := []string{}
			switch spec.field {
			case "providerSessions":
				tids = sessions[row.id]
				foundSessions[row.id] = true
			case "providerThreads":
				tids = append(tids, text(row.columns["thread_id"]), nodeThreads[text(row.columns["owner_node_id"])])
				tids = append(tids, subagentThreads[row.id]...)
			case "contextTransfers":
				tids = append(tids, text(row.columns["source_thread_id"]), text(row.columns["target_thread_id"]))
			default:
				tids = append(tids, text(row.columns["thread_id"]))
			}
			used := map[string]bool{}
			for _, tid := range tids {
				if tid == "" || used[tid] {
					continue
				}
				used[tid] = true
				p := projections[tid]
				if p == nil {
					return nil, nil, fmt.Errorf("source table references missing thread: %s", prefix+spec.suffix)
				}
				p[spec.field] = append(objs(p[spec.field]), clone(row.payload))
			}
			if len(used) == 0 {
				if spec.field != "providerSessions" && spec.field != "providerThreads" {
					return nil, nil, fmt.Errorf("source row has no thread: %s", prefix+spec.suffix)
				}
				extras = append(extras, row)
			} else if spec.field == "providerThreads" && len(values(row.payload["pendingBackgroundTasks"])) > 0 {
				retained := row
				retained.spec.suffix = "retired_provider_work"
				extras = append(extras, retained)
			}
		}
	}
	for id := range sessions {
		if !foundSessions[id] {
			return nil, nil, errors.New("provider session binding references missing session")
		}
	}
	for _, p := range projections {
		sortMessages(p)
	}
	return projections, extras, nil
}

func sortMessages(p object) {
	ordinals := map[string]float64{}
	for _, item := range objs(p["turnItems"]) {
		if item["type"] != "user_message" && item["type"] != "assistant_message" {
			continue
		}
		id := text(item["messageId"])
		n := number(item["ordinal"])
		old, exists := ordinals[id]
		if !exists || n < old {
			ordinals[id] = n
		}
	}
	ordinal := func(id string) float64 {
		if n, ok := ordinals[id]; ok {
			return n
		}
		return 9007199254740991
	}
	messages := objs(p["messages"])
	sort.SliceStable(messages, func(i, j int) bool {
		a, b := messages[i], messages[j]
		ao, bo := ordinal(text(a["id"])), ordinal(text(b["id"]))
		if ao != bo {
			return ao < bo
		}
		at, _ := time.Parse(time.RFC3339Nano, text(a["createdAt"]))
		bt, _ := time.Parse(time.RFC3339Nano, text(b["createdAt"]))
		if !at.Equal(bt) {
			return at.Before(bt)
		}
		return text(a["id"]) < text(b["id"])
	})
}

func recoverProjection(p object, now string, counts map[string]int64) {
	thread := obj(p["thread"])
	if recovery := obj(thread["limitRecovery"]); recovery != nil {
		recovery["autoResume"] = false
	}
	if thread["titleRegeneration"] != nil {
		thread["titleRegeneration"] = nil
	}
	for _, r := range objs(p["runs"]) {
		status := text(r["status"])
		switch status {
		case "queued":
			r["status"] = "cancelled"
			r["completedAt"] = now
			counts["cancelledQueuedRuns"]++
		case "preparing", "starting", "running", "waiting":
			r["status"] = "interrupted"
			r["completedAt"] = now
			counts["interruptedRuns"]++
		}
	}
	for _, field := range []string{"attempts", "nodes", "subagents", "providerTurns", "turnItems"} {
		for _, r := range objs(p[field]) {
			switch text(r["status"]) {
			case "pending", "starting", "running", "waiting":
				r["status"] = "interrupted"
				r["completedAt"] = now
				if _, ok := r["updatedAt"]; ok {
					r["updatedAt"] = now
				}
				counts["interruptedRecords"]++
			}
			if field == "turnItems" {
				if r["streaming"] == true {
					r["streaming"] = false
				}
				for _, key := range []string{"secretStatus", "linkStatus"} {
					if r[key] == "pending" {
						r[key] = "cancelled"
					}
				}
			}
		}
	}
	for _, s := range objs(p["providerSessions"]) {
		if s["status"] != "error" && s["status"] != "stopped" {
			s["status"] = "stopped"
			s["updatedAt"] = now
			counts["stoppedProviderSessionAppearances"]++
		}
		delete(s, "startupPhase")
		delete(s, "startupPhaseThreadId")
	}
	for _, t := range objs(p["providerThreads"]) {
		if t["status"] == "active" || t["status"] == "idle" {
			t["status"] = "not_loaded"
			t["updatedAt"] = now
		}
		t["providerSessionId"] = nil
		if tasks := values(t["pendingBackgroundTasks"]); len(tasks) > 0 {
			counts["retiredBackgroundTaskAppearances"] += int64(len(tasks))
			t["pendingBackgroundTasks"] = []any{}
		}
	}
	for _, h := range objs(p["contextHandoffs"]) {
		if h["status"] == "pending" {
			h["status"] = "failed"
			h["updatedAt"] = now
		}
	}
	for _, tr := range objs(p["contextTransfers"]) {
		if tr["status"] == "pending" {
			tr["status"] = "failed"
			tr["error"] = "Provider process ended before offline migration."
			tr["updatedAt"] = now
		}
	}
	for _, r := range objs(p["runtimeRequests"]) {
		if r["status"] == "pending" {
			r["status"] = "cancelled"
			r["resolvedAt"] = now
			r["responseCapability"] = object{"type": "not_resumable", "reason": "Provider process ended before offline migration."}
			counts["cancelledRuntimeRequests"]++
		}
	}
	for _, m := range objs(p["messages"]) {
		if m["streaming"] == true {
			m["streaming"] = false
			m["updatedAt"] = now
		}
	}
}
