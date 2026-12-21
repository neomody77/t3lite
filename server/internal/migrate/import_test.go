package migrate

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"t3lite.local/server/internal/store"
)

const stamp = "2026-01-02T03:04:05.000Z"

func serverDir(t *testing.T) string {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	return filepath.Clean(filepath.Join(filepath.Dir(file), "../../../clients/web"))
}

// CREATE TABLE statements come from Node's migrations; payloads are synthetic.
func fixture(t *testing.T) (string, *sql.DB) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "offline ? # snapshot")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "statev2.sqlite")
	sourceURI := url.URL{Scheme: "file", Path: path}
	db, err := sql.Open("sqlite", sourceURI.String())
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	_, sourceFile, _, _ := runtime.Caller(0)
	migrationsDir := filepath.Join(filepath.Dir(sourceFile), "testdata", "legacy-migrations")
	for _, file := range []string{"055_OrchestrationV2.ts", "OrchestrationV2/Subagents.ts", "OrchestrationV2/ProviderSessionBindings.ts", "OrchestrationV2/LegacyV1ImportState.ts", "OrchestrationV2/Foundation.ts", "085_TurnItemCounts.ts", "102_ThreadItemCounts.ts"} {
		b, e := os.ReadFile(filepath.Join(migrationsDir, file))
		if e != nil {
			t.Fatal(e)
		}
		for _, statement := range regexp.MustCompile("(?s)CREATE TABLE (orchestration_v2_[a-z_]+) \\(.*?\\n    \\)").FindAllString(string(b), -1) {
			if _, e = db.Exec(statement); e != nil {
				t.Fatal(e)
			}
		}
	}
	_, err = db.Exec(`CREATE TABLE projection_projects (
 project_id TEXT PRIMARY KEY,title TEXT NOT NULL,workspace_root TEXT NOT NULL,
 default_model_selection_json TEXT,default_thread_env_mode TEXT,auto_pull INTEGER NOT NULL DEFAULT 0,
 favicon_path TEXT,project_icon_json TEXT,scripts_json TEXT NOT NULL,tracked_folders_json TEXT NOT NULL DEFAULT '[]',
 has_custom_title INTEGER NOT NULL DEFAULT 0,pinned_at TEXT,archived_at TEXT,created_at TEXT NOT NULL,updated_at TEXT NOT NULL,deleted_at TEXT)`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`INSERT INTO projection_projects(project_id,title,workspace_root,default_model_selection_json,scripts_json,tracked_folders_json,project_icon_json,default_thread_env_mode,pinned_at,created_at,updated_at,has_custom_title,auto_pull)
 VALUES ('project','Synthetic project','/offline/workspace','{"provider":"codex","model":"test-model","options":null}',
 '[{"id":"script","name":"Synthetic test","command":"go test ./...","icon":"test","runOnWorktreeCreate":false}]',
 '[{"path":"/offline/other","name":"Other","discovered":true}]', '{"kind":"emoji","emoji":"🧪"}', 'worktree',?,?,?,1,1)`, stamp, stamp, stamp)
	if err != nil {
		t.Fatal(err)
	}
	data := fixturePayloads()
	for _, spec := range tables {
		for _, p := range data[spec.field] {
			insertPayload(t, db, spec, p)
		}
	}
	for _, tid := range []string{"thread", "fork"} {
		if _, err = db.Exec("INSERT INTO "+prefix+"provider_session_bindings VALUES ('session',?)", tid); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = db.Exec("INSERT INTO "+prefix+"metadata VALUES ('thread-projections',2,10000,?)", stamp); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("INSERT INTO " + prefix + "turn_item_counts SELECT thread_id, COALESCE(run_id,''), COUNT(*) FROM " + prefix + "turn_items GROUP BY thread_id,run_id"); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("INSERT INTO " + prefix + "thread_item_counts SELECT thread_id,SUM(item_count) FROM " + prefix + "turn_item_counts GROUP BY thread_id"); err != nil {
		t.Fatal(err)
	}
	return path, db
}

