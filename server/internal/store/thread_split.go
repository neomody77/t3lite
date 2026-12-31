package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
)

const splitSchemaSQL = `
CREATE TABLE IF NOT EXISTS thread_split_meta(
	thread_id TEXT PRIMARY KEY,
	has_turn_items INTEGER NOT NULL,
	has_visible_items INTEGER NOT NULL,
	item_count INTEGER NOT NULL,
	visible_count INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS thread_turn_items(
	thread_id TEXT NOT NULL,
	item_id TEXT NOT NULL,
	ord INTEGER NOT NULL,
	digest TEXT NOT NULL,
	body TEXT NOT NULL,
	PRIMARY KEY(thread_id, item_id)
);
CREATE INDEX IF NOT EXISTS thread_turn_items_ord ON thread_turn_items(thread_id, ord);
CREATE TABLE IF NOT EXISTS thread_visible_items(
	thread_id TEXT NOT NULL,
	position INTEGER NOT NULL,
	is_ref INTEGER NOT NULL,
	visibility TEXT NOT NULL,
	source_thread_id TEXT NOT NULL,
	source_item_id TEXT NOT NULL,
	digest TEXT NOT NULL,
	item_json TEXT,
	PRIMARY KEY(thread_id, position)
);
`

func initSplitSchema(db *sql.DB) error {
	if _, err := db.Exec(splitSchemaSQL); err != nil {
		return err
	}
	return initThreadEntitiesSchema(db)
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:16])
}

type splitItemMeta struct {
	ord    int
	digest string
}

type splitVisibleMeta struct {
	digest string
}

func extractObjectSlice(v any) ([]any, bool) {
	switch s := v.(type) {
	case []any:
		return s, true
	case []Object:
		out := make([]any, len(s))
		for i, item := range s {
			out[i] = item
		}
		return out, true
	default:
		return nil, false
	}
}

func asObjectMap(v any) (Object, bool) {
	switch m := v.(type) {
	case Object:
		return m, true
	default:
		return nil, false
	}
}

func canSplitThread(obj Object) (items []any, hasItems bool, visible []any, hasVisible bool, ok bool) {
	rawItems, hasItems := obj["turnItems"]
	rawVisible, hasVisible := obj["visibleTurnItems"]
	if !hasItems && !hasVisible {
		return nil, false, nil, false, false
	}
	if hasItems {
		if rawItems == nil {
			// Leave null turnItems inline to preserve exact JSON representation.
			return nil, false, nil, false, false
		}
		var sliceOK bool
		items, sliceOK = extractObjectSlice(rawItems)
		if !sliceOK {
			return nil, false, nil, false, false
		}
		seen := make(map[string]struct{}, len(items))
		for _, el := range items {
			m, mOK := asObjectMap(el)
			if !mOK {
				return nil, false, nil, false, false
			}
			id, idOK := m["id"].(string)
			if !idOK || id == "" {
				return nil, false, nil, false, false
			}
			if _, dup := seen[id]; dup {
				return nil, false, nil, false, false
			}
			seen[id] = struct{}{}
		}
	}
	if hasVisible {
		if rawVisible == nil {
			return nil, false, nil, false, false
		}
		var sliceOK bool
		visible, sliceOK = extractObjectSlice(rawVisible)
		if !sliceOK {
			return nil, false, nil, false, false
		}
	}
	return items, hasItems, visible, hasVisible, true
}

func isStandardVisibleRefRow(row Object) (position int, visibility, sourceThreadID, sourceItemID string, itemVal any, ok bool) {
	if len(row) != 5 {
		return 0, "", "", "", nil, false
	}
	posRaw, hasPos := row["position"]
	visRaw, hasVis := row["visibility"]
	srcThreadRaw, hasSrcThread := row["sourceThreadId"]
	srcItemRaw, hasSrcItem := row["sourceItemId"]
	itemVal, hasItem := row["item"]
	if !hasPos || !hasVis || !hasSrcThread || !hasSrcItem || !hasItem {
		return 0, "", "", "", nil, false
	}
	switch p := posRaw.(type) {
	case int:
		position = p
	case int64:
		position = int(p)
	case float64:
		if float64(int(p)) != p {
			return 0, "", "", "", nil, false
		}
		position = int(p)
	default:
		return 0, "", "", "", nil, false
	}
	var ok1, ok2, ok3 bool
	visibility, ok1 = visRaw.(string)
	sourceThreadID, ok2 = srcThreadRaw.(string)
	sourceItemID, ok3 = srcItemRaw.(string)
	if !ok1 || !ok2 || !ok3 || sourceItemID == "" {
		return 0, "", "", "", nil, false
	}
	return position, visibility, sourceThreadID, sourceItemID, itemVal, true
}

