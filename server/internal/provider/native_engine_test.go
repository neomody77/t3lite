package provider

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"t3lite.local/server/internal/orchestration"
	"t3lite.local/server/internal/store"
)

func nativeHistoryMap(t *testing.T, history NativeHistory) map[string]any {
	t.Helper()
	bytes, err := json.Marshal(history)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err = json.Unmarshal(bytes, &wire); err != nil {
		t.Fatal(err)
	}
	return wire
}
func TestNativeEngineImportAtomicProjection(t *testing.T) {
	m, config, project := nativeFixture(t)
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	engine := orchestration.New(db)
	ctx := context.Background()
	if _, err = engine.MutateProject(ctx, map[string]any{"type": "project.create", "projectId": project.ID, "commandId": "native-project", "workspaceRoot": project.Path, "title": "Native fixtures"}); err != nil {
		t.Fatal(err)
	}
	config.NativeProject = func(ctx context.Context, id string) (NativeProject, error) {
		imports, err := engine.NativeImports(ctx, id)
		copy := *project
		copy.Imported = imports
		return copy, err
	}
	config.NativeProjects = func(ctx context.Context) ([]NativeProject, error) {
		p, err := config.NativeProject(ctx, project.ID)
		return []NativeProject{p}, err
	}
	config.ImportNative = func(ctx context.Context, p NativeProject, history NativeHistory) (bool, error) {
		return engine.ImportNative(ctx, p.ID, nativeHistoryMap(t, history))
	}
	imported := dispatchControl(t, m, "agentSessions.import", map[string]any{"projectId": project.ID, "expectedWorkspaceRoot": project.Path})
	if imported["importedCount"] != 1 {
		t.Fatal(imported)
	}
	threadID := NativeThreadID(project.ID, "local", "fixture-session")
	detail, err := engine.GetThread(ctx, threadID)
	if err != nil {
		t.Fatal(err)
	}
	projection := obj(detail["projection"])
	if obj(projection["thread"])["historyOrigin"] != "native" || projection["nativeResumeId"] != "fixture-session" || projection["nativeResumeInstance"] != "local" {
		t.Fatal("native resume binding missing")
	}
	messages := projection["messages"].([]any)
	items := projection["turnItems"].([]any)
	rows := projection["visibleTurnItems"].([]any)
	if len(messages) != 2 || len(items) != 2 || len(rows) != 2 || obj(messages[0])["text"] != "你好 fixture" || obj(messages[1])["text"] != "fixture answer" || obj(messages[0])["createdAt"] != "2026-01-02T03:04:05Z" {
		t.Fatal("native text/dates were not preserved")
	}
	if len(projection["runs"].([]any)) != 0 || obj(projection["providerThreads"].([]any)[0])["status"] != "not_loaded" {
		t.Fatal("native import invented an executed run")
	}
	repeated := dispatchControl(t, m, "agentSessions.import", map[string]any{"projectId": project.ID})
	if repeated["importedCount"] != 0 {
		t.Fatal("repeat import duplicated native history")
	}
	histories, _, err := m.readNative(ctx)
	if err != nil {
		t.Fatal(err)
	}
	wire := nativeHistoryMap(t, histories[0])
	wire["title"] = "must not overwrite"
	wire["messages"] = []any{map[string]any{"role": "user", "text": "must not overwrite", "createdAt": "2026-01-03T00:00:00Z"}}
	var wg sync.WaitGroup
	results := make(chan error, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			created, err := engine.ImportNative(ctx, project.ID, wire)
			if created && err == nil {
				t.Error("existing native app thread replaced")
			}
			results <- err
		}()
	}
	wg.Wait()
	close(results)
	for err := range results {
		if err != nil {
			t.Fatal(err)
		}
	}
	detail, err = engine.GetThread(ctx, threadID)
	if err != nil {
		t.Fatal(err)
	}
	if obj(obj(detail["projection"])["thread"])["title"] == "must not overwrite" {
		t.Fatal("duplicate native import overwrote app state")
	}
	outside := nativeHistoryMap(t, histories[0])
	outside["cwd"] = t.TempDir()
	outside["sessionId"] = "other-session"
	source := cloneMap(obj(outside["source"]))
	source["providerSessionId"] = "other-session"
	outside["source"] = source
	if _, err = engine.ImportNative(ctx, project.ID, outside); err == nil || !strings.Contains(err.Error(), "outside") {
		t.Fatal("cross-project native import was accepted")
	}
	runControlOracle(t, []controlOracleFixture{{Method: "orchestration.getThreadProjection", Value: obj(detail["projection"])}})
}
func TestNativeEngineRequiresKnownWorktree(t *testing.T) {
	m, _, project := nativeFixture(t)
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	engine := orchestration.New(db)
	ctx := context.Background()
	if _, err = engine.MutateProject(ctx, map[string]any{"type": "project.create", "projectId": project.ID, "commandId": "native-project", "workspaceRoot": project.Path, "title": "Native fixtures"}); err != nil {
		t.Fatal(err)
	}
	histories, _, err := m.readNative(ctx)
	if err != nil {
		t.Fatal(err)
	}
	wire := nativeHistoryMap(t, histories[0])
	worktree := t.TempDir()
	wire["cwd"] = worktree
	if _, err = engine.ImportNative(ctx, project.ID, wire); err == nil {
		t.Fatal("unknown worktree was accepted")
	}
	if _, err = engine.Dispatch(ctx, map[string]any{"type": "thread.create", "commandId": "known-worktree", "threadId": "known-worktree", "projectId": project.ID, "title": "Worktree", "worktreePath": worktree, "modelSelection": map[string]any{"instanceId": "local", "model": "fixture"}}); err != nil {
		t.Fatal(err)
	}
	if created, err := engine.ImportNative(ctx, project.ID, wire); err != nil || !created {
		t.Fatalf("known worktree rejected: %v", err)
	}
	imports, err := engine.NativeImports(ctx, project.ID)
	if err != nil || len(imports) != 1 || str(imports[0]["filePath"]) != filepath.Join(m.controlConfig().NativeHomes["local"], "sessions", "2026", "rollout.jsonl") {
		t.Fatalf("source provenance missing: %v", err)
	}
}

