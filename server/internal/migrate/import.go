// Package migrate imports an explicitly supplied offline Node database snapshot.
// It never opens a default database, starts providers, or replays Node effects.
package migrate

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"t3lite.local/server/internal/store"
)

type Report struct {
	Counts   map[string]int64 `json:"counts"`
	Warnings []string         `json:"warnings"`
}

var ErrDestinationNotEmpty = errors.New("migration destination must be empty (records, events, receipts, and outbox)")
var ErrSourceIncomplete = errors.New("source has unimported legacy transcripts; materialize them in an offline Node copy before importing")

type object = map[string]any

type tableSpec struct{ suffix, field, key, order string }

var tables = []tableSpec{
	{"threads", "thread", "thread_id", "created_at, thread_id"},
	{"runs", "runs", "run_id", "ordinal, run_id"},
	{"run_attempts", "attempts", "attempt_id", "run_id, attempt_ordinal"},
	{"nodes", "nodes", "node_id", "COALESCE(started_at, ''), node_id"},
	{"subagents", "subagents", "subagent_id", "COALESCE(started_at, ''), subagent_id"},
	{"provider_sessions", "providerSessions", "provider_session_id", "updated_at, provider_session_id"},
	{"provider_threads", "providerThreads", "provider_thread_id", "COALESCE(first_run_ordinal, 0), provider_thread_id"},
	{"provider_turns", "providerTurns", "provider_turn_id", "provider_thread_id, ordinal"},
	{"runtime_requests", "runtimeRequests", "runtime_request_id", "created_at, runtime_request_id"},
	{"messages", "messages", "message_id", "created_at, message_id"},
	{"plans", "plans", "plan_id", "plan_id"},
	{"turn_items", "turnItems", "turn_item_id", "ordinal, turn_item_id"},
	{"checkpoint_scopes", "checkpointScopes", "scope_id", "ordinal_within_parent, scope_id"},
	{"checkpoints", "checkpoints", "checkpoint_id", "scope_id, ordinal_within_scope"},
	{"context_handoffs", "contextHandoffs", "context_handoff_id", "rowid"},
	{"context_transfers", "contextTransfers", "context_transfer_id", "rowid"},
}

const prefix = "orchestration_v2_projection_"

type sourceRow struct {
	columns object
	payload object
	id      string
	spec    tableSpec
}