// putThreadSplit writes a thread projection split across records (skeleton),
// thread_turn_items (one row per item, digest-diffed), and thread_visible_items
// (deduplicating local visibleTurnItems rows as references when identical).
// Returns (skeletonBytes, handled, err).
func (t *Tx) putThreadSplit(id string, value any) (int, bool, error) {
	obj, ok := asObjectMap(value)
	if !ok {
		return 0, false, nil
	}
	items, hasItems, visible, hasVisible, splittable := canSplitThread(obj)
	if !splittable {
		// If it was previously split, clean up stale split rows so inline wins cleanly.
		if err := t.deleteThreadSplit(id); err != nil {
			return 0, false, err
		}
		return 0, false, nil
	}

	skeleton := make(Object, len(obj))
	for k, v := range obj {
		if k == "turnItems" || k == "visibleTurnItems" {
			continue
		}
		skeleton[k] = v
	}
	if err := t.extractAndSyncThreadEntities(id, obj, skeleton); err != nil {
		return 0, false, err
	}
	skeletonBody, err := encode(skeleton)
	if err != nil {
		return 0, false, err
	}
	if _, err = t.tx.Exec(
		"INSERT INTO records(kind,id,body) VALUES('thread',?,?) ON CONFLICT(kind,id) DO UPDATE SET body=excluded.body",
		id, skeletonBody,
	); err != nil {
		return 0, false, err
	}

	// Build digest index of turnItems for both incremental upsert and visible ref dedup.
	var itemBytesByID map[string][]byte
	var itemPtrByID map[string]uintptr
	if hasVisible {
		itemBytesByID = make(map[string][]byte, len(items))
		itemPtrByID = make(map[string]uintptr, len(items))
	}
	if hasItems {
		existing := make(map[string]splitItemMeta, len(items))
		rows, qErr := t.tx.Query("SELECT item_id, ord, digest FROM thread_turn_items WHERE thread_id=?", id)
		if qErr != nil {
			return 0, false, qErr
		}
		for rows.Next() {
			var itemID string
			var meta splitItemMeta
			if err = rows.Scan(&itemID, &meta.ord, &meta.digest); err != nil {
				rows.Close()
				return 0, false, err
			}
			existing[itemID] = meta
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return 0, false, err
		}
		rows.Close()

		var upsertStmt *sql.Stmt
		defer func() {
			if upsertStmt != nil {
				_ = upsertStmt.Close()
			}
		}()

		for ord, el := range items {
			m := el.(Object)
			itemID := m["id"].(string)
			b, mErr := json.Marshal(m)
			if mErr != nil {
				return 0, false, mErr
			}
			if hasVisible {
				itemBytesByID[itemID] = b
				itemPtrByID[itemID] = reflect.ValueOf(m).Pointer()
			}
			digest := sha256Hex(b)
			if prev, found := existing[itemID]; found {
				delete(existing, itemID)
				if prev.ord == ord && prev.digest == digest {
					continue
				}
			}
			if upsertStmt == nil {
				upsertStmt, err = t.tx.Prepare(`
					INSERT INTO thread_turn_items(thread_id,item_id,ord,digest,body)
					VALUES(?,?,?,?,?)
					ON CONFLICT(thread_id,item_id) DO UPDATE SET
						ord=excluded.ord,
						digest=excluded.digest,
						body=excluded.body
				`)
				if err != nil {
					return 0, false, err
				}
			}
			if _, err = upsertStmt.Exec(id, itemID, ord, digest, string(b)); err != nil {
				return 0, false, err
			}
		}

		if len(existing) > 0 {
			delStmt, dErr := t.tx.Prepare("DELETE FROM thread_turn_items WHERE thread_id=? AND item_id=?")
			if dErr != nil {
				return 0, false, dErr
			}
			defer delStmt.Close()
			for itemID := range existing {
				if _, err = delStmt.Exec(id, itemID); err != nil {
					return 0, false, err
				}
			}
		}
	} else {
		if _, err = t.tx.Exec("DELETE FROM thread_turn_items WHERE thread_id=?", id); err != nil {
			return 0, false, err
		}
	}

	if hasVisible {
		existingVis := make(map[int]splitVisibleMeta, len(visible))
		rows, qErr := t.tx.Query("SELECT position, digest FROM thread_visible_items WHERE thread_id=?", id)
		if qErr != nil {
			return 0, false, qErr
		}
		for rows.Next() {
			var pos int
			var meta splitVisibleMeta
			if err = rows.Scan(&pos, &meta.digest); err != nil {
				rows.Close()
				return 0, false, err
			}
			existingVis[pos] = meta
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return 0, false, err
		}
		rows.Close()

		var visStmt *sql.Stmt
		defer func() {
			if visStmt != nil {
				_ = visStmt.Close()
			}
		}()

		for idx, el := range visible {
			pos := idx
			isRef := 0
			visibility := ""
			sourceThreadID := ""
			sourceItemID := ""
			var itemJSON any
			var digestInput []byte

			if rowObj, rowOK := asObjectMap(el); rowOK {
				if p, vis, stID, siID, itemVal, stdOK := isStandardVisibleRefRow(rowObj); stdOK && p == idx {
					pos = p
					visibility = vis
					sourceThreadID = stID
					sourceItemID = siID
					if hasItems && vis == "local" && stID == id {
						if refBytes, found := itemBytesByID[siID]; found {
							samePtr := false
							if candObj, ok := asObjectMap(itemVal); ok && candObj != nil {
								samePtr = reflect.ValueOf(candObj).Pointer() == itemPtrByID[siID]
							}
							if samePtr {
								isRef = 1
								itemJSON = nil
								digestInput = []byte(fmt.Sprintf("ref:%d:%s:%s:%s", pos, vis, stID, siID))
							} else if candBytes, cErr := json.Marshal(itemVal); cErr == nil && bytes.Equal(refBytes, candBytes) {
								isRef = 1
								itemJSON = nil
								digestInput = []byte(fmt.Sprintf("ref:%d:%s:%s:%s", pos, vis, stID, siID))
							}
						}
					}
				}
			}

			if isRef == 0 {
				b, mErr := json.Marshal(el)
				if mErr != nil {
					return 0, false, mErr
				}
				itemJSON = string(b)
				digestInput = b
			}

			digest := sha256Hex(digestInput)
			if prev, found := existingVis[pos]; found {
				delete(existingVis, pos)
				if prev.digest == digest {
					continue
				}
			}
			if visStmt == nil {
				visStmt, err = t.tx.Prepare(`
					INSERT INTO thread_visible_items(thread_id,position,is_ref,visibility,source_thread_id,source_item_id,digest,item_json)
					VALUES(?,?,?,?,?,?,?,?)
					ON CONFLICT(thread_id,position) DO UPDATE SET
						is_ref=excluded.is_ref,
						visibility=excluded.visibility,
						source_thread_id=excluded.source_thread_id,
						source_item_id=excluded.source_item_id,
						digest=excluded.digest,
						item_json=excluded.item_json
				`)
				if err != nil {
					return 0, false, err
				}
			}
			if _, err = visStmt.Exec(id, pos, isRef, visibility, sourceThreadID, sourceItemID, digest, itemJSON); err != nil {
				return 0, false, err
			}
		}

		if len(existingVis) > 0 {
			delStmt, dErr := t.tx.Prepare("DELETE FROM thread_visible_items WHERE thread_id=? AND position=?")
			if dErr != nil {
				return 0, false, dErr
			}
			defer delStmt.Close()
			for pos := range existingVis {
				if _, err = delStmt.Exec(id, pos); err != nil {
					return 0, false, err
				}
			}
		}
	} else {
		if _, err = t.tx.Exec("DELETE FROM thread_visible_items WHERE thread_id=?", id); err != nil {
			return 0, false, err
		}
	}

	hasItemsInt := 0
	if hasItems {
		hasItemsInt = 1
	}
	hasVisibleInt := 0
	if hasVisible {
		hasVisibleInt = 1
	}
	if _, err = t.tx.Exec(`
		INSERT INTO thread_split_meta(thread_id,has_turn_items,has_visible_items,item_count,visible_count)
		VALUES(?,?,?,?,?)
		ON CONFLICT(thread_id) DO UPDATE SET
			has_turn_items=excluded.has_turn_items,
			has_visible_items=excluded.has_visible_items,
			item_count=excluded.item_count,
			visible_count=excluded.visible_count
	`, id, hasItemsInt, hasVisibleInt, len(items), len(visible)); err != nil {
		return 0, false, err
	}

	return len(skeletonBody), true, nil
}

