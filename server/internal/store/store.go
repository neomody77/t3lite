package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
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
	db            *sql.DB
	mu            sync.Mutex
	listeners     map[chan struct{}]string
	onPutThread   func(*Tx, string, any, int) error
	threadRev     map[string]uint64
	nextRev       uint64
	closed        bool
	draining      bool
	corruptErr    error
	handoffResume chan struct{}
	registering   map[string]bool
}

type Tx struct {
	tx              *sql.Tx
	store           *Store
	sequence        int64
	changed         bool
	touchedThreads  map[string]struct{}
	emittedThreads  map[string]struct{}
	settledControls []string
	onPutThread     func(*Tx, string, any, int) error
}

func (s *Store) SetThreadShellWriter(fn func(*Tx, string, any, int) error) {
	s.mu.Lock()
	s.onPutThread = fn
	s.mu.Unlock()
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
		"PRAGMA busy_timeout=10000", "PRAGMA journal_mode=WAL", "PRAGMA synchronous=NORMAL", "PRAGMA foreign_keys=ON",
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
	if err = initSplitSchema(db); err != nil {
		db.Close()
		return nil, err
	}
	if err = os.Chmod(file, 0600); err != nil {
		db.Close()
		return nil, err
	}
	dbSize := fileSizeOrZero(file)
	walSize := fileSizeOrZero(file + "-wal")
	log.Printf("store: opened %s (db=%d bytes, wal=%d bytes)", file, dbSize, walSize)
	return &Store{db: db, listeners: make(map[chan struct{}]string), threadRev: make(map[string]uint64), nextRev: 1}, nil
}

func fileSizeOrZero(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.Size()
}

// IsSQLiteCorrupt reports whether err indicates SQLite database corruption.
func IsSQLiteCorrupt(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "sqlite_corrupt") ||
		strings.Contains(msg, "database disk image is malformed")
}

// RecordCorruption latches the first SQLite corruption error observed on this store.
func (s *Store) RecordCorruption(err error) bool {
	if !IsSQLiteCorrupt(err) {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.corruptErr == nil {
		s.corruptErr = err
		log.Printf("store: latched corruption error: %v", err)
	}
	return true
}

// CorruptError returns the latched SQLite corruption error, if any.
func (s *Store) CorruptError() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.corruptErr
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
	return s.SubscribeThread("")
}