func insertPayload(t *testing.T, db *sql.DB, spec tableSpec, p object) {
	t.Helper()
	rows, err := db.Query("PRAGMA table_info(" + prefix + spec.suffix + ")")
	if err != nil {
		t.Fatal(err)
	}
	type col struct {
		name, typ string
		required  int
	}
	cols := []col{}
	for rows.Next() {
		var cid, required, pk int
		var name, typ string
		var def any
		if err = rows.Scan(&cid, &name, &typ, &required, &def, &pk); err != nil {
			t.Fatal(err)
		}
		cols = append(cols, col{name, typ, required})
	}
	rows.Close()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	values := []any{}
	questions := []string{}
	for _, c := range cols {
		var value any
		camel := regexp.MustCompile(`_([a-z])`).ReplaceAllStringFunc(c.name, func(s string) string { return strings.ToUpper(s[1:]) })
		value = p[camel]
		switch c.name {
		case spec.key:
			value = p["id"]
		case "payload_json":
			value = string(raw)
		case "thread_id":
			value = p["threadId"]
			if value == nil {
				value = "thread"
			}
		case "provider", "default_provider":
			value = "codex"
		case "provider_instance_id":
			value = "codex"
		case "run_id":
			value = p["runId"]
		case "project_id":
			value = "project"
		}
		if value == nil && c.required != 0 {
			if strings.Contains(c.typ, "INT") {
				value = 0
			} else {
				value = ""
			}
		}
		if b, ok := value.(bool); ok {
			if b {
				value = 1
			} else {
				value = 0
			}
		}
		names = append(names, c.name)
		values = append(values, value)
		questions = append(questions, "?")
	}
	_, err = db.Exec("INSERT INTO "+prefix+spec.suffix+"("+strings.Join(names, ",")+") VALUES ("+strings.Join(questions, ",")+")", values...)
	if err != nil {
		t.Fatalf("insert synthetic %s: %v", spec.suffix, err)
	}
}

func testStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}
func wireRows(v any) []any { a, _ := v.([]any); return a }