func (t *Tx) isThreadSplit(id string) (bool, int, int, error) {
	var hasItems, hasVisible int
	err := t.tx.QueryRow(
		"SELECT has_turn_items, has_visible_items FROM thread_split_meta WHERE thread_id=?",
		id,
	).Scan(&hasItems, &hasVisible)
	if errors.Is(err, sql.ErrNoRows) {
		return false, 0, 0, nil
	}
	if err != nil {
		return false, 0, 0, err
	}
	return true, hasItems, hasVisible, nil
}

// GetThreadBase decodes only records.body for a thread without reassembling
// split turnItems/visibleTurnItems rows. It returns split=true when the thread
// stores turn items in thread_split_* tables.
func (t *Tx) GetThreadBase(id string) (Object, bool, error) {
	var raw string
	err := t.tx.QueryRow("SELECT body FROM records WHERE kind='thread' AND id=?", id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, ErrNotFound
	}
	if err != nil {
		return nil, false, err
	}
	v, err := decode(raw)
	if err != nil {
		return nil, false, err
	}
	split, _, _, err := t.isThreadSplit(id)
	if err != nil {
		return nil, false, err
	}
	return v, split, nil
}

// PutThreadBase updates records.body for an already-split thread without
// scanning or rewriting thread_turn_items / thread_visible_items.
func (t *Tx) PutThreadBase(id string, obj Object) error {
	splitCols, err := t.splitEntityCollectionSet(id)
	if err != nil {
		return err
	}
	clean := make(Object, len(obj))
	for k, v := range obj {
		if k == "turnItems" || k == "visibleTurnItems" {
			continue
		}
		if _, isSplitCol := splitCols[k]; isSplitCol {
			continue
		}
		clean[k] = v
	}
	raw, err := encode(clean)
	if err != nil {
		return err
	}
	if _, err = t.tx.Exec(`
		INSERT INTO records(kind,id,body) VALUES('thread',?,?)
		ON CONFLICT(kind,id) DO UPDATE SET body=excluded.body
	`, id, raw); err != nil {
		return err
	}
	t.changed = true
	t.touchThreadRevision(id)
	return t.syncThreadShellFromBase(id, clean)
}