func TestProviderQuestionsThroughEngine(t *testing.T) {
	for _, driver := range []string{"antigravity", "claudeAgent"} {
		t.Run(driver, func(t *testing.T) {
			var m *Manager
			var req Request
			var capture string
			if driver == "antigravity" {
				m, req, capture = acpFixture(t, "permissions-and-question")
			} else {
				m, req, capture = fixture(t, driver, "claudeAgent-question")
			}
			db, err := store.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			e := orchestration.New(db)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer e.Wait()
			defer cancel()
			type M = map[string]any
			e.Settings = func() M { return M{"providerInstances": M{req.ProviderInstanceID: req.Instance}} }
			e.Responder = m.Respond
			e.Runner = func(ctx context.Context, r orchestration.RunRequest, emit func(orchestration.RunEvent) error) error {
				run := req
				run.RunID = r.RunID
				return m.Run(ctx, run, func(event Event) {
					if err := emit(orchestration.RunEvent{Type: event.Type, Data: event.Data}); err != nil {
						t.Error(err)
						cancel()
					}
				})
			}
			if _, err = e.MutateProject(ctx, M{"type": "project.create", "projectId": "p", "commandId": "project", "workspaceRoot": req.Cwd, "title": "Test"}); err != nil {
				t.Fatal(err)
			}
			dispatch := func(cmd M) {
				cmd["threadId"] = req.ThreadID
				if _, err := e.Dispatch(ctx, cmd); err != nil {
					t.Fatal(err)
				}
			}
			dispatch(M{"type": "thread.create", "commandId": "create", "projectId": "p", "title": "Test", "modelSelection": M{"instanceId": req.ProviderInstanceID, "model": req.Model}})
			wake, unsubscribe := db.Subscribe()
			defer unsubscribe()
			if err = e.Start(ctx); err != nil {
				t.Fatal(err)
			}
			dispatch(M{"type": "message.dispatch", "commandId": "send", "messageId": "msg", "text": "ask", "attachments": []any{}, "dispatchMode": M{"type": "queue_after_active"}})
			answered := false
			for {
				select {
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				case <-wake:
				}
				detail, err := e.GetThread(ctx, req.ThreadID)
				if err != nil {
					t.Fatal(err)
				}
				p := obj(detail["projection"])
				runs := orchestration.Arr(p["runs"])
				if len(runs) == 0 {
					continue
				}
				switch obj(runs[0])["status"] {
				case "completed":
					if !answered {
						t.Fatal("completed without asking")
					}
					for _, frame := range readCapture(t, capture) {
						if driver == "antigravity" && obj(obj(frame["result"])["outcome"])["optionId"] == "opt-b" {
							return
						}
						if driver == "claudeAgent" && frame["type"] == "control_response" {
							reply := obj(obj(frame["response"])["response"])
							input := obj(reply["updatedInput"])
							if reply["behavior"] != "allow" || len(orchestration.Arr(input["questions"])) != 2 || !reflect.DeepEqual(input["answers"], M{"Which city?": "Paris", "Which colors?": "red, blue"}) {
								t.Fatalf("unexpected Claude response: %#v", reply)
							}
							return
						}
					}
					t.Fatal("missing CLI answer")
				case "failed", "interrupted":
					t.Fatal(runs)
				case "waiting":
					for _, raw := range orchestration.Arr(p["turnItems"]) {
						item := obj(raw)
						if item["status"] != "pending" || item["requestId"] == nil {
							continue
						}
						cmd := M{"type": "runtime-request.respond", "commandId": "respond-" + str(item["requestId"]), "requestId": item["requestId"]}
						if item["type"] == "approval_request" {
							cmd["decision"] = "accept"
						} else {
							qs := orchestration.Arr(item["questions"])
							if driver == "antigravity" {
								if len(qs) != 1 || obj(qs[0])["id"] != "interaction_choice_1" || obj(qs[0])["question"] != "Pick option" {
									t.Fatal(qs)
								}
								opts := orchestration.Arr(obj(qs[0])["options"])
								if len(opts) != 2 || obj(opts[1])["label"] != "Option B" {
									t.Fatal(opts)
								}
								cmd["answers"] = M{"interaction_choice_1": "Option B"}
							} else {
								if len(qs) != 2 {
									t.Fatal(qs)
								}
								cmd["answers"] = M{str(obj(qs[0])["id"]): "Paris", str(obj(qs[1])["id"]): []any{"red", "blue"}}
							}
							answered = true
						}
						dispatch(cmd)
					}
				}
			}
		})
	}
}
