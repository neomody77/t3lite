package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

type Object = map[string]any

type Event struct {
	Sequence int64  `json:"sequence"`
	ThreadID string `json:"-"`
	Kind     string `json:"-"`
	Body     Object `json:"event"`
}

type Store struct {
	db        *sql.DB
	mu        sync.Mutex
	listeners map[chan struct{}]struct{}
	closed    bool
	draining  bool
}

type Tx struct {
	tx       *sql.Tx
	sequence int64
	changed  bool
}

var ErrNotFound = errors.New("record not found")
var ErrReceiptConflict = errors.New("commandId was already used with a different command")

func Open(baseDir string) (*Store, error) {
	dir := filepath.Join(baseDir, "userdata")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	file := filepath.Join(dir, "go-state.sqlite")
	db, err := sql.Open("sqlite", file)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	for _, q := range []string{
		"PRAGMA busy_timeout=10000", "PRAGMA journal_mode=WAL", "PRAGMA synchronous=FULL", "PRAGMA foreign_keys=ON",
		`CREATE TABLE IF NOT EXISTS records(kind TEXT NOT NULL,id TEXT NOT NULL,body TEXT NOT NULL,PRIMARY KEY(kind,id))`,
		`CREATE TABLE IF NOT EXISTS events(sequence INTEGER PRIMARY KEY AUTOINCREMENT,thread_id TEXT NOT NULL,kind TEXT NOT NULL,body TEXT NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS events_thread_sequence ON events(thread_id,sequence)`,
		`CREATE TABLE IF NOT EXISTS receipts(id TEXT PRIMARY KEY,digest TEXT NOT NULL,result TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS outbox(id TEXT PRIMARY KEY,kind TEXT NOT NULL,payload TEXT NOT NULL,status TEXT NOT NULL DEFAULT 'pending',created_at TEXT NOT NULL)`,
	} {
		if _, err = db.Exec(q); err != nil {
			db.Close()
			return nil, err
		}
	}
	if err = os.Chmod(file, 0600); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db, listeners: make(map[chan struct{}]struct{})}, nil
}

func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	for c := range s.listeners {
		close(c)
	}
	s.listeners = nil
	return s.db.Close()
}

func (s *Store) Subscribe() (<-chan struct{}, func()) {
	c := make(chan struct{}, 1)
	s.mu.Lock()
	if s.closed {
		close(c)
	} else {
		s.listeners[c] = struct{}{}
	}
	s.mu.Unlock()
	return c, func() { s.mu.Lock(); delete(s.listeners, c); s.mu.Unlock() }
}

func decode(raw string) (Object, error) {
	v := Object{}
	err := json.Unmarshal([]byte(raw), &v)
	return v, err
}
func encode(v any) (string, error) { b, err := json.Marshal(v); return string(b), err }