var shellBaseThreadFields = []string{
	"lastVisitedAt",
	"settledAt",
	"settledOverride",
	"snoozedUntil",
	"archivedAt",
	"deletedAt",
	"pinnedAt",
	"pinnedOrder",
	"activeOrder",
	"title",
	"titleRenamed",
	"tags",
	"updatedAt",
	"modelSelection",
	"providerInstanceId",
	"runtimeMode",
	"interactionMode",
	"branch",
	"worktreePath",
	"limitRecovery",
}

func (t *Tx) syncThreadShellFromBase(id string, clean Object) error {
	var rawShell string
	err := t.tx.QueryRow("SELECT body FROM records WHERE kind='thread_shell' AND id=?", id).Scan(&rawShell)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	record, err := decode(rawShell)
	if err != nil {
		return err
	}
	shell, ok := record["shell"].(Object)
	if !ok || shell == nil {
		return nil
	}
	thread, ok := clean["thread"].(Object)
	if !ok || thread == nil {
		return nil
	}
	for _, field := range shellBaseThreadFields {
		if val, exists := thread[field]; exists {
			shell[field] = val
		}
	}
	record["archivedAt"] = thread["archivedAt"]
	record["deletedAt"] = thread["deletedAt"]
	if runs, ok := extractObjectSlice(clean["runs"]); ok && len(runs) > 0 {
		var latest Object
		latestOrd := -1
		for _, rv := range runs {
			rm, ok := asObjectMap(rv)
			if !ok {
				continue
			}
			ord := 0
			switch ov := rm["ordinal"].(type) {
			case int:
				ord = ov
			case int64:
				ord = int(ov)
			case float64:
				ord = int(ov)
			}
			if ord >= latestOrd {
				latestOrd = ord
				latest = rm
			}
		}
		if latest != nil {
			shell["latestRunRequestedAt"] = latest["requestedAt"]
			shell["latestRunStartedAt"] = latest["startedAt"]
			shell["latestRunCompletedAt"] = latest["completedAt"]
			shell["latestRunStatus"] = latest["status"]
		}
	}
	updated, err := encode(record)
	if err != nil {
		return err
	}
	_, err = t.tx.Exec(
		"INSERT INTO records(kind,id,body) VALUES('thread_shell',?,?) ON CONFLICT(kind,id) DO UPDATE SET body=excluded.body",
		id, updated,
	)
	return err
}