func TestImportProjectionSnapshot(t *testing.T) {
	ctx := context.Background()
	path, source := fixture(t)
	source.Close()
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	s := testStore(t)
	report, err := Import(ctx, path, s)
	if err != nil {
		t.Fatal(err)
	}
	if report.Counts["threads"] != 2 || report.Counts["projects"] != 1 || report.Counts["interruptedRuns"] != 1 || report.Counts["cancelledQueuedRuns"] != 1 {
		t.Fatalf("wrong counts: %+v", report.Counts)
	}
	for _, spec := range tables {
		if report.Counts[prefix+spec.suffix] == 0 {
			t.Errorf("fixture did not exercise %s", spec.suffix)
		}
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if sha256.Sum256(before) != sha256.Sum256(after) {
		t.Fatal("source snapshot changed")
	}
	var root, child, project object
	err = s.View(ctx, func(tx *store.Tx) error {
		var e error
		root, e = tx.Get("thread", "thread")
		if e != nil {
			return e
		}
		child, e = tx.Get("thread", "fork")
		if e != nil {
			return e
		}
		project, e = tx.Get("project", "project")
		return e
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, spec := range tables {
		if spec.field == "thread" {
			continue
		}
		if len(wireRows(root[spec.field])) == 0 {
			t.Errorf("lost collection %s", spec.field)
		}
	}
	if project["autoPull"] != true || project["hasCustomTitle"] != true || obj(project["defaultModelSelection"])["model"] != "test-model" {
		t.Fatal("project fields lost")
	}
	if obj(root["thread"])["settledAt"] != nil {
		t.Fatal("missing schema default")
	}
	if len(wireRows(child["providerSessions"])) != 1 {
		t.Fatal("shared session binding lost")
	}
	visible := wireRows(root["visibleTurnItems"])
	ids := []string{}
	for _, r := range visible {
		ids = append(ids, text(obj(obj(r)["item"])["id"]))
	}
	joined := strings.Join(ids, ",")
	if strings.Contains(joined, "rolled-item") || strings.Contains(joined, "queued-item") || strings.Contains(joined, "superseded-interrupt") {
		t.Fatal("hidden timeline items became visible")
	}
	inherited := wireRows(child["visibleTurnItems"])
	if len(inherited) < 3 || obj(inherited[0])["visibility"] != "inherited" {
		t.Fatal("fork lost inherited history")
	}
	if text(obj(wireRows(root["messages"])[0])["id"]) != "message" {
		t.Fatal("messages did not follow turn-item ordering")
	}
	if text(obj(wireRows(root["turnItems"])[1])["output"]) != "synthetic tool output preserved" {
		t.Fatal("tool output lost")
	}
	effects, err := s.Effects(ctx)
	if err != nil || len(effects) != 0 {
		t.Fatal("migration enqueued effects")
	}
	events, err := s.Events(ctx, 0, "", 10)
	if err != nil || len(events) != 0 {
		t.Fatal("migration replayed events")
	}
	if _, err = Import(ctx, path, s); !errors.Is(err, ErrDestinationNotEmpty) {
		t.Fatalf("second import did not reject destination: %v", err)
	}
	verifyContracts(t, object{"projects": []object{project}, "threads": []object{root, child}})
}

func TestImportRejectsIncompleteSourcesAtomically(t *testing.T) {
	for _, scenario := range []string{"malformed-json", "missing-table", "pending-legacy", "unknown-projection", "missing-fork", "missing-binding", "bad-date", "missing-field", "null-array", "invalid-status", "null-model"} {
		t.Run(scenario, func(t *testing.T) {
			path, db := fixture(t)
			query := map[string]string{
				"malformed-json":     "UPDATE " + prefix + "messages SET payload_json='{DO-NOT-LOG-ME'",
				"missing-table":      "DROP TABLE " + prefix + "context_handoffs",
				"pending-legacy":     "INSERT INTO orchestration_v2_legacy_imports(thread_id,source_updated_at,shell_imported_at) VALUES ('thread','now','now')",
				"unknown-projection": "CREATE TABLE " + prefix + "future_state (id TEXT)",
				"missing-fork":       "UPDATE " + prefix + "threads SET payload_json=json_set(payload_json,'$.forkedFrom.threadId','missing') WHERE thread_id='fork'",
				"missing-binding":    "INSERT INTO " + prefix + "provider_session_bindings VALUES ('missing','thread')",
				"bad-date":           "UPDATE " + prefix + "messages SET payload_json=json_set(payload_json,'$.createdAt','DO-NOT-LOG-ME')",
				"missing-field":      "UPDATE " + prefix + "messages SET payload_json=json_remove(payload_json,'$.text')",
				"null-array":         "UPDATE " + prefix + "messages SET payload_json=json_set(payload_json,'$.attachments',NULL)",
				"invalid-status":     "UPDATE " + prefix + "runs SET payload_json=json_set(payload_json,'$.status','DO-NOT-LOG-ME')",
				"null-model":         "UPDATE " + prefix + "threads SET payload_json=json_set(payload_json,'$.modelSelection',NULL)",
			}[scenario]
			if _, err := db.Exec(query); err != nil {
				t.Fatal(err)
			}
			db.Close()
			s := testStore(t)
			_, err := Import(context.Background(), path, s)
			if err == nil {
				t.Fatal("invalid source accepted")
			}
			if strings.Contains(err.Error(), "DO-NOT-LOG-ME") {
				t.Fatal("source content leaked into error")
			}
			if e := s.View(context.Background(), func(tx *store.Tx) error {
				for _, kind := range []string{"thread", "project", "migration"} {
					rows, e := tx.List(kind)
					if e != nil {
						return e
					}
					if len(rows) != 0 {
						t.Fatal("partial import persisted")
					}
				}
				return nil
			}); e != nil {
				t.Fatal(e)
			}
		})
	}
}

func TestImportRequiresExplicitExistingPathAndEmptyDestination(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	for _, path := range []string{"", filepath.Join(t.TempDir(), "missing.sqlite"), t.TempDir(), "file:somewhere?mode=rw"} {
		if _, err := Import(ctx, path, s); err == nil {
			t.Fatal("invalid path accepted")
		}
	}
	path, source := fixture(t)
	source.Close()
	for _, kind := range []string{"project", "thread", "events", "receipts", "outbox", "unrelated-record"} {
		t.Run(kind, func(t *testing.T) {
			target := testStore(t)
			commandID := ""
			if kind == "receipts" {
				commandID = "old-command"
			}
			_, err := target.Update(ctx, commandID, nil, func(tx *store.Tx) (any, error) {
				if kind == "receipts" {
					return nil, nil
				}
				if kind == "outbox" {
					return nil, tx.Enqueue("old-effect", "test", object{})
				}
				if kind == "events" {
					_, e := tx.Emit("", "test", object{})
					return nil, e
				}
				return nil, tx.Put(kind, "existing", object{"id": "existing"})
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = Import(ctx, path, target); !errors.Is(err, ErrDestinationNotEmpty) {
				t.Fatalf("nonempty destination accepted: %v", err)
			}
		})
	}
}

func verifyContracts(t *testing.T, v object) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "projection.json")
	if err = os.WriteFile(file, b, 0600); err != nil {
		t.Fatal(err)
	}
	_, here, _, _ := runtime.Caller(0)
	script := filepath.Join(filepath.Dir(here), "testdata/contracts.mjs")
	cmd := exec.Command("node", script, file)
	cmd.Dir = serverDir(t)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("actual TS contracts rejected migrated projection: %v\n%s", err, output)
	}
}
