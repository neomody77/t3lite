package orchestration

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"t3lite.local/server/internal/store"
)

type Object = map[string]any

func Now() string { return time.Now().UTC().Format(time.RFC3339Nano) }
func ID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}
func Text(v any) string { s, _ := v.(string); return s }
func Obj(v any) Object {
	x, _ := v.(map[string]any)
	if x == nil {
		return Object{}
	}
	return x
}
func Arr(v any) []any {
	x, _ := v.([]any)
	if x == nil {
		return []any{}
	}
	return x
}
func integer(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(x)
	}
	return 0
}
func copyFields(dst, src Object, keys ...string) {
	for _, key := range keys {
		if v, ok := src[key]; ok {
			dst[key] = v
		}
	}
}
func upsert(p Object, key string, v Object) {
	a := Arr(p[key])
	for i, x := range a {
		if Obj(x)["id"] == v["id"] {
			a[i] = v
			p[key] = a
			return
		}
	}
	p[key] = append(a, v)
}
func find(p Object, key, id string) Object {
	for _, v := range Arr(p[key]) {
		o := Obj(v)
		if Text(o["id"]) == id {
			return o
		}
	}
	return nil
}

var projectionKeys = []string{"runs", "attempts", "nodes", "subagents", "providerSessions", "providerThreads", "providerTurns", "runtimeRequests", "messages", "plans", "turnItems", "checkpointScopes", "checkpoints", "contextHandoffs", "contextTransfers", "visibleTurnItems"}

type NativeFork struct {
	SessionID, TurnID, NativePrompt string
}

type RunRequest struct {
	EffectID                                                                                        string `json:"-"`
	OnSteerSubmitted                                                                                func() `json:"-"`
	Fork                                                                                            *NativeFork
	FreshContext                                                                                    bool
	Context                                                                                         any
	RunID, ThreadID, Cwd, Prompt, ProviderInstanceID, Model, RuntimeMode, InteractionMode, ResumeID string
	MCPToken                                                                                        string `json:"-"`
	Options                                                                                         map[string]any
	Instance                                                                                        Object
	Attachments                                                                                     []any
}
type RunEvent struct {
	Seq  int64
	Type string
	Data Object
}
type Runner func(context.Context, RunRequest, func(RunEvent) error) error

var ErrDetachedForUpgrade = errors.New("provider runner detached for upgrade")

type Engine struct {
	StopSubagent             func(context.Context, string, string) error
	OnThreadRetired          func(string)
	AttachmentPath           func(string) (string, error)
	ClaimAttachment          func(threadID, id string) (string, func() error, error)
	ReleaseGuestAttachments  func([]string)
	attempts                 map[string]*liveAttempt
	Steer                    func(context.Context, RunRequest) error
	ShouldRotateSession      func(providerInstanceID, resumeID string) (bool, string)
	steering                 sync.Map
	steerReady               chan struct{}
	scanBarrier              chan chan struct{}
	OnThreadSettled          func(threadID string)
	Store                    *store.Store
	Runner                   Runner
	RunnerBatch              func(context.Context, RunRequest, func([]RunEvent) error) error
	DetachedRuns             bool
	ObserveControl           func(context.Context, string, string, func()) error
	RespondEffect            func(context.Context, string, string, string, map[string]any) error
	AckControl               func(string, string)
	AckDone                  func(string)
	runningCtx               map[string]context.Context
	ReattachRunner           func(context.Context, RunRequest, int64, func(RunEvent) error) error
	ReattachRunnerBatch      func(context.Context, RunRequest, int64, func([]RunEvent) error) error
	ProbeRunner              func(string) bool
	DetachRunnersForUpgrade  func()
	ResumeRunnersFromUpgrade func()
	Responder                func(runID, requestID string, result map[string]any) error
	Settings                 func() Object
	mu                       sync.Mutex
	handoffDraining          bool
	engineCtx                context.Context
	running                  map[string]context.CancelFunc
	runningDone              map[string]chan struct{}
	runningRun               map[string]string
	wg                       sync.WaitGroup
	boundedCacheMu           sync.Mutex
	boundedCache             []boundedSnapshotCacheEntry
}

func threadShellRecord(p Object) Object {
	t := Obj(p["thread"])
	return Object{
		"deletedAt":  t["deletedAt"],
		"archivedAt": t["archivedAt"],
		"shell":      ShellThread(p),
	}
}