// NextSplitTurnItemOrdinal computes the next turn item ordinal in O(1) using
// the thread_turn_items_ord index without loading historical items.
func (t *Tx) NextSplitTurnItemOrdinal(id string) (int, error) {
	var lastBody sql.NullString
	err := t.tx.QueryRow(
		"SELECT body FROM thread_turn_items WHERE thread_id=? ORDER BY ord DESC LIMIT 1",
		id,
	).Scan(&lastBody)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if !lastBody.Valid || lastBody.String == "" {
		return 0, nil
	}
	var item Object
	if err = json.Unmarshal([]byte(lastBody.String), &item); err != nil {
		return 0, err
	}
	return NextTurnItemOrdinal(Object{"turnItems": []any{item}}), nil
}

// CountSplitPendingSteers counts pending steer turnItems for a run without
// loading the thread's full turnItems history.
func (t *Tx) CountSplitPendingSteers(threadID, runID string) (int, error) {
	var count int
	err := t.tx.QueryRow(`
		SELECT COUNT(*) FROM (
			SELECT body FROM thread_turn_items
			WHERE thread_id=?
			ORDER BY ord DESC
			LIMIT 500
		)
		WHERE json_extract(body,'$.runId')=?
		  AND json_extract(body,'$.status')='pending'
		  AND json_extract(body,'$.inputIntent') IN ('steer','promoted_queued_to_steer')
	`, threadID, runID).Scan(&count)
	return count, err
}

// GetSplitTurnItem reads a single split turnItem row by primary key in O(1).
func (t *Tx) GetSplitTurnItem(id, itemID string) (Object, error) {
	var raw string
	err := t.tx.QueryRow(
		"SELECT body FROM thread_turn_items WHERE thread_id=? AND item_id=?",
		id, itemID,
	).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var item Object
	if err = json.Unmarshal([]byte(raw), &item); err != nil {
		return nil, err
	}
	return item, nil
}

// UpsertSplitTurnItem writes one turn item row in O(1) and optionally appends
// its reference row to thread_visible_items.
func (t *Tx) UpsertSplitTurnItem(id string, item Object, visible bool) error {
	itemID, _ := item["id"].(string)
	if itemID == "" {
		return errors.New("turn item id is required")
	}
	bodyBytes, err := json.Marshal(item)
	if err != nil {
		return err
	}
	digest := sha256Hex(bodyBytes)

	var existingOrd int
	err = t.tx.QueryRow(
		"SELECT ord FROM thread_turn_items WHERE thread_id=? AND item_id=?",
		id, itemID,
	).Scan(&existingOrd)
	isNew := errors.Is(err, sql.ErrNoRows)
	if err != nil && !isNew {
		return err
	}

	var ord int
	if isNew {
		var maxOrd int
		if err = t.tx.QueryRow(
			"SELECT COALESCE(MAX(ord), -1) FROM thread_turn_items WHERE thread_id=?",
			id,
		).Scan(&maxOrd); err != nil {
			return err
		}
		ord = maxOrd + 1
	} else {
		ord = existingOrd
	}

	if _, err = t.tx.Exec(`
		INSERT INTO thread_turn_items(thread_id,item_id,ord,digest,body)
		VALUES(?,?,?,?,?)
		ON CONFLICT(thread_id,item_id) DO UPDATE SET
			digest=excluded.digest,
			body=excluded.body
	`, id, itemID, ord, digest, string(bodyBytes)); err != nil {
		return err
	}

	addedVisible := 0
	if visible && isNew {
		var maxPos int
		if err = t.tx.QueryRow(
			"SELECT COALESCE(MAX(position), -1) FROM thread_visible_items WHERE thread_id=?",
			id,
		).Scan(&maxPos); err != nil {
			return err
		}
		pos := maxPos + 1
		refDigest := sha256Hex([]byte(fmt.Sprintf("ref:%d:%s:%s:%s", pos, "local", id, itemID)))
		if _, err = t.tx.Exec(`
			INSERT INTO thread_visible_items(thread_id,position,is_ref,visibility,source_thread_id,source_item_id,digest,item_json)
			VALUES(?,?,?,?,?,?,?,?)
		`, id, pos, 1, "local", id, itemID, refDigest, nil); err != nil {
			return err
		}
		addedVisible = 1
	}

	addedItem := 0
	if isNew {
		addedItem = 1
	}
	if _, err = t.tx.Exec(`
		UPDATE thread_split_meta
		SET item_count = item_count + ?, visible_count = visible_count + ?
		WHERE thread_id = ?
	`, addedItem, addedVisible, id); err != nil {
		return err
	}
	t.touchThreadRevision(id)
	return nil
}