// SubscribeThread limits wakeups to committed domain events for one thread.
// An empty ID retains the all-changes subscription used by shell and workers.
func (s *Store) SubscribeThread(threadID string) (<-chan struct{}, func()) {
	c := make(chan struct{}, 1)
	s.mu.Lock()
	if s.closed {
		close(c)
	} else {
		s.listeners[c] = threadID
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
	v, err := decode(raw)
	if err != nil {
		return nil, err
	}
	if kind == "thread" {
		if err = t.attachThreadSplit(id, v); err != nil {
			return nil, err
		}
	}
	return v, nil
}

// ThreadBytes avoids materializing a full SQLite TEXT string before decoding
// multi-megabyte thread JSON outside the read transaction. For split threads it
// assembles JSON bytes directly from row payloads without decode+re-marshal.
func (t *Tx) ThreadBytes(id string) ([]byte, error) {
	split, hasItems, hasVisible, err := t.isThreadSplit(id)
	if err != nil {
		return nil, err
	}
	if split {
		return t.assembleThreadSplitBytes(id, hasItems, hasVisible)
	}
	var raw []byte
	err = t.tx.QueryRow("SELECT CAST(body AS BLOB) FROM records WHERE kind='thread' AND id=?", id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return raw, err
}

func (t *Tx) GetRaw(kind, id string) (string, error) {
	if kind == "thread" {
		split, hasItems, hasVisible, err := t.isThreadSplit(id)
		if err != nil {
			return "", err
		}
		if split {
			b, err := t.assembleThreadSplitBytes(id, hasItems, hasVisible)
			if err != nil {
				return "", err
			}
			return string(b), nil
		}
	}
	var raw string
	err := t.tx.QueryRow("SELECT body FROM records WHERE kind=? AND id=?", kind, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	return raw, nil
}

func (t *Tx) Has(kind, id string) (bool, error) {
	var exists bool
	err := t.tx.QueryRow("SELECT EXISTS(SELECT 1 FROM records WHERE kind=? AND id=?)", kind, id).Scan(&exists)
	return exists, err
}

func (t *Tx) touchThreadRevision(id string) {
	if t.store == nil || id == "" {
		return
	}
	if t.touchedThreads == nil {
		t.touchedThreads = make(map[string]struct{})
	}
	t.touchedThreads[id] = struct{}{}
	t.store.nextRev++
	t.store.threadRev[id] = t.store.nextRev
}

func (t *Tx) ThreadRevision(id string) uint64 {
	if t.store == nil || id == "" {
		return 0
	}
	if rev := t.store.threadRev[id]; rev != 0 {
		return rev
	}
	t.store.nextRev++
	t.store.threadRev[id] = t.store.nextRev
	return t.store.nextRev
}
func (t *Tx) List(kind string) ([]Object, error) {
	rows, err := t.tx.Query("SELECT id, body FROM records WHERE kind=? ORDER BY id", kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type entry struct {
		id  string
		obj Object
	}
	entries := []entry{}
	for rows.Next() {
		var id, raw string
		if err = rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		v, e := decode(raw)
		if e != nil {
			return nil, e
		}
		entries = append(entries, entry{id: id, obj: v})
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	out := make([]Object, len(entries))
	for i, e := range entries {
		if kind == "thread" {
			if err = t.attachThreadSplit(e.id, e.obj); err != nil {
				return nil, err
			}
		}
		out[i] = e.obj
	}
	return out, nil
}

// Fork transfers belong to the child, so the parent projection cannot enumerate its side chats.
func (t *Tx) SideChatIDs(parent string) ([]string, error) {
	var missingShell bool
	err := t.tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM records r WHERE r.kind='thread' AND NOT EXISTS(SELECT 1 FROM records s WHERE s.kind='thread_shell' AND s.id=r.id))`).Scan(&missingShell)
	if err != nil {
		return nil, err
	}
	query := `SELECT id FROM records WHERE kind='thread_shell'
		AND json_extract(body, '$.shell.lineage.sideChat') IS 1
		AND json_extract(body, '$.shell.lineage.parentThreadId') = ?
		AND json_extract(body, '$.deletedAt') IS NULL ORDER BY id`
	if missingShell {
		query = `SELECT id FROM records WHERE kind='thread'
			AND json_extract(body, '$.thread.lineage.sideChat') IS 1
			AND json_extract(body, '$.thread.lineage.parentThreadId') = ?
			AND json_extract(body, '$.thread.deletedAt') IS NULL ORDER BY id`
	}
	rows, err := t.tx.Query(query, parent)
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

func (t *Tx) ListIDs(kind string) ([]string, error) {
	rows, err := t.tx.Query("SELECT id FROM records WHERE kind=? ORDER BY id", kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (t *Tx) ListMap(kind string) (map[string]Object, error) {
	rows, err := t.tx.Query("SELECT id, body FROM records WHERE kind=?", kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]Object{}
	for rows.Next() {
		var id, raw string
		if err = rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		v, e := decode(raw)
		if e != nil {
			return nil, e
		}
		out[id] = v
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if kind == "thread" {
		for id, v := range out {
			if err = t.attachThreadSplit(id, v); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

func (t *Tx) Put(kind, id string, value any) error {
	if kind == "thread" {
		origLen, handled, err := t.putThreadSplit(id, value)
		if err != nil {
			return err
		}
		if handled {
			t.changed = true
			t.touchThreadRevision(id)
			if t.onPutThread != nil {
				return t.onPutThread(t, id, value, origLen)
			}
			return nil
		}
	}
	body, err := encode(value)
	if err != nil {
		return err
	}
	_, err = t.tx.Exec("INSERT INTO records(kind,id,body) VALUES(?,?,?) ON CONFLICT(kind,id) DO UPDATE SET body=excluded.body", kind, id, body)
	if err != nil {
		return err
	}
	t.changed = true
	if kind == "thread" {
		t.touchThreadRevision(id)
		if t.onPutThread != nil {
			return t.onPutThread(t, id, value, len(body))
		}
	}
	return nil
}
func (t *Tx) Delete(kind, id string) error {
	_, err := t.tx.Exec("DELETE FROM records WHERE kind=? AND id=?", kind, id)
	if err != nil {
		return err
	}
	t.changed = true
	if kind == "thread" {
		t.touchThreadRevision(id)
		if err = t.deleteThreadSplit(id); err != nil {
			return err
		}
		_, err = t.tx.Exec("DELETE FROM records WHERE kind='thread_shell' AND id=?", id)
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
	var minSeq int64
	if err := t.tx.QueryRow("SELECT COALESCE(MIN(sequence), 0) FROM events").Scan(&minSeq); err != nil {
		return false, err
	}
	if minSeq > 1 && after < minSeq-1 {
		return false, nil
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

// RetainsCursor checks the pruned prefix in the same read transaction as the events.
func (t *Tx) RetainsCursor(after int64) (bool, error) {
	if after == t.sequence {
		return true, nil
	}
	if after < 0 || after > t.sequence {
		return false, nil
	}
	var first int64
	err := t.tx.QueryRow("SELECT COALESCE(MIN(sequence), 0) FROM events").Scan(&first)
	return after >= first-1, err
}

// ThreadReplayStats checks whether thread domain replay from after fits within maxEvents and maxRawBytes.
func (t *Tx) ThreadReplayStats(threadID string, after int64, maxEvents int, maxRawBytes int64) (bool, error) {
	if threadID == "" || after < 0 || after > t.sequence || maxEvents < 0 || maxRawBytes < 0 {
		return false, nil
	}
	if after == t.sequence {
		return true, nil
	}
	ok, err := t.RetainsCursor(after)
	if err != nil || !ok {
		return false, err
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

// ThreadDeletion recovers the tombstone when a pruned prefix prevents replay
// and the deleted thread can no longer supply a replacement snapshot.
func (t *Tx) ThreadDeletion(threadID string, after int64) ([]Event, error) {
	rows, err := t.tx.Query(
		"SELECT sequence,thread_id,kind,body FROM events WHERE thread_id=? AND kind='domain' AND sequence>? AND json_extract(body,'$.type')='thread.deleted' ORDER BY sequence DESC LIMIT 1", threadID, after)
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
	if kind == "domain" {
		if t.emittedThreads == nil {
			t.emittedThreads = make(map[string]struct{})
		}
		t.emittedThreads[threadID] = struct{}{}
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
	if err == nil && t.store != nil && t.store.registering[id] {
		t.settledControls = append(t.settledControls, id)
	}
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
	t := &Tx{tx: tx, store: s}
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
		WHERE kind = 'thread'
			AND json_type(body, '$.runs') = 'array'
			AND json_array_length(body, '$.runs') > 0
			AND (r.type <> 'object' OR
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
		(json_array_length(body, '$.attempts') > 0 AND EXISTS (SELECT 1 FROM json_each(body, '$.attempts') AS a
			WHERE a.type <> 'object' OR coalesce(a.value->>'status', '') NOT IN
				('completed','interrupted','failed','cancelled','superseded'))) OR
		(json_array_length(body, '$.runtimeRequests') > 0 AND EXISTS (SELECT 1 FROM json_each(body, '$.runtimeRequests') AS q
			WHERE q.type <> 'object' OR coalesce(q.value->>'status', '') NOT IN ('resolved','expired','cancelled')))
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

// TryDrainForHandoff freezes writes while allowing detached working runs and
// runner-owned control receipts to survive worker replacement. A pending
// detach may already have retired its run, leaving no owner to cancel on restart.
func (s *Store) TryDrainForHandoff(ctx context.Context) (func(), error) {
	if !s.mu.TryLock() {
		return nil, errors.New("store is busy")
	}
	defer s.mu.Unlock()
	if s.draining {
		return nil, errDraining
	}
	if len(s.registering) != 0 {
		return nil, errors.New("runner control registration in progress")
	}
	var busy bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM outbox WHERE (status = 'working' AND kind NOT IN ('run','steer','respond')) OR (status = 'pending' AND kind = 'detach'))`).Scan(&busy)
	if err != nil {
		return nil, err
	}
	if busy {
		return nil, errors.New("control effect is still in flight")
	}
	s.handoffResume = make(chan struct{})
	s.draining = true
	return sync.OnceFunc(func() {
		s.mu.Lock()
		s.draining = false
		close(s.handoffResume)
		s.handoffResume = nil
		s.mu.Unlock()
	}), nil
}

// SettleControl retries only the local receipt transaction if an upgrade rolls
// back. The provider call itself must never be repeated.
func (s *Store) SettleControl(ctx context.Context, settle func() error) error {
	for {
		err := settle()
		if !errors.Is(err, errDraining) {
			return err
		}
		s.mu.Lock()
		resume, draining := s.handoffResume, s.draining
		s.mu.Unlock()
		if !draining {
			continue
		}
		if resume == nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-resume:
		}
	}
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
	t := &Tx{tx: tx, store: s, onPutThread: s.onPutThread}
	committed := false
	defer func() {
		if !committed && len(t.touchedThreads) > 0 {
			for id := range t.touchedThreads {
				s.nextRev++
				s.threadRev[id] = s.nextRev
			}
		}
	}()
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
	committed = true
	for _, id := range t.settledControls {
		delete(s.registering, id)
	}
	if t.changed {
		for c, id := range s.listeners {
			if _, ok := t.emittedThreads[id]; id != "" && !ok {
				continue
			}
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
	var kind string
	err := s.db.QueryRowContext(ctx, "UPDATE outbox SET status='working' WHERE id=? AND status='pending' RETURNING kind", id).Scan(&kind)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// Fence the gap between claiming and writing to the runner. A restart
	// never resends a working effect, so only this process can race the write.
	if kind == "steer" || kind == "respond" {
		if s.registering == nil {
			s.registering = make(map[string]bool)
		}
		s.registering[id] = true
	}
	return true, nil
}

// ControlRegistered is called after the runner has installed a queryable
// receipt, before the provider has necessarily submitted or accepted input.
func (s *Store) ControlRegistered(id string) {
	s.mu.Lock()
	delete(s.registering, id)
	s.mu.Unlock()
}

func (s *Store) PruneEvents(ctx context.Context, retain int64, maxDelete int) (int64, error) {
	if retain < 256 {
		retain = 256
	}
	if maxDelete <= 0 {
		maxDelete = 200
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.draining {
		return 0, nil
	}
	var minSeq, maxSeq int64
	if err := s.db.QueryRowContext(ctx, "SELECT COALESCE(MIN(sequence), 0), COALESCE(MAX(sequence), 0) FROM events").Scan(&minSeq, &maxSeq); err != nil {
		return 0, err
	}
	cutoff := maxSeq - retain
	if minSeq == 0 || cutoff <= 0 || minSeq > cutoff {
		return 0, nil
	}
	res, err := s.db.ExecContext(ctx,
		"DELETE FROM events WHERE sequence IN (SELECT sequence FROM events WHERE sequence <= ? ORDER BY sequence LIMIT ?)",
		cutoff, maxDelete,
	)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