func (t *Tx) Get(kind, id string) (Object, error) {
	var raw string
	err := t.tx.QueryRow("SELECT body FROM records WHERE kind=? AND id=?", kind, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return decode(raw)
}
func (t *Tx) List(kind string) ([]Object, error) {
	rows, err := t.tx.Query("SELECT body FROM records WHERE kind=? ORDER BY id", kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Object{}
	for rows.Next() {
		var raw string
		if err = rows.Scan(&raw); err != nil {
			return nil, err
		}
		v, e := decode(raw)
		if e != nil {
			return nil, e
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// Fork transfers belong to the child, so the parent projection cannot enumerate its side chats.
func (t *Tx) SideChatIDs(parent string) ([]string, error) {
	rows, err := t.tx.Query(`SELECT id FROM records WHERE kind='thread'
		AND json_extract(body, '$.thread.lineage.sideChat') IS 1
		AND json_extract(body, '$.thread.lineage.parentThreadId') = ?
		AND json_extract(body, '$.thread.deletedAt') IS NULL ORDER BY id`, parent)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (t *Tx) Put(kind, id string, value any) error {
	body, err := encode(value)
	if err != nil {
		return err
	}
	_, err = t.tx.Exec("INSERT INTO records(kind,id,body) VALUES(?,?,?) ON CONFLICT(kind,id) DO UPDATE SET body=excluded.body", kind, id, body)
	if err == nil {
		t.changed = true
	}
	return err
}
func (t *Tx) Delete(kind, id string) error {
	_, err := t.tx.Exec("DELETE FROM records WHERE kind=? AND id=?", kind, id)
	if err == nil {
		t.changed = true
	}
	return err
}
func (t *Tx) Sequence() int64 { return t.sequence }

// CanReplay checks a global cursor against this transaction's event head. It reads
// at most maxEvents+1 sequence keys, never payloads. Missing history also requires
// a fresh projection; a small row count must not hide a gap in the event log.
func (t *Tx) CanReplay(after int64, maxEvents int) (bool, error) {
	if after < 0 || after > t.sequence || maxEvents < 0 || maxEvents > 4096 {
		return false, nil
	}
	if after == t.sequence {
		return true, nil
	}
	rows, err := t.tx.Query("SELECT sequence FROM events WHERE sequence>? ORDER BY sequence LIMIT ?", after, maxEvents+1)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	last, count := after, 0
	for rows.Next() {
		var sequence int64
		if err := rows.Scan(&sequence); err != nil {
			return false, err
		}
		count++
		if count > maxEvents || sequence != last+1 {
			return false, nil
		}
		last = sequence
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	return last == t.sequence, nil
}

// ThreadReplayStats checks whether thread domain replay from after fits within maxEvents and maxRawBytes.
func (t *Tx) ThreadReplayStats(threadID string, after int64, maxEvents int, maxRawBytes int64) (bool, error) {
	if threadID == "" || after < 0 || after > t.sequence || maxEvents < 0 || maxRawBytes < 0 {
		return false, nil
	}
	if after == t.sequence {
		return true, nil
	}
	rows, err := t.tx.Query(
		"SELECT LENGTH(CAST(body AS BLOB)) FROM events WHERE thread_id=? AND kind='domain' AND sequence>? ORDER BY sequence LIMIT ?",
		threadID, after, maxEvents+1,
	)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	count := 0
	var totalBytes int64
	for rows.Next() {
		var rowBytes int64
		if err := rows.Scan(&rowBytes); err != nil {
			return false, err
		}
		count++
		totalBytes += rowBytes
		if count > maxEvents || totalBytes > maxRawBytes {
			return false, nil
		}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	return true, nil
}

func scanEvents(rows *sql.Rows, queryRow func(string, ...any) *sql.Row) ([]Event, error) {
	events := []Event{}
	for rows.Next() {
		var e Event
		var raw string
		if err := rows.Scan(&e.Sequence, &e.ThreadID, &e.Kind, &raw); err != nil {
			return nil, err
		}
		var err error
		e.Body, err = decode(raw)
		if err != nil {
			return nil, err
		}
		if e.Kind == "domain" {
			e.Body = NormalizeDomainEvent(e.Body)
		}
		events = append(events, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Legacy sends wrote message.updated immediately before the item. Never
	// use the current projection for replay, since queued messages can change.
	for i, event := range events {
		if event.Kind != "domain" || event.Body["type"] != "turn-item.updated" || event.Body["threadId"] != event.ThreadID {
			continue
		}
		item := compatObject(event.Body["payload"])
		if item["type"] != "user_message" || item["context"] != nil {
			continue
		}
		var previous Object
		if i == 0 {
			var raw string
			err := queryRow("SELECT body FROM events WHERE sequence=? AND thread_id=? AND kind='domain'", event.Sequence-1, event.ThreadID).Scan(&raw)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return nil, err
			}
			previous, _ = decode(raw)
		} else if prev := events[i-1]; prev.Sequence == event.Sequence-1 && prev.ThreadID == event.ThreadID && prev.Kind == "domain" {
			previous = prev.Body
		}
		if previous["type"] == "message.updated" && previous["threadId"] == event.ThreadID {
			restoreMessageContext(item, compatObject(previous["payload"]), event.ThreadID)
		}
	}
	return events, nil
}

// ThreadEvents reads up to limit domain events for threadID strictly after sequence inside this transaction.
func (t *Tx) ThreadEvents(threadID string, after int64, limit int) ([]Event, error) {
	if limit < 1 || limit > 4096 {
		limit = 512
	}
	rows, err := t.tx.Query(
		"SELECT sequence,thread_id,kind,body FROM events WHERE thread_id=? AND kind='domain' AND sequence>? ORDER BY sequence LIMIT ?",
		threadID, after, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanEvents(rows, t.tx.QueryRow)
}
func (t *Tx) IsEmpty() (bool, error) {
	var occupied bool
	err := t.tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM records) OR EXISTS(SELECT 1 FROM events) OR EXISTS(SELECT 1 FROM receipts) OR EXISTS(SELECT 1 FROM outbox)`).Scan(&occupied)
	return !occupied, err
}
func (t *Tx) Emit(threadID, kind string, body Object) (int64, error) {
	raw, err := encode(body)
	if err != nil {
		return 0, err
	}
	r, err := t.tx.Exec("INSERT INTO events(thread_id,kind,body) VALUES(?,?,?)", threadID, kind, raw)
	if err != nil {
		return 0, err
	}
	t.sequence, err = r.LastInsertId()
	t.changed = true
	return t.sequence, err
}
func (t *Tx) Enqueue(id, kind string, payload Object) error {
	raw, err := encode(payload)
	if err != nil {
		return err
	}
	_, err = t.tx.Exec("INSERT INTO outbox(id,kind,payload,status,created_at) VALUES(?,?,?,'pending',?)", id, kind, raw, time.Now().UTC().Format(time.RFC3339Nano))
	if err == nil {
		t.changed = true
	}
	return err
}

// Restart replaces the active provider process and cannot overlap native steering.
func (t *Tx) RestartPending(runID string) (bool, error) {
	var pending bool
	err := t.tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM outbox WHERE kind='restart' AND status IN ('pending','working') AND json_extract(payload,'$.runId')=?)`, runID).Scan(&pending)
	return pending, err
}

func (t *Tx) CompleteEffect(id string) error {
	_, err := t.tx.Exec("UPDATE outbox SET status='completed' WHERE id=?", id)
	return err
}

func (s *Store) View(ctx context.Context, fn func(*Tx) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	t := &Tx{tx: tx}
	if err = tx.QueryRow("SELECT COALESCE(MAX(sequence),0) FROM events").Scan(&t.sequence); err != nil {
		return err
	}
	if err = fn(t); err != nil {
		return err
	}
	return tx.Commit()
}

var errDraining = errors.New("store is draining")

// Check and freeze under the same lock as Update and ClaimEffect. Workers may
// already hold a stale outbox snapshot, including a due limit-resume timer.
func (s *Store) TryDrain(ctx context.Context) (func(), error) {
	if !s.mu.TryLock() {
		return nil, errors.New("store is busy")
	}
	defer s.mu.Unlock()
	if s.draining {
		return nil, errDraining
	}
	// Stop leaves the pending effect intact for explicit queue resume. Only
	// matched pairs are idle. IS NOT and json_type keep missing fields, nulls
	// and numeric 1 (which ->> returns for true) from passing as a hold.
	var busy bool
	err := s.db.QueryRowContext(ctx, `WITH unfinished AS MATERIALIZED (
		SELECT records.id AS thread_id, r.value->>'id' AS run_id,
			r.type = 'object' AND r.value->>'status' = 'queued'
			AND json_type(r.value, '$.queueHeld') = 'true'
			AND trim(records.id) <> '' AND body->'thread'->>'id' IS +records.id
			AND r.value->>'threadId' IS +records.id
			AND json_type(r.value, '$.id') = 'text' AND trim(r.value->>'id') <> ''
			AND r.value->>'activeAttemptId' IS NULL
			AND r.value->>'startedAt' IS NULL AND r.value->>'completedAt' IS NULL AS held
		FROM records, json_each(body, '$.runs') AS r
		WHERE kind = 'thread' AND (r.type <> 'object' OR
			coalesce(r.value->>'status', '') NOT IN ('completed','failed','interrupted','cancelled','rolled_back'))
	), effects AS (SELECT * FROM outbox WHERE status <> 'completed')
	SELECT EXISTS (
		SELECT 1 FROM unfinished AS u FULL JOIN effects AS e ON e.id = u.run_id
		WHERE u.held IS NOT 1 OR e.status IS NOT 'pending' OR e.kind IS NOT 'run'
			OR NOT json_valid(e.payload) OR e.payload->>'runId' IS NOT u.run_id OR e.payload->>'threadId' IS NOT +u.thread_id
	) OR EXISTS (SELECT 1 FROM unfinished GROUP BY run_id HAVING count(*) > 1)
	OR EXISTS (SELECT 1 FROM records WHERE kind = 'thread' AND (
		NOT json_valid(body) OR json_type(body) IS NOT 'object' OR
		json_type(body, '$.runs') <> 'array' OR json_type(body, '$.attempts') <> 'array' OR
		json_type(body, '$.runtimeRequests') <> 'array' OR
		EXISTS (SELECT 1 FROM json_each(body, '$.attempts') AS a
			WHERE a.type <> 'object' OR coalesce(a.value->>'status', '') NOT IN
				('completed','interrupted','failed','cancelled','superseded')) OR
		EXISTS (SELECT 1 FROM json_each(body, '$.runtimeRequests') AS q
			WHERE q.type <> 'object' OR coalesce(q.value->>'status', '') NOT IN ('resolved','expired','cancelled'))
	))`).Scan(&busy)
	if err != nil {
		return nil, err
	}
	if busy {
		return nil, errors.New("unfinished runs, requests or effects")
	}
	s.draining = true
	return func() {
		s.mu.Lock()
		s.draining = false
		s.mu.Unlock()
	}, nil
}

// The command receipt and durable effects commit with the projection before listeners wake.
func (s *Store) Update(ctx context.Context, commandID string, command any, fn func(*Tx) (any, error)) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.draining {
		return nil, errDraining
	}
	raw, err := encode(command)
	if err != nil {
		return nil, err
	}
	digestBytes := sha256.Sum256([]byte(raw))
	digest := hex.EncodeToString(digestBytes[:])
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if commandID != "" {
		var oldDigest, result string
		err = tx.QueryRow("SELECT digest,result FROM receipts WHERE id=?", commandID).Scan(&oldDigest, &result)
		if err == nil {
			if oldDigest != digest {
				return nil, ErrReceiptConflict
			}
			var value any
			if err = json.Unmarshal([]byte(result), &value); err != nil {
				return nil, err
			}
			return value, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	t := &Tx{tx: tx}
	if err = tx.QueryRow("SELECT COALESCE(MAX(sequence),0) FROM events").Scan(&t.sequence); err != nil {
		return nil, err
	}
	result, err := fn(t)
	if err != nil {
		return nil, err
	}
	if commandID != "" {
		rawResult, e := encode(result)
		if e != nil {
			return nil, e
		}
		if _, err = tx.Exec("INSERT INTO receipts(id,digest,result) VALUES(?,?,?)", commandID, digest, rawResult); err != nil {
			return nil, err
		}
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	if t.changed {
		for c := range s.listeners {
			select {
			case c <- struct{}{}:
			default:
			}
		}
	}
	return result, nil
}

func (s *Store) Events(ctx context.Context, after int64, threadID string, limit int) ([]Event, error) {
	if limit < 1 || limit > 4096 {
		limit = 512
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	query := "SELECT sequence,thread_id,kind,body FROM events WHERE sequence>?"
	args := []any{after}
	if threadID != "" {
		query += " AND thread_id=?"
		args = append(args, threadID)
	}
	query += " ORDER BY sequence LIMIT ?"
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanEvents(rows, s.db.QueryRow)
}

type Effect struct {
	ID      string
	Kind    string
	Payload Object
	Status  string
}

func (s *Store) Effects(ctx context.Context) ([]Effect, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.QueryContext(ctx, "SELECT id,kind,payload,status FROM outbox WHERE status IN ('pending','working') ORDER BY rowid")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Effect{}
	for rows.Next() {
		var e Effect
		var raw string
		if err = rows.Scan(&e.ID, &e.Kind, &raw, &e.Status); err != nil {
			return nil, err
		}
		e.Payload, err = decode(raw)
		if err != nil {
			return nil, fmt.Errorf("effect %s: %w", e.ID, err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) ClaimEffect(ctx context.Context, id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.draining {
		return false, errDraining
	}
	r, err := s.db.ExecContext(ctx, "UPDATE outbox SET status='working' WHERE id=? AND status='pending'", id)
	if err != nil {
		return false, err
	}
	n, err := r.RowsAffected()
	return n == 1, err
}