func (t *Tx) attachThreadSplit(id string, obj Object) error {
	if err := t.attachThreadEntities(id, obj); err != nil {
		return err
	}
	split, hasItems, hasVisible, err := t.isThreadSplit(id)
	if err != nil || !split {
		return err
	}

	var itemByID map[string]Object
	if hasItems == 1 {
		rows, qErr := t.tx.Query(
			"SELECT item_id, body FROM thread_turn_items WHERE thread_id=? ORDER BY ord",
			id,
		)
		if qErr != nil {
			return qErr
		}
		defer rows.Close()
		items := make([]any, 0)
		itemByID = make(map[string]Object)
		for rows.Next() {
			var itemID, raw string
			if err = rows.Scan(&itemID, &raw); err != nil {
				return err
			}
			var m Object
			if err = json.Unmarshal([]byte(raw), &m); err != nil {
				return err
			}
			items = append(items, m)
			itemByID[itemID] = m
		}
		if err = rows.Err(); err != nil {
			return err
		}
		obj["turnItems"] = items
	}

	if hasVisible == 1 {
		rows, qErr := t.tx.Query(
			"SELECT position, is_ref, visibility, source_thread_id, source_item_id, item_json FROM thread_visible_items WHERE thread_id=? ORDER BY position",
			id,
		)
		if qErr != nil {
			return qErr
		}
		defer rows.Close()
		visible := make([]any, 0)
		for rows.Next() {
			var pos, isRef int
			var vis, stID, siID string
			var itemJSON sql.NullString
			if err = rows.Scan(&pos, &isRef, &vis, &stID, &siID, &itemJSON); err != nil {
				return err
			}
			if isRef == 1 {
				refItem, found := itemByID[siID]
				if !found {
					return fmt.Errorf("thread %s visible item %d references missing turn item %s", id, pos, siID)
				}
				visible = append(visible, Object{
					"position":       float64(pos),
					"visibility":     vis,
					"sourceThreadId": stID,
					"sourceItemId":   siID,
					"item":           refItem,
				})
				continue
			}
			if !itemJSON.Valid {
				return fmt.Errorf("thread %s visible item %d has NULL non-ref payload", id, pos)
			}
			var rowVal any
			if err = json.Unmarshal([]byte(itemJSON.String), &rowVal); err != nil {
				return err
			}
			visible = append(visible, rowVal)
		}
		if err = rows.Err(); err != nil {
			return err
		}
		obj["visibleTurnItems"] = visible
	}

	return nil
}

// PutThreadItem inserts or updates a single turn item row in a split thread
// without scanning or rewriting the other items.
func (t *Tx) PutThreadItem(threadID string, item map[string]any, ord int) error {
	itemID, ok := item["id"].(string)
	if !ok || itemID == "" {
		return fmt.Errorf("thread item missing non-empty id")
	}
	split, _, _, err := t.isThreadSplit(threadID)
	if err != nil {
		return err
	}
	if !split {
		return fmt.Errorf("thread %s is not split", threadID)
	}
	b, err := json.Marshal(item)
	if err != nil {
		return err
	}
	digest := sha256Hex(b)

	var prevOrd int
	var prevDigest string
	qErr := t.tx.QueryRow(
		"SELECT ord, digest FROM thread_turn_items WHERE thread_id=? AND item_id=?",
		threadID, itemID,
	).Scan(&prevOrd, &prevDigest)
	isNew := errors.Is(qErr, sql.ErrNoRows)
	if qErr != nil && !isNew {
		return qErr
	}
	if !isNew && prevOrd == ord && prevDigest == digest {
		return nil
	}
	if _, err = t.tx.Exec(`
		INSERT INTO thread_turn_items(thread_id,item_id,ord,digest,body)
		VALUES(?,?,?,?,?)
		ON CONFLICT(thread_id,item_id) DO UPDATE SET
			ord=excluded.ord,
			digest=excluded.digest,
			body=excluded.body
	`, threadID, itemID, ord, digest, string(b)); err != nil {
		return err
	}
	if isNew {
		if _, err = t.tx.Exec(
			"UPDATE thread_split_meta SET has_turn_items=1, item_count=item_count+1 WHERE thread_id=?",
			threadID,
		); err != nil {
			return err
		}
	}
	t.changed = true
	t.touchThreadRevision(threadID)
	return nil
}

