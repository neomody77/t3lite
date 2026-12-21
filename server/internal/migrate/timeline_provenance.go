package migrate

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"t3lite.local/server/internal/store"
)

func timelineSourceHash(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", errors.New("cannot open pinned Node source")
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", errors.New("cannot hash pinned Node source")
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

// ReadTimelineImportProvenance reads only target payloads and table counts. A
// caller-supplied digest pins the original standalone migration backup, because
// older migration audits recorded counts but did not record a source digest.
func ReadTimelineImportProvenance(ctx context.Context, sourcePath, expectedSHA, threadID string) (*store.TimelineImportProvenance, error) {
	expectedSHA = strings.ToLower(expectedSHA)
	digest, err := hex.DecodeString(expectedSHA)
	if err != nil || len(digest) != sha256.Size || threadID == "" {
		return nil, errors.New("timeline provenance requires a target thread and pinned Node source SHA-256")
	}
	path, err := filepath.Abs(sourcePath)
	if err != nil || strings.TrimSpace(sourcePath) == "" {
		return nil, errors.New("explicit original Node source path is required")
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("Node provenance source must be an existing regular file")
	}
	checkSource := func() error {
		if wal, err := os.Stat(path + "-wal"); err == nil && wal.Size() != 0 {
			return errors.New("Node provenance must be a standalone consistent snapshot without a nonempty WAL")
		}
		hash, err := timelineSourceHash(path)
		if err != nil {
			return err
		}
		if hash != expectedSHA {
			return errors.New("Node provenance source digest does not match the pinned migration backup")
		}
		return nil
	}
	if err := checkSource(); err != nil {
		return nil, err
	}
	uri := url.URL{Scheme: "file", Path: filepath.ToSlash(path)}
	q := uri.Query()
	q.Set("mode", "ro")
	uri.RawQuery = q.Encode()
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return nil, errors.New("cannot open Node provenance read-only")
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, "PRAGMA query_only=ON"); err != nil {
		return nil, errors.New("cannot enforce read-only Node provenance")
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, errors.New("cannot read Node provenance snapshot")
	}
	defer tx.Rollback()
	known, err := sourceTables(ctx, tx)
	if err != nil {
		return nil, err
	}
	if known["orchestration_v2_legacy_imports"] {
		var pending int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM orchestration_v2_legacy_imports WHERE transcript_imported_at IS NULL").Scan(&pending); err != nil || pending != 0 {
			return nil, ErrSourceIncomplete
		}
	}
	names := []string{"projection_projects", prefix + "provider_session_bindings"}
	for _, spec := range tables {
		names = append(names, prefix+spec.suffix)
	}
	for _, suffix := range []string{"metadata", "turn_item_counts", "thread_item_counts"} {
		if known[prefix+suffix] {
			names = append(names, prefix+suffix)
		}
	}
	allowed := map[string]bool{}
	for _, name := range names {
		allowed[name] = true
	}
	for name := range known {
		if strings.HasPrefix(name, prefix) && !allowed[name] {
			return nil, errors.New("unsupported Node provenance projection table")
		}
	}
	counts := map[string]int64{}
	for _, name := range names {
		if !known[name] {
			return nil, errors.New("required Node provenance projection table is missing")
		}
		var count int64
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+name).Scan(&count); err != nil {
			return nil, errors.New("cannot count Node provenance projections")
		}
		counts[name] = count
	}
	counts["projects"], counts["threads"] = counts["projection_projects"], counts[prefix+"threads"]
	var raw string
	if err := tx.QueryRowContext(ctx, "SELECT payload_json FROM "+prefix+"threads WHERE thread_id=?", threadID).Scan(&raw); err != nil {
		return nil, errors.New("original Node source does not contain the target thread")
	}
	thread := object{}
	if err := json.Unmarshal([]byte(raw), &thread); err != nil || text(thread["id"]) != threadID {
		return nil, errors.New("invalid target thread in Node provenance")
	}
	defaults("thread", thread)
	if err := validatePayload("thread", thread); err != nil {
		return nil, errors.New("unsupported target thread in Node provenance")
	}
	rows, err := tx.QueryContext(ctx, "SELECT turn_item_id,ordinal,payload_json FROM "+prefix+"turn_items WHERE thread_id=? ORDER BY ordinal,turn_item_id", threadID)
	if err != nil {
		return nil, errors.New("cannot read target items in Node provenance")
	}
	items := []store.Object{}
	for rows.Next() {
		var id, raw string
		var ordinal int64
		if err := rows.Scan(&id, &ordinal, &raw); err != nil {
			rows.Close()
			return nil, errors.New("cannot scan target Node provenance items")
		}
		item := object{}
		if err := json.Unmarshal([]byte(raw), &item); err != nil || text(item["id"]) != id || text(item["threadId"]) != threadID || number(item["ordinal"]) != float64(ordinal) {
			rows.Close()
			return nil, errors.New("Node provenance item identity or ordinal disagrees with source columns")
		}
		defaults("turnItems", item)
		if err := validatePayload("turnItems", item); err != nil {
			rows.Close()
			return nil, errors.New("unsupported target item in Node provenance")
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, errors.New("cannot finish target Node provenance items")
	}
	rows.Close()
	if err := checkSource(); err != nil {
		return nil, err
	}
	return &store.TimelineImportProvenance{SourceSHA256: expectedSHA, Counts: counts, Thread: thread, TurnItems: items}, nil
}