// Import reads only nodeDBPath (a regular, offline SQLite snapshot) with mode=ro.
// The caller must stop writes to that snapshot for the duration of this call.
// All destination changes commit together; any existing record, event, receipt,
// or effect refuses the import.
// Counts and errors never include row contents, provider responses, or source paths.
func Import(ctx context.Context, nodeDBPath string, destination *store.Store) (Report, error) {
	report := Report{Counts: map[string]int64{}, Warnings: []string{}}
	if destination == nil {
		return report, errors.New("migration destination is required")
	}
	if strings.TrimSpace(nodeDBPath) == "" {
		return report, errors.New("explicit offline SQLite source path is required")
	}
	path, err := filepath.Abs(nodeDBPath)
	if err != nil {
		return report, errors.New("invalid SQLite source path")
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return report, errors.New("SQLite source must be an existing regular file")
	}
	uri := url.URL{Scheme: "file", Path: filepath.ToSlash(path)}
	q := uri.Query()
	q.Set("mode", "ro")
	uri.RawQuery = q.Encode()
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return report, errors.New("cannot open offline SQLite source read-only")
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err = db.ExecContext(ctx, "PRAGMA query_only=ON"); err != nil {
		return report, errors.New("cannot enforce read-only source")
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return report, errors.New("cannot begin source snapshot")
	}
	defer tx.Rollback()
	known, err := sourceTables(ctx, tx)
	if err != nil {
		return report, err
	}
	if known["orchestration_v2_legacy_imports"] {
		var pending int64
		if err = tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM orchestration_v2_legacy_imports WHERE transcript_imported_at IS NULL").Scan(&pending); err != nil {
			return report, errors.New("cannot inspect legacy import state")
		}
		if pending > 0 {
			report.Counts["pendingLegacyTranscripts"] = pending
			return report, ErrSourceIncomplete
		}
	}
	projects, err := readProjects(ctx, tx)
	if err != nil {
		return report, err
	}
	report.Counts["projection_projects"] = int64(len(projects))
	all := map[string][]sourceRow{}
	for _, spec := range tables {
		name := prefix + spec.suffix
		if !known[name] {
			return report, fmt.Errorf("required source table missing: %s", name)
		}
		rows, e := readRows(ctx, tx, spec)
		if e != nil {
			return report, e
		}
		all[spec.field] = rows
		report.Counts[name] = int64(len(rows))
	}
	bindings, err := readBindings(ctx, tx)
	if err != nil {
		return report, err
	}
	report.Counts[prefix+"provider_session_bindings"] = int64(len(bindings))
	// Unknown projection tables must be surfaced, rather than silently presenting empty state.
	mapped := map[string]bool{"projection_projects": true, prefix + "provider_session_bindings": true}
	for _, suffix := range []string{"metadata", "turn_item_counts", "thread_item_counts"} {
		name := prefix + suffix
		mapped[name] = true
		if known[name] {
			count, e := readDerivedRows(ctx, tx, name)
			if e != nil {
				return report, e
			}
			report.Counts[name] = count
		}
	}
	for _, spec := range tables {
		mapped[prefix+spec.suffix] = true
	}
	for name := range known {
		if strings.HasPrefix(name, prefix) && !mapped[name] {
			return report, errors.New("unsupported source projection table; migration needs an updated mapping")
		}
	}
	projections, extras, err := assemble(all, bindings)
	if err != nil {
		return report, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, projection := range projections {
		recoverProjection(projection, now, report.Counts)
	}
	// Visibility uses recovered run state so queued, undelivered input remains hidden.
	for id := range projections {
		visible, e := visibleItems(id, projections, map[string]bool{})
		if e != nil {
			return report, e
		}
		projections[id]["visibleTurnItems"] = visible
	}
	report.Counts["projects"] = int64(len(projects))
	report.Counts["threads"] = int64(len(projections))
	report.Counts["retainedAuxiliaryProviderRecords"] = int64(len(extras))
	report.Warnings = append(report.Warnings,
		"Node projection metadata and item-count cache rows are read and counted; Go derives counts from the imported projections.",
		"Node events and command cursors are not replayed; clients must receive a fresh snapshot in the Go sequence domain.",
		"Node effects, receipts, scheduler/workflow jobs and authentication state are not imported or executed; settings.json and environment-id remain in place.")
	if len(extras) > 0 {
		report.Warnings = append(report.Warnings, "Unbound provider records and retired background work are retained as node.retained records; they cannot restart provider work.")
	}
	sort.Strings(report.Warnings)
	_, err = destination.Update(ctx, "", object{"type": "node.offline.import"}, func(out *store.Tx) (any, error) {
		empty, e := out.IsEmpty()
		if e != nil {
			return nil, e
		}
		if !empty {
			return nil, ErrDestinationNotEmpty
		}
		for _, project := range projects {
			if e := out.Put("project", text(project["id"]), project); e != nil {
				return nil, e
			}
		}
		for id, projection := range projections {
			if e := out.Put("thread", id, projection); e != nil {
				return nil, e
			}
		}
		for _, row := range extras {
			if e := out.Put("node.retained."+row.spec.suffix, row.id, row.payload); e != nil {
				return nil, e
			}
		}
		if e := out.Put("migration", "node-v2", report); e != nil {
			return nil, e
		}
		return nil, nil
	})
	if err != nil {
		return report, err
	}
	return report, nil
}

func sourceTables(ctx context.Context, tx *sql.Tx) (map[string]bool, error) {
	rows, err := tx.QueryContext(ctx, "SELECT name FROM sqlite_schema WHERE type='table'")
	if err != nil {
		return nil, errors.New("cannot inspect source schema")
	}
	defer rows.Close()
	known := map[string]bool{}
	for rows.Next() {
		var name string
		if err = rows.Scan(&name); err != nil {
			return nil, errors.New("cannot inspect source schema")
		}
		known[name] = true
	}
	return known, rows.Err()
}