// PutVisibleItem inserts or updates a single visible timeline row in a split
// thread without scanning or rewriting the other rows.
func (t *Tx) PutVisibleItem(threadID string, position int, row map[string]any) error {
	split, hasItems, _, err := t.isThreadSplit(threadID)
	if err != nil {
		return err
	}
	if !split {
		return fmt.Errorf("thread %s is not split", threadID)
	}

	isRef := 0
	visibility := ""
	sourceThreadID := ""
	sourceItemID := ""
	var itemJSON any
	var digestInput []byte

	if p, vis, stID, siID, itemVal, stdOK := isStandardVisibleRefRow(row); stdOK && p == position {
		visibility = vis
		sourceThreadID = stID
		sourceItemID = siID
		if hasItems == 1 && vis == "local" && stID == threadID {
			var refBody string
			qErr := t.tx.QueryRow(
				"SELECT body FROM thread_turn_items WHERE thread_id=? AND item_id=?",
				threadID, siID,
			).Scan(&refBody)
			if qErr == nil {
				if candBytes, cErr := json.Marshal(itemVal); cErr == nil && bytes.Equal([]byte(refBody), candBytes) {
					isRef = 1
					itemJSON = nil
					digestInput = []byte(fmt.Sprintf("ref:%d:%s:%s:%s", position, vis, stID, siID))
				}
			} else if !errors.Is(qErr, sql.ErrNoRows) {
				return qErr
			}
		}
	}

	if isRef == 0 {
		b, mErr := json.Marshal(row)
		if mErr != nil {
			return mErr
		}
		itemJSON = string(b)
		digestInput = b
	}

	digest := sha256Hex(digestInput)
	var prevDigest string
	qErr := t.tx.QueryRow(
		"SELECT digest FROM thread_visible_items WHERE thread_id=? AND position=?",
		threadID, position,
	).Scan(&prevDigest)
	isNew := errors.Is(qErr, sql.ErrNoRows)
	if qErr != nil && !isNew {
		return qErr
	}
	if !isNew && prevDigest == digest {
		return nil
	}
	if _, err = t.tx.Exec(`
		INSERT INTO thread_visible_items(thread_id,position,is_ref,visibility,source_thread_id,source_item_id,digest,item_json)
		VALUES(?,?,?,?,?,?,?,?)
		ON CONFLICT(thread_id,position) DO UPDATE SET
			is_ref=excluded.is_ref,
			visibility=excluded.visibility,
			source_thread_id=excluded.source_thread_id,
			source_item_id=excluded.source_item_id,
			digest=excluded.digest,
			item_json=excluded.item_json
	`, threadID, position, isRef, visibility, sourceThreadID, sourceItemID, digest, itemJSON); err != nil {
		return err
	}
	if isNew {
		if _, err = t.tx.Exec(
			"UPDATE thread_split_meta SET has_visible_items=1, visible_count=visible_count+1 WHERE thread_id=?",
			threadID,
		); err != nil {
			return err
		}
	}
	t.changed = true
	t.touchThreadRevision(threadID)
	return nil
}