func (e *Engine) backfillThreadShells(ctx context.Context) {
	consecutiveErrors := 0
	for {
		if ctx.Err() != nil {
			return
		}
		var missing []string
		err := e.Store.View(ctx, func(tx *store.Tx) error {
			threadIDs, err := tx.ListIDs("thread")
			if err != nil {
				return err
			}
			shellIDs, err := tx.ListIDs("thread_shell")
			if err != nil {
				return err
			}
			have := make(map[string]struct{}, len(shellIDs))
			for _, id := range shellIDs {
				have[id] = struct{}{}
			}
			for _, id := range threadIDs {
				if _, ok := have[id]; !ok {
					missing = append(missing, id)
				}
			}
			return nil
		})
		if err != nil || len(missing) == 0 {
			return
		}
		if len(missing) > 10 {
			missing = missing[:10]
		}
		_, err = e.Store.Update(ctx, "", nil, func(tx *store.Tx) (any, error) {
			for _, id := range missing {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				p, gErr := tx.Get("thread", id)
				if errors.Is(gErr, store.ErrNotFound) {
					continue
				}
				if gErr != nil {
					return nil, gErr
				}
				if pErr := tx.Put("thread_shell", id, threadShellRecord(p)); pErr != nil {
					return nil, pErr
				}
			}
			return nil, nil
		})
		if err != nil {
			if ctx.Err() != nil || strings.Contains(err.Error(), "draining") {
				return
			}
			consecutiveErrors++
			if consecutiveErrors >= 3 {
				return
			}
		} else {
			consecutiveErrors = 0
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// A cold detail subscription decodes the entire stored projection, not just its first page.
const maxPrefetchProjectionBytes = 1 << 20

func New(s *store.Store) *Engine {
	s.SetThreadShellWriter(func(tx *store.Tx, id string, value any, size int) error {
		if p, ok := value.(Object); ok {
			record := threadShellRecord(p)
			Obj(record["shell"])["allowDetailPrefetch"] = size <= maxPrefetchProjectionBytes
			return tx.Put("thread_shell", id, record)
		}
		return nil
	})
	return &Engine{Store: s, steerReady: make(chan struct{}, 1), attempts: map[string]*liveAttempt{}, running: map[string]context.CancelFunc{}, runningCtx: map[string]context.Context{}, runningDone: map[string]chan struct{}{}, runningRun: map[string]string{}, Settings: func() Object { return Object{} }}
}
func (e *Engine) GetThread(ctx context.Context, id string) (Object, error) {
	var out Object
	err := e.Store.View(ctx, func(tx *store.Tx) error {
		p, err := tx.Get("thread", id)
		if err != nil {
			return err
		}
		out = Object{"snapshotSequence": tx.Sequence(), "projection": store.NormalizeThreadProjection(p)}
		return nil
	})
	return out, err
}
func (e *Engine) Projects(ctx context.Context) (Object, error) {
	var out Object
	err := e.Store.View(ctx, func(tx *store.Tx) error {
		p, err := tx.List("project")
		if err != nil {
			return err
		}
		active := []Object{}
		for _, v := range p {
			if v["deletedAt"] == nil {
				active = append(active, v)
			}
		}
		out = Object{"projects": active, "updatedAt": Now()}
		return nil
	})
	return out, err
}
func (e *Engine) Shell(ctx context.Context) (Object, error) {
	return e.shell(ctx, nil, 0)
}

// ShellWithResume decides replay eligibility and reads any replacement snapshot
// under one transaction, so the decision and snapshotSequence share the same head.
func (e *Engine) ShellWithResume(ctx context.Context, after int64, maxEvents int) (Object, error) {
	return e.shell(ctx, &after, maxEvents)
}

func (e *Engine) shell(ctx context.Context, after *int64, maxEvents int) (Object, error) {
	var out Object
	err := e.Store.View(ctx, func(tx *store.Tx) error {
		if after != nil {
			resumable, err := tx.CanReplay(*after, maxEvents)
			if err != nil {
				return err
			}
			if resumable {
				out = Object{"resumable": true}
				return nil
			}
		}
		ids, err := tx.ListIDs("thread")
		if err != nil {
			return err
		}
		shells, err := tx.ListMap("thread_shell")
		if err != nil {
			return err
		}
		projects, err := tx.List("project")
		if err != nil {
			return err
		}
		active, archived := []Object{}, []Object{}
		for _, id := range ids {
			if rec, ok := shells[id]; ok {
				if rec["deletedAt"] != nil {
					continue
				}
				row := Obj(rec["shell"])
				if rec["archivedAt"] == nil {
					active = append(active, row)
				} else {
					archived = append(archived, row)
				}
				continue
			}
			p, err := tx.Get("thread", id)
			if err != nil {
				if errors.Is(err, store.ErrNotFound) {
					continue
				}
				return err
			}
			t := Obj(p["thread"])
			if t["deletedAt"] != nil {
				continue
			}
			if t["archivedAt"] == nil {
				active = append(active, ShellThread(p))
			} else {
				archived = append(archived, ShellThread(p))
			}
		}
		sortShell := func(rows []Object) {
			sort.Slice(rows, func(i, j int) bool {
				ti, tj := Text(rows[i]["updatedAt"]), Text(rows[j]["updatedAt"])
				if ti != tj {
					return ti > tj
				}
				return Text(rows[i]["id"]) < Text(rows[j]["id"])
			})
		}
		sortShell(active)
		sortShell(archived)
		pp := []Object{}
		for _, p := range projects {
			if p["deletedAt"] == nil {
				pp = append(pp, p)
			}
		}
		out = Object{"schemaVersion": 2, "snapshotSequence": tx.Sequence(), "threads": active, "archivedThreads": archived, "projects": pp, "projectIdentities": ""}
		return nil
	})
	return out, err
}
func (e *Engine) ThreadShell(ctx context.Context, id string) (Object, error) {
	var out Object
	err := e.Store.View(ctx, func(tx *store.Tx) error {
		rec, err := tx.Get("thread_shell", id)
		if err == nil {
			row := shallowCloneObject(Obj(rec["shell"]))
			if _, ok := rec["deletedAt"]; ok {
				row["deletedAt"] = rec["deletedAt"]
			}
			if _, ok := rec["archivedAt"]; ok {
				row["archivedAt"] = rec["archivedAt"]
			}
			out = row
			return nil
		}
		if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		p, err := tx.Get("thread", id)
		if err != nil {
			return err
		}
		out = ShellThread(store.NormalizeThreadProjection(p))
		return nil
	})
	return out, err
}

func (e *Engine) ThreadExists(ctx context.Context, id string) (bool, error) {
	var exists bool
	err := e.Store.View(ctx, func(tx *store.Tx) error {
		var err error
		exists, err = tx.Has("thread", id)
		return err
	})
	return exists, err
}

func (e *Engine) ThreadTitles(ctx context.Context, ids []any) (Object, error) {
	out := Object{}
	err := e.Store.View(ctx, func(tx *store.Tx) error {
		for _, rawID := range ids {
			id := Text(rawID)
			if id == "" {
				continue
			}
			rec, err := tx.Get("thread_shell", id)
			if err == nil {
				out[id] = Obj(rec["shell"])["title"]
				continue
			}
			if !errors.Is(err, store.ErrNotFound) {
				return err
			}
			p, err := tx.Get("thread", id)
			if err != nil {
				if errors.Is(err, store.ErrNotFound) {
					continue
				}
				return err
			}
			out[id] = Obj(p["thread"])["title"]
		}
		return nil
	})
	return out, err
}

func ShellThread(p Object) Object {
	t := Obj(p["thread"])
	s := Object{}
	for k, v := range t {
		s[k] = v
	}
	for _, k := range []string{"latestRunId", "activeRunId", "latestRunRequestedAt", "latestRunStartedAt", "latestRunCompletedAt", "activityRunStartedAt", "activityRunStatus", "pendingRuntimeRequest", "latestVisibleMessage", "latestUserMessageAt", "latestUserAuthoredMessageAt", "lastError", "lastErrorClass", "lastErrorCode", "usageLimitResetAt"} {
		s[k] = nil
	}
	s["status"] = "idle"
	s["latestRunStopRequested"] = false
	s["latestRunBackgroundWake"] = false
	s["blockedOnThreadWait"] = false
	s["hasActionableProposedPlan"] = hasActionableProposedPlan(p)
	s["pendingBackgroundTasks"] = []any{}
	s["providerInstanceHistory"] = []any{}
	pending := 0
	for _, message := range Arr(Obj(t["guestShare"])["messages"]) {
		if Obj(message)["status"] == "pending" {
			pending++
		}
	}
	s["pendingGuestMessageCount"] = pending
	s["goal"] = nil
	var latest, active, activity Object
	var lastEnd int64
	for _, v := range Arr(p["runs"]) {
		r := Obj(v)
		status := Text(r["status"])
		if status == "queued" && r["queueHeld"] == true {
			continue
		}
		if status != "queued" {
			end := parseTime(r["completedAt"]).UnixMilli()
			if r["completedAt"] == nil {
				end = 1<<63 - 1
			}
			if status == "cancelled" && r["startedAt"] == nil && lastEnd >= end {
				continue
			}
			if end > lastEnd {
				lastEnd = end
			}
			if isLive(status) {
				if activity == nil || integer(r["ordinal"]) > integer(activity["ordinal"]) {
					activity = r
				}
				if (status != "waiting" || waitingForInput(p, r)) && (active == nil || integer(r["ordinal"]) > integer(active["ordinal"])) {
					active = r
				}
			}
		}
		if latest == nil || integer(r["ordinal"]) > integer(latest["ordinal"]) {
			latest = r
		}
	}
	if latest != nil && latest["startedAt"] == nil && activity == nil {
		if executed := coreLatestExecuted(p, ""); executed != nil && executed["status"] == "failed" && coreUsageHolds(p, Text(executed["providerInstanceId"])) {
			latest = executed
		}
	}
	if latest != nil {
		s["latestRunId"], s["status"] = latest["id"], latest["status"]
		s["latestRunRequestedAt"], s["latestRunStartedAt"], s["latestRunCompletedAt"] = latest["requestedAt"], latest["startedAt"], latest["completedAt"]
		if parseTime(latest["completedAt"]).After(parseTime(s["updatedAt"])) {
			s["updatedAt"] = latest["completedAt"]
		}
	}
	s["activeRunId"] = active["id"]
	s["activityRunStatus"], s["activityRunStartedAt"] = activity["status"], activity["startedAt"]
	s["pendingBackgroundTasks"] = deriveShellPendingBackgroundTasks(p, latest)
	for _, value := range Arr(p["runtimeRequests"]) {
		request := Obj(value)
		if request["status"] == "pending" {
			s["pendingRuntimeRequest"] = Object{"id": request["id"], "kind": request["kind"], "createdAt": request["createdAt"]}
			break
		}
	}
	messages := Arr(p["messages"])
	for _, m := range messages {
		o := Obj(m)
		if o["role"] == "user" {
			s["latestUserMessageAt"] = o["createdAt"]
			if o["createdBy"] == "user" {
				s["latestUserAuthoredMessageAt"] = o["createdAt"]
			}
		}
	}
	for i := len(messages) - 1; i >= 0; i-- {
		m := Obj(messages[i])
		if m["role"] != "user" && m["role"] != "assistant" {
			continue
		}
		s["latestVisibleMessage"] = Object{"id": m["id"], "role": m["role"], "text": m["text"], "createdAt": m["createdAt"], "updatedAt": m["updatedAt"]}
		break
	}
	for _, v := range Arr(p["turnItems"]) {
		o := Obj(v)
		if o["type"] == "error" && o["runId"] == s["latestRunId"] && s["status"] == "failed" {
			s["lastError"] = o["message"]
			if failure := Obj(o["failure"]); len(failure) > 0 {
				s["lastErrorClass"] = failure["class"]
				if failure["class"] == "usage_limit" {
					s["usageLimitResetAt"] = failure["resetAt"]
				}
			}
		}
	}
	s["itemCount"] = len(Arr(p["turnItems"]))
	s["visibleItemCount"] = len(Arr(p["visibleTurnItems"]))
	return s
}
func deriveShellPendingBackgroundTasks(p Object, latest Object) []any {
	runs := Arr(p["runs"])
	rolledBackRunIDs := map[string]bool{}
	for _, v := range runs {
		status := Text(Obj(v)["status"])
		if status == "preparing" || status == "starting" || status == "running" {
			return []any{}
		}
		if status == "rolled_back" {
			if rid := Text(Obj(v)["id"]); rid != "" {
				rolledBackRunIDs[rid] = true
			}
		}
	}
	if latest == nil {
		return []any{}
	}
	switch Text(latest["status"]) {
	case "cancelled", "completed", "failed", "interrupted", "waiting":
	default:
		return []any{}
	}

	seenTaskIDs := map[string]bool{}
	tasks := []any{}
	activePT := Text(Obj(p["thread"])["activeProviderThreadId"])
	for _, v := range Arr(p["providerThreads"]) {
		pt := Obj(v)
		if activePT != "" && Text(pt["id"]) != activePT {
			continue
		}
		for _, raw := range Arr(pt["pendingBackgroundTasks"]) {
			task := Obj(raw)
			if task == nil {
				continue
			}
			taskID := Text(task["taskId"])
			if taskID == "" || seenTaskIDs[taskID] {
				continue
			}
			seenTaskIDs[taskID] = true
			clone := shallowCloneObject(task)
			if rawDesc, ok := clone["description"]; ok {
				if desc := strings.TrimSpace(Text(rawDesc)); desc == "" {
					delete(clone, "description")
				} else {
					clone["description"] = desc
				}
			}
			if Text(clone["kind"]) == "subagent" {
				if pi := Text(pt["providerInstanceId"]); pi != "" {
					clone["providerInstanceId"] = pi
				}
			}
			tasks = append(tasks, clone)
		}
	}

	for _, v := range Arr(p["turnItems"]) {
		item := Obj(v)
		kind := Text(item["type"])
		if kind != "command_execution" && kind != "dynamic_tool" && kind != "subagent" {
			continue
		}
		switch Text(item["status"]) {
		case "pending", "running", "waiting":
		default:
			continue
		}
		if kind == "dynamic_tool" && Obj(item["input"])["persistent"] == true {
			continue
		}
		if rid := Text(item["runId"]); rid != "" && rolledBackRunIDs[rid] {
			continue
		}
		taskID := Text(Obj(item["nativeItemRef"])["nativeId"])
		if taskID == "" {
			taskID = Text(item["id"])
		}
		if taskID == "" || seenTaskIDs[taskID] {
			continue
		}
		seenTaskIDs[taskID] = true

		desc := strings.TrimSpace(Text(item["title"]))
		if desc == "" {
			switch kind {
			case "command_execution":
				if cmd, ok := item["input"].(string); ok {
					desc = strings.TrimSpace(cmd)
				}
			case "dynamic_tool":
				desc = strings.TrimSpace(Text(item["toolName"]))
			case "subagent":
				desc = strings.TrimSpace(Text(item["prompt"]))
			}
		}
		entry := Object{"taskId": taskID}
		if desc != "" {
			entry["description"] = desc
		}
		switch kind {
		case "subagent":
			entry["kind"] = "subagent"
			if pi := Text(item["providerInstanceId"]); pi != "" {
				entry["providerInstanceId"] = pi
			}
			if cid := Text(item["childThreadId"]); cid != "" {
				entry["childThreadId"] = cid
			}
		case "command_execution":
			if item["monitor"] == true {
				entry["kind"] = "monitor"
			} else {
				entry["kind"] = "command"
			}
		default:
			entry["kind"] = "background_task"
		}
		tasks = append(tasks, entry)
	}

	seenChildThreads := map[string]bool{}
	deduped := make([]any, 0, len(tasks))
	for _, raw := range tasks {
		task := Obj(raw)
		if Text(task["kind"]) == "subagent" {
			if cid := Text(task["childThreadId"]); cid != "" {
				if seenChildThreads[cid] {
					continue
				}
				seenChildThreads[cid] = true
			}
		}
		deduped = append(deduped, task)
	}
	return deduped
}

func isLive(status string) bool {
	switch status {
	case "queued", "preparing", "starting", "running", "waiting":
		return true
	}
	return false
}
func emit(tx *store.Tx, threadID, eventType string, payload Object) error {
	_, err := tx.Emit(threadID, "domain", Object{"id": ID(), "threadId": threadID, "occurredAt": Now(), "type": eventType, "payload": payload})
	return err
}
func persist(tx *store.Tx, p Object) error {
	p["updatedAt"] = Now()
	return tx.Put("thread", Text(Obj(p["thread"])["id"]), p)
}

func (e *Engine) MutateProject(ctx context.Context, cmd Object) (any, error) {
	id := Text(cmd["projectId"])
	if id == "" || Text(cmd["commandId"]) == "" {
		return nil, errors.New("projectId and commandId are required")
	}
	var retired retiredThreads
	deleting := Text(cmd["type"]) == "project.delete"
	if deleting {
		// Match thread.delete's lock order through commit and runner cancellation.
		e.mu.Lock()
	}
	result, err := e.Store.Update(ctx, Text(cmd["commandId"]), cmd, func(tx *store.Tx) (any, error) {
		p, err := tx.Get("project", id)
		switch Text(cmd["type"]) {
		case "project.create":
			if err == nil {
				return nil, errors.New("project already exists")
			}
			if !errors.Is(err, store.ErrNotFound) {
				return nil, err
			}
			if strings.TrimSpace(Text(cmd["title"])) == "" {
				return nil, errors.New("project title is required")
			}
			// Receipt replay must not touch a moved or removed workspace.
			root := Text(cmd["workspaceRoot"])
			if root == "~" || strings.HasPrefix(root, "~/") {
				if home, err := os.UserHomeDir(); err == nil && home != "" {
					if root == "~" {
						root = home
					} else {
						root = filepath.Join(home, strings.TrimPrefix(root, "~/"))
					}
				}
			}
			if !filepath.IsAbs(root) {
				return nil, errors.New("workspaceRoot must be absolute")
			}
			info, err := os.Stat(root)
			if errors.Is(err, os.ErrNotExist) && cmd["createWorkspaceRootIfMissing"] == true {
				if err := os.MkdirAll(root, 0755); err != nil {
					return nil, err
				}
				info, err = os.Stat(root)
			}
			if err != nil {
				return nil, err
			}
			if !info.IsDir() {
				return nil, errors.New("workspaceRoot is not a directory")
			}
			p = Object{"id": id, "title": cmd["title"], "workspaceRoot": root, "defaultModelSelection": nil, "scripts": []any{}, "createdAt": Now(), "updatedAt": Now(), "deletedAt": nil}
			copyFields(p, cmd, "defaultModelSelection", "scripts", "trackedFolders")
		case "project.update":
			if err != nil {
				return nil, err
			}
			if err := applyProjectUpdate(p, cmd); err != nil {
				return nil, err
			}
		case "project.delete":
			if err != nil {
				return nil, err
			}
			threads, err := tx.ListThreadHeaders()
			if err != nil {
				return nil, err
			}
			stamp := Now()
			// This includes archived threads and side chats. Transition each once,
			// without following links to threads outside the project.
			for _, header := range threads {
				thread := Obj(header["thread"])
				if thread["projectId"] != id || thread["deletedAt"] != nil {
					continue
				}
				if cmd["force"] != true {
					return nil, errors.New("project is not empty")
				}
				threadID := Text(thread["id"])
				projection, err := tx.Get("thread", threadID)
				if err != nil {
					return nil, err
				}
				childCommand := Text(cmd["commandId"]) + ":" + threadID
				if err := e.transitionThread(tx, projection, "thread.delete", stamp, childCommand, &retired); err != nil {
					return nil, err
				}
			}
			p["deletedAt"], p["updatedAt"] = stamp, stamp
		default:
			return nil, fmt.Errorf("unsupported project mutation %q", cmd["type"])
		}
		if err = tx.Put("project", id, p); err != nil {
			return nil, err
		}
		kind := "project.updated"
		body := Object{"kind": kind, "project": p}
		if p["deletedAt"] != nil {
			body = Object{"kind": "project.removed", "projectId": id}
		}
		seq, err := tx.Emit("", "shell", body)
		if err != nil {
			return nil, err
		}
		_ = seq
		return p, nil
	})
	if deleting {
		if err == nil {
			for _, threadID := range retired.ids {
				if cancel := e.running[threadID]; cancel != nil {
					cancel()
				}
			}
		}
		e.mu.Unlock()
	}
	if err == nil {
		if len(retired.attachments) > 0 && e.ReleaseGuestAttachments != nil {
			e.ReleaseGuestAttachments(retired.attachments)
		}
		if e.OnThreadRetired != nil {
			for _, threadID := range retired.ids {
				e.OnThreadRetired(threadID)
			}
		}
	}
	return result, err
}

func (e *Engine) Dispatch(ctx context.Context, cmd Object) (any, error) {
	return e.dispatch(ctx, cmd, nil)
}

type launchAttempt struct {
	reuse, replayed bool
}

// Keep the create receipt key and digest even when a retry now sees an existing thread.
func (e *Engine) LaunchThread(ctx context.Context, cmd Object, reuse bool) (any, error) {
	if cmd["type"] != "thread.create" {
		return nil, errors.New("launch requires thread.create")
	}
	attempt := &launchAttempt{reuse: reuse, replayed: true}
	result, err := e.dispatch(ctx, cmd, attempt)
	if err != nil {
		return nil, err
	}
	return Object{"sequence": Obj(result)["sequence"], "resumed": attempt.replayed}, nil
}

func (e *Engine) dispatch(ctx context.Context, cmd Object, launch *launchAttempt) (any, error) {
	commandID, threadID, kind := Text(cmd["commandId"]), Text(cmd["threadId"]), Text(cmd["type"])
	if isDelegatedCommand(kind) && threadID == "" {
		threadID = delegatedParentID(cmd)
	}
	crossThread := kind == "thread.fork" || kind == "thread.merge_back"
	if crossThread {
		threadID = Text(cmd["targetThreadId"])
		source := Text(cmd["sourceThreadId"])
		if source == "" || threadID == "" || source == threadID {
			return nil, coreCommandError(cmd, errors.New("distinct sourceThreadId and targetThreadId are required"))
		}
	}
	if commandID == "" || threadID == "" {
		return nil, coreCommandError(cmd, errors.New("commandId and threadId are required"))
	}
	locked := crossThread || isDelegatedCommand(kind) || isCoreCommand(kind)
	switch kind {
	case "thread.metadata.update", "thread.runtime-mode.set", "thread.archive", "thread.unarchive", "thread.delete", "thread.settle", "thread.stop", "subagent.stop", "queued-message.promote-to-steer", "run.interrupt", "queued-run.cancel", "queue.resume", "prepared-run.release":
		locked = true
	}
	if locked {
		e.mu.Lock()
	}
	var retired retiredThreads
	var rollbackClaims []func() error
	settled := false
	result, dispatchErr := e.Store.Update(ctx, commandID, cmd, func(tx *store.Tx) (any, error) {
		cmd, err := e.claimAttachments(cmd, &rollbackClaims)
		if err != nil {
			return nil, err
		}
		switch kind {
		case "thread.fork":
			return e.forkThread(tx, cmd)
		case "thread.merge_back":
			return e.mergeBack(tx, cmd)
		case "delegated_task.request", "delegated_task.wake-policy", "delegated_task.completion-delivery.acknowledge", "delegated_task.completion-delivery.dispose":
			return e.dispatchDelegatedCommand(tx, cmd)
		}
		baseOnly := false
		var p Object
		if canUseThreadBase(kind) {
			p, baseOnly, err = tx.GetThreadBase(threadID)
			if err == nil && baseOnly && needsFullThreadTurnItems(kind, p, cmd) {
				p, err = tx.Get("thread", threadID)
				baseOnly = false
			}
		} else {
			p, err = tx.Get("thread", threadID)
		}
		if kind == "thread.create" {
			existing := err == nil
			if launch != nil {
				launch.replayed = false
			}
			if existing && (launch == nil || !launch.reuse) {
				return nil, errors.New("thread already exists")
			}
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return nil, err
			}
			project, err := tx.Get("project", Text(cmd["projectId"]))
			if err != nil || project["deletedAt"] != nil {
				return nil, errors.New("project not found")
			}
			selection := Obj(cmd["modelSelection"])
			if Text(selection["instanceId"]) == "" || Text(selection["model"]) == "" {
				return nil, errors.New("modelSelection is required")
			}
			if Text(cmd["title"]) == "" {
				return nil, errors.New("thread title is required")
			}
			if existing {
				t := Obj(p["thread"])
				if t["projectId"] != cmd["projectId"] || t["archivedAt"] != nil || t["deletedAt"] != nil || len(Arr(p["messages"])) != 0 || len(Arr(p["runs"])) != 0 {
					return nil, errors.New("launch requires an empty active thread in the target project")
				}
				copyFields(t, cmd, "title", "titleRenamed", "modelSelection", "runtimeMode", "interactionMode", "branch", "worktreePath")
				t["providerInstanceId"] = selection["instanceId"]
				t["updatedAt"] = Now()
				if err = emit(tx, threadID, "thread.metadata-updated", t); err != nil {
					return nil, err
				}
			} else {
				t := Object{"id": threadID, "projectId": cmd["projectId"], "title": cmd["title"], "providerInstanceId": selection["instanceId"], "modelSelection": selection, "runtimeMode": "full-access", "interactionMode": "default", "branch": nil, "worktreePath": nil, "activeProviderThreadId": nil, "lineage": Object{"parentThreadId": nil, "relationshipToParent": nil, "rootThreadId": threadID}, "forkedFrom": nil, "createdAt": Now(), "updatedAt": Now(), "archivedAt": nil, "settledOverride": nil, "settledAt": nil, "lastVisitedAt": nil, "deletedAt": nil, "createdBy": "user", "creationSource": "web", "pullRequests": []any{}}
				copyFields(t, cmd, "runtimeMode", "interactionMode", "branch", "worktreePath", "createdBy", "creationSource", "titleRenamed")
				p = Object{"thread": t, "updatedAt": Now()}
				for _, key := range projectionKeys {
					p[key] = []any{}
				}
				if err = emit(tx, threadID, "thread.created", t); err != nil {
					return nil, err
				}
			}
			if initial, ok := cmd["initialMessage"]; ok {
				send := shallowCloneObject(Obj(initial))
				send["threadId"] = threadID
				send["dispatchMode"] = Object{"type": "start_immediately"}
				if err = e.enqueueMessage(tx, p, send); err != nil {
					return nil, err
				}
			}
			if err = persist(tx, p); err != nil {
				return nil, err
			}
			return Object{"sequence": tx.Sequence()}, nil
		}
		if err != nil {
			return nil, err
		}
		t := Obj(p["thread"])
		unchanged := Object{"sequence": tx.Sequence()}
		if t["deletedAt"] != nil {
			if kind == "thread.stop" || kind == "thread.delete" {
				return unchanged, nil
			}
			return nil, errors.New("thread deleted")
		}
		if t["archivedAt"] != nil {
			switch kind {
			case "thread.settle", "thread.unsettle", "thread.snooze", "thread.unsnooze", "thread.auto-settle.set", "thread.pin", "thread.unpin", "thread.pin.reorder", "thread.active.reorder", "message.dispatch":
				return nil, errors.New("thread is archived")
			}
		}
		bumpUpdatedAt := true
		eventType := ""
		switch kind {
		case "message.dispatch":
			err = e.enqueueMessageWithMode(tx, p, cmd, baseOnly)
		case "thread.archive", "thread.unarchive", "thread.delete":
			if kind == "thread.delete" && cmd["onlyIfUnused"] == true && (len(Arr(p["runs"])) > 0 || len(Arr(p["messages"])) > 0) {
				return unchanged, nil
			}
			if err = e.changeThreadLifecycle(tx, p, cmd, &retired); err != nil {
				return nil, err
			}
			return Object{"sequence": tx.Sequence()}, nil
		case "thread.settle":
			if expected, ok := cmd["expectedLatestRunId"]; ok {
				var latest Object
				for _, v := range Arr(p["runs"]) {
					r := Obj(v)
					if latest == nil || integer(r["ordinal"]) > integer(latest["ordinal"]) {
						latest = r
					}
				}
				if latest["id"] != expected {
					return nil, errors.New("the thread received another run before settlement")
				}
			}
			if t["settledOverride"] == "settled" && t["pinnedAt"] == nil && activeCoreRun(p) == nil && len(coreQueueOrder(p)) == 0 {
				return unchanged, nil
			}
			err = e.settleThread(tx, p, cmd, false)
		case "thread.unsettle":
			if t["settledOverride"] == "active" {
				return unchanged, nil
			}
			anchor, ok := cmd["restoreUnsettledAt"]
			if !ok {
				anchor = Now()
			} else if anchor != nil && parseTime(anchor).IsZero() {
				return nil, errors.New("invalid unsettle anchor")
			}
			t["settledOverride"], t["settledAt"], t["unsettledAt"] = "active", nil, anchor
			eventType = "thread.unsettled"
		case "thread.snooze":
			err = snoozeThread(p, cmd)
			eventType = "thread.snoozed"
		case "thread.unsnooze":
			if t["snoozedUntil"] == nil {
				return unchanged, nil
			}
			wakeThread(t, Now())
			eventType = "thread.unsnoozed"
		case "thread.pin":
			stamp := Now()
			if t["pinnedAt"] == nil {
				t["pinnedAt"] = stamp
				if key, ok := cmd["orderKey"]; ok {
					t["pinOrderKey"] = key
				}
			} else if t["snoozedUntil"] == nil && t["settledOverride"] != "settled" {
				return unchanged, nil
			}
			if t["settledOverride"] == "settled" {
				t["settledOverride"], t["settledAt"], t["unsettledAt"] = "active", nil, stamp
			}
			wakeThread(t, stamp)
			eventType = "thread.pinned"
		case "thread.unpin":
			if t["pinnedAt"] == nil {
				return unchanged, nil
			}
			t["pinnedAt"], t["pinOrderKey"] = nil, nil
			eventType = "thread.unpinned"
		case "thread.pin.reorder":
			if t["pinnedAt"] == nil {
				return nil, errors.New("thread is not pinned")
			}
			if t["pinOrderKey"] == cmd["orderKey"] {
				return unchanged, nil
			}
			t["pinOrderKey"] = cmd["orderKey"]
			eventType = "thread.pin-reordered"
		case "thread.active.reorder":
			if t["pinnedAt"] != nil || t["settledOverride"] == "settled" {
				return nil, errors.New("thread is not active")
			}
			t["activeOrderKey"] = cmd["orderKey"]
			eventType = "thread.active-reordered"
			bumpUpdatedAt = false
		case "thread.tag.set":
			out := []any{}
			found := false
			for _, tag := range Arr(t["tags"]) {
				if tag == cmd["tag"] {
					found = true
					continue
				}
				out = append(out, tag)
			}
			if found == (cmd["tagged"] == true) {
				return unchanged, nil
			}
			if !found {
				out = append(out, cmd["tag"])
			}
			t["tags"] = out
			bumpUpdatedAt = false
			eventType = "thread.tags-updated"
		case "thread.visit":
			visitedAtText := Text(cmd["visitedAt"])
			visitedAt, parseErr := time.Parse(time.RFC3339Nano, visitedAtText)
			if visitedAtText == "" || parseErr != nil {
				return nil, fmt.Errorf("invalid thread visit timestamp %q", visitedAtText)
			}
			currentVisitedAt := parseTime(t["lastVisitedAt"])
			movesForward := t["lastVisitedAt"] == nil || currentVisitedAt.IsZero() || visitedAt.After(currentVisitedAt)
			if !movesForward {
				return Object{"sequence": tx.Sequence()}, nil
			}
			t["lastVisitedAt"] = visitedAtText
			bumpUpdatedAt = false
			eventType = "thread.visited"
		case "thread.mark-unread":
			completed := parseTime(ShellThread(p)["latestRunCompletedAt"])
			if completed.IsZero() {
				return nil, errors.New("thread has no completed run to mark unread")
			}
			t["lastVisitedAt"] = completed.Add(-time.Millisecond).UTC().Format(time.RFC3339Nano)
			if until := t["snoozedUntil"]; until != nil && !parseTime(until).After(time.Now()) {
				wakeThread(t, until)
			}
			bumpUpdatedAt = false
			eventType = "thread.marked-unread"
		case "thread.metadata.update":
			if cmd["expectedEmpty"] == true && (len(Arr(p["runs"])) > 0 || len(Arr(p["messages"])) > 0) {
				return nil, errors.New("thread is no longer empty")
			}
			if v, ok := cmd["expectedWorktreePath"]; ok && v != t["worktreePath"] {
				return nil, errors.New("workspace changed")
			}
			if v, ok := cmd["expectedBranch"]; ok && v != t["branch"] {
				return nil, errors.New("branch changed")
			}
			if v, ok := cmd["worktreePath"]; ok && v != t["worktreePath"] {
				if err = e.releaseBindings(tx, p, cmd, true); err != nil {
					return nil, err
				}
			}
			if cmd["regenerateTitle"] == true {
				return nil, errors.New("automatic title generation is not available on this host")
			}
			if cmd["title"] != nil {
				t["titleRenamed"] = true
				t["titleRegeneration"] = nil
			}
			if err = updateRecovery(tx, p, cmd); err != nil {
				return nil, err
			}
			copyFields(t, cmd, "title", "branch", "worktreePath")
			if c := Obj(cmd["continuation"]); len(c) > 0 {
				if t["archivedAt"] != nil {
					return nil, errors.New("cannot resume archived thread")
				}
				err = e.enqueueMessage(tx, p, Object{"type": "message.dispatch", "commandId": commandID, "threadId": threadID, "messageId": c["messageId"], "text": c["text"], "attachments": []any{}, "dispatchMode": Object{"type": "queue_after_active"}, "createdBy": "agent", "creationSource": "mcp"})
			}
			eventType = "thread.metadata-updated"
		case "thread.runtime-mode.set":
			if t["runtimeMode"] == cmd["runtimeMode"] {
				return unchanged, nil
			}
			if err = e.releaseBindings(tx, p, cmd, false); err != nil {
				return nil, err
			}
			t["runtimeMode"] = cmd["runtimeMode"]
			eventType = "thread.runtime-mode-updated"
		case "thread.interaction-mode.set":
			t["interactionMode"] = cmd["interactionMode"]
			eventType = "thread.interaction-mode-updated"
		case "thread.auto-settle.set":
			if cmd["enabled"] == (t["autoSettleDisabledAt"] == nil) {
				return unchanged, nil
			}
			t["autoSettleDisabledAt"] = nil
			if cmd["enabled"] == false {
				t["autoSettleDisabledAt"] = Now()
			}
			eventType = "thread.auto-settle-set"
		case "runtime-request.respond":
			err = e.respondRequest(tx, p, cmd)
		case "thread.stop":
			err = e.stopThread(tx, p)
		case "queued-message.promote-to-steer":
			err = e.promoteSteer(tx, p, cmd)
		case "subagent.stop":
			err = e.queueChildStop(tx, p, cmd)
		case "run.interrupt":
			err = interruptRun(tx, p, cmd)
		case "queued-run.cancel":
			err = e.cancelQueued(tx, p, find(p, "runs", Text(cmd["runId"])))
		case "prepared-run.release", "queue.resume":
			err = releaseQueued(tx, p, cmd)
		case "prepared-run.progress", "prepared-run.fail", "prepared-run.retry":
			return nil, &CoreCommandError{CommandID: commandID, CommandType: kind, Message: "Worktree/setup preparation is not available in this retained core."}
		case "thread.auto-settle", "provider-session.detach", "queued-run.start", "queued-run.reorder", "queued-run.edit", "thread.user-input.dismiss", "provider.switch", "thread.model-selection.set":
			err = e.dispatchCoreCommand(tx, p, cmd)
		default:
			return nil, fmt.Errorf("unsupported orchestration command %q", kind)
		}
		if err != nil {
			return nil, err
		}
		if bumpUpdatedAt {
			t["updatedAt"] = Now()
		}
		if eventType != "" {
			if err = emit(tx, threadID, eventType, t); err != nil {
				return nil, err
			}
		}
		if bumpUpdatedAt {
			p["updatedAt"] = Now()
		}
		if baseOnly {
			if err = tx.PutThreadBase(threadID, p); err != nil {
				return nil, err
			}
		} else if err = tx.Put("thread", threadID, p); err != nil {
			return nil, err
		}
		settled = kind == "thread.settle" || kind == "thread.auto-settle"
		return Object{"sequence": tx.Sequence()}, nil
	})
	if locked {
		if dispatchErr == nil {
			for _, id := range retired.ids {
				if cancel := e.running[id]; cancel != nil {
					cancel()
				}
			}
		}
		e.mu.Unlock()
	}
	if dispatchErr != nil {
		for _, undo := range rollbackClaims {
			if err := undo(); err != nil {
				dispatchErr = errors.Join(dispatchErr, errors.New("could not release uncommitted attachment"))
			}
		}
	}
	if dispatchErr == nil {
		if len(retired.attachments) > 0 && e.ReleaseGuestAttachments != nil {
			e.ReleaseGuestAttachments(retired.attachments)
		}
		if e.OnThreadRetired != nil {
			for _, id := range retired.ids {
				e.OnThreadRetired(id)
			}
		}
	}
	if dispatchErr == nil && settled && e.OnThreadSettled != nil {
		e.OnThreadSettled(threadID)
	}
	return result, coreCommandError(cmd, dispatchErr)
}

func needsFullThreadTurnItems(kind string, p, cmd Object) bool {
	if kind == "message.dispatch" {
		if cmd["manualContinuationOfRunId"] != nil || cmd["usageLimitContinuationOfRunId"] != nil {
			return true
		}
		if sel, ok := cmd["modelSelection"]; ok && Text(Obj(sel)["instanceId"]) != Text(Obj(p["thread"])["providerInstanceId"]) {
			return true
		}
		return hasFailedCoreRun(p)
	}
	if kind == "thread.settle" || kind == "thread.auto-settle" {
		return hasFailedCoreRun(p)
	}
	if kind == "thread.metadata.update" && (cmd["limitRecovery"] != nil || cmd["continuation"] != nil) {
		return true
	}
	return false
}

func hasFailedCoreRun(p Object) bool {
	var latest Object
	latestOrd := -1
	for _, raw := range Arr(p["runs"]) {
		r := Obj(raw)
		if Text(r["status"]) == "queued" {
			continue
		}
		if ord := integer(r["ordinal"]); ord > latestOrd {
			latestOrd = ord
			latest = r
		}
	}
	return latest != nil && Text(latest["status"]) == "failed"
}

func canUseThreadBase(kind string) bool {
	switch kind {
	case "message.dispatch",
		"thread.settle", "thread.unsettle",
		"thread.snooze", "thread.unsnooze",
		"thread.pin", "thread.unpin",
		"thread.tag.set", "thread.visit", "thread.mark-unread",
		"thread.metadata.update", "thread.auto-settle.set", "thread.runtime-mode.set":
		return true
	}
	return false
}

func (e *Engine) enqueueMessage(tx *store.Tx, p, cmd Object) error {
	return e.enqueueMessageWithMode(tx, p, cmd, false)
}

func (e *Engine) enqueueMessageWithMode(tx *store.Tx, p, cmd Object, baseOnly bool) error {
	t := Obj(p["thread"])
	threadID := Text(t["id"])
	if Obj(cmd["context"])["guest"] != nil || cmd["guestMessageId"] != nil {
		return errors.New("guest messages require a pending guest submission")
	}
	messageID := Text(cmd["messageId"])
	if messageID == "" {
		return errors.New("messageId is required")
	}
	if Text(cmd["text"]) == "" && len(Arr(cmd["attachments"])) == 0 {
		return errors.New("message must have text or attachments")
	}
	if err := checkContinuation(p, cmd); err != nil {
		return err
	}
	if err := seedThreadTitle(tx, p, cmd); err != nil {
		return err
	}
	mode := Text(Obj(cmd["dispatchMode"])["type"])
	if baseOnly {
		if splitMsgs, err := tx.HasSplitEntityCollection(threadID, "messages"); err == nil && splitMsgs {
			if dup, err := tx.HasSplitEntity(threadID, "messages", messageID); err == nil && dup {
				return errors.New("messageId already exists")
			}
		}
	}
	for _, m := range Arr(p["messages"]) {
		if Obj(m)["id"] == messageID {
			return errors.New("messageId already exists")
		}
	}
	selection := Obj(t["modelSelection"])
	if s, ok := cmd["modelSelection"]; ok {
		selection = Obj(s)
	}
	if selection["instanceId"] != t["providerInstanceId"] {
		if err := e.validateSwitchTarget(t, selection); err != nil {
			return err
		}
		if pendingRequest(p) {
			return errors.New("Resolve the pending request before switching providers.")
		}
	}
	handled, park, routeErr := e.routeFollowUpWithMode(tx, p, cmd, baseOnly)
	if handled || routeErr != nil {
		return routeErr
	}
	if err := e.validateOutputRequest(cmd, selection); err != nil {
		return err
	}
	ordinal := len(Arr(p["runs"])) + 1
	runID := fmt.Sprintf("run:thread:%s:ordinal:%d", threadID, ordinal)
	nodeID := "node:" + runID + ":root"
	now := Now()
	run := Object{"id": runID, "threadId": threadID, "ordinal": ordinal, "providerInstanceId": selection["instanceId"], "modelSelection": selection, "providerThreadId": nil, "userMessageId": messageID, "rootNodeId": nodeID, "activeAttemptId": nil, "status": "queued", "queuePosition": ordinal, "requestedAt": now, "startedAt": nil, "completedAt": nil, "checkpointId": nil, "contextHandoffId": nil}
	if cmd["manualContinuationOfRunId"] != nil || cmd["usageLimitContinuationOfRunId"] != nil {
		if cmd["manualContinuationOfRunId"] != nil && cmd["resumeQueueOnCompletion"] != nil {
			run["resumeQueuedRunIds"] = heldQueueIDs(p, cmd["resumeQueueOnCompletion"] == true)
		}
		p["preferredQueuedRunId"] = runID
		p["usageRecoveryRunId"] = runID
		if t["limitRecovery"] != nil {
			t["limitRecovery"] = nil
			if err := emit(tx, threadID, "thread.metadata-updated", t); err != nil {
				return err
			}
		}
	} else if mode == "defer_start" {
		run["queueHeld"] = true
	} else if mode == "start_immediately" && activeCoreRun(p) == nil && cmd["createdBy"] == "user" && (cmd["creationSource"] == "web" || cmd["creationSource"] == "mobile") && cmd["scheduledTaskId"] == nil && coreUsageHolds(p, Text(selection["instanceId"])) {
		// Only the new user turn may probe a limited provider, never the older backlog.
		p["usageRecoveryRunId"] = runID
		p["preferredQueuedRunId"] = runID
	}
	if park != "" {
		run["steerWhenReadyRunId"] = park
	}
	copyFields(run, cmd, "freshContext", "outputSchema", "manualContinuationOfRunId", "usageLimitContinuationOfRunId")
	if err := consumeSourcePlan(tx, p, cmd, run); err != nil {
		return err
	}
	message := Object{"createdBy": "user", "creationSource": "web", "id": messageID, "threadId": threadID, "runId": runID, "nodeId": nodeID, "role": "user", "text": cmd["text"], "attachments": Arr(cmd["attachments"]), "streaming": false, "createdAt": now, "updatedAt": now}
	copyFields(message, cmd, "createdBy", "creationSource", "context", "notification", "senderThreadId", "scheduledTaskId", "idleCompaction", "delegatedCompletion")
	if _, explicit := cmd["modelSelection"]; !explicit {
		for _, value := range Arr(p["runs"]) {
			if isLive(Text(Obj(value)["status"])) {
				message["followsThreadSelection"] = true
				break
			}
		}
	}
	queuedBehind := mode == "queue_after_active" || mode == "defer_start" || activeCoreRun(p) != nil
	node := newNode(nodeID, threadID, runID, nodeID, "root_turn")
	node["status"] = "pending"
	upsert(p, "runs", run)
	if baseOnly {
		if splitMsgs, err := tx.HasSplitEntityCollection(threadID, "messages"); err == nil && splitMsgs {
			if err := tx.UpsertSplitEntity(threadID, "messages", message); err != nil {
				return err
			}
		} else {
			upsert(p, "messages", message)
		}
		if splitNodes, err := tx.HasSplitEntityCollection(threadID, "nodes"); err == nil && splitNodes {
			if err := tx.UpsertSplitEntity(threadID, "nodes", node); err != nil {
				return err
			}
		} else {
			upsert(p, "nodes", node)
		}
	} else {
		upsert(p, "messages", message)
		upsert(p, "nodes", node)
	}
	if err := emit(tx, threadID, "run.created", run); err != nil {
		return err
	}
	if err := emit(tx, threadID, "node.updated", node); err != nil {
		return err
	}
	if err := emit(tx, threadID, "message.updated", message); err != nil {
		return err
	}
	if baseOnly {
		nextOrd, ordErr := tx.NextSplitTurnItemOrdinal(threadID)
		if ordErr != nil {
			return ordErr
		}
		item := Object{
			"id": "item:" + messageID, "threadId": threadID, "runId": runID, "nodeId": nodeID,
			"providerThreadId": nil, "providerTurnId": nil, "nativeItemRef": nil, "parentItemId": nil,
			"ordinal": nextOrd, "status": "completed", "title": nil,
			"startedAt": now, "completedAt": nil, "updatedAt": now, "type": "user_message",
		}
		copyFields(item, message, "createdBy", "creationSource", "text", "attachments", "context")
		item["messageId"] = messageID
		if queuedBehind {
			item["status"] = "pending"
			item["inputIntent"] = "queued_turn"
		} else {
			item["inputIntent"] = "turn_start"
			item["completedAt"] = now
		}
		item = store.NormalizeTurnItem(item)
		if err := tx.UpsertSplitTurnItem(threadID, item, true); err != nil {
			return err
		}
		if err := emit(tx, threadID, "turn-item.updated", item); err != nil {
			return err
		}
	} else {
		item := newItem(p, "item:"+messageID, threadID, runID, nodeID, "user_message")
		copyFields(item, message, "createdBy", "creationSource", "text", "attachments", "context")
		item["messageId"] = messageID
		if queuedBehind {
			item["status"] = "pending"
			item["inputIntent"] = "queued_turn"
		} else {
			item["inputIntent"] = "turn_start"
			item["completedAt"] = now
		}
		if err := putItem(tx, p, item); err != nil {
			return err
		}
	}
	return tx.Enqueue(runID, "run", Object{"threadId": threadID, "runId": runID})
}
func newNode(id, threadID, runID, rootID, kind string) Object {
	return Object{"id": id, "threadId": threadID, "runId": runID, "parentNodeId": nil, "rootNodeId": rootID, "kind": kind, "status": "running", "countsForRun": true, "providerThreadId": nil, "providerTurnId": nil, "nativeItemRef": nil, "runtimeRequestId": nil, "checkpointScopeId": nil, "startedAt": Now(), "completedAt": nil}
}
func newItem(p Object, id, threadID, runID, nodeID, kind string) Object {
	return Object{"id": id, "threadId": threadID, "runId": runID, "nodeId": nodeID, "providerThreadId": nil, "providerTurnId": nil, "nativeItemRef": nil, "parentItemId": nil, "ordinal": store.NextTurnItemOrdinal(p), "status": "completed", "title": nil, "startedAt": Now(), "completedAt": nil, "updatedAt": Now(), "type": kind}
}
func putItem(tx *store.Tx, p, item Object) error {
	ordinal := store.NextTurnItemOrdinal(p)
	if current := integer(item["ordinal"]); current >= ordinal {
		ordinal = current + 1
	}
	detail := store.FailureDetailItem(item, ordinal)
	item = store.NormalizeTurnItem(item)
	upsert(p, "turnItems", item)
	RebuildVisibleTurnItems(p)
	if err := emit(tx, Text(item["threadId"]), "turn-item.updated", item); err != nil {
		return err
	}
	if detail != nil && find(p, "turnItems", Text(detail["id"])) == nil {
		return putItem(tx, p, detail)
	}
	return nil
}

func RebuildVisibleTurnItems(p Object) {
	prefix, items := forkTimelinePrefix(p), Arr(p["turnItems"])
	rows := make([]any, len(prefix), len(prefix)+len(items))
	copy(rows, prefix)
	for _, v := range items {
		o := Obj(v)
		rows = append(rows, Object{"position": len(rows), "visibility": "local", "sourceThreadId": o["threadId"], "sourceItemId": o["id"], "item": o})
	}
	p["visibleTurnItems"] = rows
}

func (e *Engine) Search(ctx context.Context, query string) ([]Object, error) {
	shell, err := e.Shell(ctx)
	if err != nil {
		return nil, err
	}
	matches := []Object{}
	q := strings.ToLower(query)
	for _, v := range shell["threads"].([]Object) {
		if strings.Contains(strings.ToLower(Text(v["title"])), q) {
			matches = append(matches, v)
		}
	}
	sort.Slice(matches, func(i, j int) bool { return Text(matches[i]["updatedAt"]) > Text(matches[j]["updatedAt"]) })
	return matches, nil
}

func ValidateThreadTag(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("label must not be empty")
	}
	if utf8.RuneCountInString(trimmed) > 64 {
		return "", errors.New("label must be at most 64 characters")
	}
	for _, r := range trimmed {
		if unicode.IsControl(r) {
			return "", errors.New("label must be a single line of text")
		}
	}
	return trimmed, nil
}

func (e *Engine) RenameThreadLabel(ctx context.Context, rawOldTag, rawNewTag string, settingsHasOld bool) (int, error) {
	oldTag, err := ValidateThreadTag(rawOldTag)
	if err != nil {
		return 0, fmt.Errorf("invalid old label: %w", err)
	}
	newTag, err := ValidateThreadTag(rawNewTag)
	if err != nil {
		return 0, fmt.Errorf("invalid new label: %w", err)
	}
	if oldTag == newTag {
		return 0, errors.New("new label must differ from old label")
	}
	renamed := 0
	_, err = e.Store.Update(ctx, "", nil, func(tx *store.Tx) (any, error) {
		records, listErr := tx.ListThreadHeaders()
		if listErr != nil {
			return nil, listErr
		}
		foundInThreads := false
		var toUpdateIDs []string
		for _, p := range records {
			t := Obj(p["thread"])
			threadID := Text(t["id"])
			if t["deletedAt"] != nil || threadID == "" {
				continue
			}
			hasOld := false
			for _, rawTag := range Arr(t["tags"]) {
				tag := strings.TrimSpace(Text(rawTag))
				if tag == newTag {
					return nil, fmt.Errorf("label %q already exists", newTag)
				}
				if tag == oldTag {
					hasOld = true
					foundInThreads = true
				}
			}
			if hasOld {
				toUpdateIDs = append(toUpdateIDs, threadID)
			}
		}
		if !foundInThreads && !settingsHasOld {
			return nil, fmt.Errorf("label %q does not exist", oldTag)
		}
		for _, threadID := range toUpdateIDs {
			p, getErr := tx.Get("thread", threadID)
			if getErr != nil {
				return nil, getErr
			}
			t := Obj(p["thread"])
			out := make([]any, 0, len(Arr(t["tags"])))
			seen := map[string]bool{}
			for _, rawTag := range Arr(t["tags"]) {
				orig := Text(rawTag)
				tag := strings.TrimSpace(orig)
				if tag == oldTag {
					if !seen[newTag] {
						seen[newTag] = true
						out = append(out, newTag)
					}
					continue
				}
				if tag != "" {
					if seen[tag] {
						continue
					}
					seen[tag] = true
				}
				out = append(out, orig)
			}
			t["tags"] = out
			if emitErr := emit(tx, threadID, "thread.tags-updated", t); emitErr != nil {
				return nil, emitErr
			}
			if putErr := tx.Put("thread", threadID, p); putErr != nil {
				return nil, putErr
			}
			renamed++
		}
		return Object{"renamedThreadCount": renamed}, nil
	})
	if err != nil {
		return 0, err
	}
	return renamed, nil
}