func readRows(ctx context.Context, tx *sql.Tx, spec tableSpec) ([]sourceRow, error) {
	name := prefix + spec.suffix
	rows, err := tx.QueryContext(ctx, "SELECT * FROM "+name+" ORDER BY "+spec.order)
	if err != nil {
		return nil, fmt.Errorf("cannot read source table: %s (unsupported schema)", name)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, errors.New("cannot read source columns")
	}
	out := []sourceRow{}
	for rows.Next() {
		values := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range values {
			ptrs[i] = &values[i]
		}
		if err = rows.Scan(ptrs...); err != nil {
			return nil, fmt.Errorf("cannot scan source table: %s", name)
		}
		columns := object{}
		for i, k := range cols {
			if b, ok := values[i].([]byte); ok {
				values[i] = string(b)
			}
			columns[k] = values[i]
		}
		id := text(columns[spec.key])
		if id == "" {
			return nil, fmt.Errorf("missing primary key in source table: %s", name)
		}
		payload := object{}
		if err = json.Unmarshal([]byte(text(columns["payload_json"])), &payload); err != nil || payload == nil {
			return nil, fmt.Errorf("invalid payload JSON in source table: %s", name)
		}
		if text(payload["id"]) != id {
			return nil, fmt.Errorf("payload identity mismatch in source table: %s", name)
		}
		defaults(spec.field, payload)
		if err := validatePayload(spec.field, payload); err != nil {
			return nil, err
		}
		out = append(out, sourceRow{columns, payload, id, spec})
	}
	if rows.Err() != nil {
		return nil, fmt.Errorf("cannot finish reading source table: %s", name)
	}
	return out, nil
}

// name is selected only from the fixed derived-table allowlist in Import.
func readDerivedRows(ctx context.Context, tx *sql.Tx, name string) (int64, error) {
	rows, err := tx.QueryContext(ctx, "SELECT * FROM "+name)
	if err != nil {
		return 0, fmt.Errorf("cannot read derived source table: %s", name)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return 0, errors.New("cannot inspect derived source columns")
	}
	var count int64
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return 0, fmt.Errorf("cannot read derived source row: %s", name)
		}
		count++
	}
	if rows.Err() != nil {
		return 0, fmt.Errorf("cannot finish derived source table: %s", name)
	}
	return count, nil
}

func readBindings(ctx context.Context, tx *sql.Tx) ([]object, error) {
	rows, err := tx.QueryContext(ctx, "SELECT provider_session_id,thread_id FROM "+prefix+"provider_session_bindings ORDER BY provider_session_id,thread_id")
	if err != nil {
		return nil, errors.New("required provider session bindings table is unavailable")
	}
	defer rows.Close()
	out := []object{}
	for rows.Next() {
		var session, thread string
		if err = rows.Scan(&session, &thread); err != nil {
			return nil, errors.New("invalid provider session binding")
		}
		out = append(out, object{"session": session, "thread": thread})
	}
	return out, rows.Err()
}

func defaults(field string, p object) {
	set := func(k string, v any) {
		if _, ok := p[k]; !ok {
			p[k] = v
		}
	}
	switch field {
	case "thread":
		set("settledOverride", nil)
		set("settledAt", nil)
		set("lastVisitedAt", nil)
	case "providerSessions":
		set("extensionStatuses", []any{})
		if c, ok := p["capabilities"].(map[string]any); ok {
			if _, ok = c["runtimePolicy"]; !ok {
				c["runtimePolicy"] = object{"enforcement": "client-boundary"}
			}
		}
	case "providerThreads":
		set("pendingBackgroundTasks", []any{})
		set("contextUsage", nil)
		set("nativeMetadata", nil)
		set("goal", nil)
	}
}

func values(v any) []any  { a, _ := v.([]any); return a }
func text(v any) string   { s, _ := v.(string); return s }
func objs(v any) []object { a, _ := v.([]object); return a }
func obj(v any) object    { m, _ := v.(map[string]any); return m }
func number(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int64:
		return float64(n)
	case int:
		return float64(n)
	}
	return 0
}
func clone(v object) object {
	b, _ := json.Marshal(v)
	var out object
	_ = json.Unmarshal(b, &out)
	return out
}