// assembleThreadSplitBytes builds the full thread projection JSON directly from
// raw SQLite row JSON strings without decoding each row into map[string]any.
func (t *Tx) assembleThreadSplitBytes(id string, hasItems, hasVisible int) ([]byte, error) {
	var skel []byte
	err := t.tx.QueryRow("SELECT CAST(body AS BLOB) FROM records WHERE kind='thread' AND id=?", id).Scan(&skel)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	trimmed := bytes.TrimSpace(skel)
	if len(trimmed) < 2 || trimmed[0] != '{' || trimmed[len(trimmed)-1] != '}' {
		v, err := t.Get("thread", id)
		if err != nil {
			return nil, err
		}
		return json.Marshal(v)
	}

	var buf bytes.Buffer
	buf.Grow(len(trimmed) + 64)
	buf.Write(trimmed[:len(trimmed)-1])
	needComma := len(bytes.TrimSpace(trimmed[1:len(trimmed)-1])) > 0

	var itemRawByID map[string]string
	if hasItems == 1 {
		rows, qErr := t.tx.Query(
			"SELECT item_id, body FROM thread_turn_items WHERE thread_id=? ORDER BY ord",
			id,
		)
		if qErr != nil {
			return nil, qErr
		}
		if hasVisible == 1 {
			itemRawByID = make(map[string]string)
		}
		if needComma {
			buf.WriteByte(',')
		}
		buf.WriteString(`"turnItems":[`)
		first := true
		for rows.Next() {
			var itemID, raw string
			if err = rows.Scan(&itemID, &raw); err != nil {
				rows.Close()
				return nil, err
			}
			if !first {
				buf.WriteByte(',')
			}
			first = false
			buf.WriteString(raw)
			if itemRawByID != nil {
				itemRawByID[itemID] = raw
			}
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
		buf.WriteByte(']')
		needComma = true
	}

	if hasVisible == 1 {
		rows, qErr := t.tx.Query(
			"SELECT position, is_ref, visibility, source_thread_id, source_item_id, item_json FROM thread_visible_items WHERE thread_id=? ORDER BY position",
			id,
		)
		if qErr != nil {
			return nil, qErr
		}
		if needComma {
			buf.WriteByte(',')
		}
		buf.WriteString(`"visibleTurnItems":[`)
		first := true
		for rows.Next() {
			var pos, isRef int
			var vis, stID, siID string
			var itemJSON sql.NullString
			if err = rows.Scan(&pos, &isRef, &vis, &stID, &siID, &itemJSON); err != nil {
				rows.Close()
				return nil, err
			}
			if !first {
				buf.WriteByte(',')
			}
			first = false
			if isRef == 1 {
				refRaw, found := itemRawByID[siID]
				if !found {
					rows.Close()
					return nil, fmt.Errorf("thread %s visible item %d references missing turn item %s", id, pos, siID)
				}
				buf.WriteString(`{"position":`)
				buf.WriteString(strconv.Itoa(pos))
				buf.WriteString(`,"visibility":`)
				if err = writeJSONString(&buf, vis); err != nil {
					rows.Close()
					return nil, err
				}
				buf.WriteString(`,"sourceThreadId":`)
				if err = writeJSONString(&buf, stID); err != nil {
					rows.Close()
					return nil, err
				}
				buf.WriteString(`,"sourceItemId":`)
				if err = writeJSONString(&buf, siID); err != nil {
					rows.Close()
					return nil, err
				}
				buf.WriteString(`,"item":`)
				buf.WriteString(refRaw)
				buf.WriteByte('}')
				continue
			}
			if !itemJSON.Valid {
				rows.Close()
				return nil, fmt.Errorf("thread %s visible item %d has NULL non-ref payload", id, pos)
			}
			buf.WriteString(strings.TrimSpace(itemJSON.String))
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
		buf.WriteByte(']')
		needComma = true
	}

	if err = t.appendThreadEntityBytes(id, &buf, &needComma); err != nil {
		return nil, err
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

func writeJSONString(buf *bytes.Buffer, s string) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	buf.Write(b)
	return nil
}

func (t *Tx) deleteThreadSplit(id string) error {
	for _, q := range []string{
		"DELETE FROM thread_split_meta WHERE thread_id=?",
		"DELETE FROM thread_turn_items WHERE thread_id=?",
		"DELETE FROM thread_visible_items WHERE thread_id=?",
		"DELETE FROM thread_entities WHERE thread_id=?",
		"DELETE FROM thread_entity_collections WHERE thread_id=?",
	} {
		if _, err := t.tx.Exec(q, id); err != nil {
			return err
		}
	}
	return nil
}

type SplitMigrationStats struct {
	TotalThreads   int
	Migrated       int
	AlreadySplit   int
	Skipped        int
	BytesBefore    int64
	BytesAfter     int64
}

// MigrateSplitThreads migrates legacy inline records(kind='thread') rows into
// split tables (thread_split_meta, thread_turn_items, thread_visible_items),
// one transaction per thread so progress is crash-safe.
func (s *Store) MigrateSplitThreads(ctx context.Context) (SplitMigrationStats, error) {
	var stats SplitMigrationStats
	var ids []string
	if err := s.View(ctx, func(tx *Tx) error {
		var err error
		ids, err = tx.ListIDs("thread")
		return err
	}); err != nil {
		return stats, err
	}
	stats.TotalThreads = len(ids)

	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return stats, err
		}
		_, err := s.Update(ctx, "", nil, func(tx *Tx) (any, error) {
			already, _, _, err := tx.isThreadSplit(id)
			if err != nil {
				return nil, err
			}
			if already {
				stats.AlreadySplit++
				return nil, nil
			}
			raw, err := tx.GetRaw("thread", id)
			if err != nil {
				if errors.Is(err, ErrNotFound) {
					stats.Skipped++
					return nil, nil
				}
				return nil, err
			}
			var obj Object
			if err = json.Unmarshal([]byte(raw), &obj); err != nil {
				return nil, err
			}
			afterLen, handled, err := tx.putThreadSplit(id, obj)
			if err != nil {
				return nil, err
			}
			if !handled {
				stats.Skipped++
				return nil, nil
			}
			stats.Migrated++
			stats.BytesBefore += int64(len(raw))
			stats.BytesAfter += int64(afterLen)
			return nil, nil
		})
		if err != nil {
			return stats, fmt.Errorf("migrate thread %s: %w", id, err)
		}
	}
	return stats, nil
}
