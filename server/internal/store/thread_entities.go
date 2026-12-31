package store

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

var splitEntityCollections = []string{
	"subagents",
	"messages",
	"nodes",
	"providerSessions",
}

const threadEntitiesSchemaSQL = `
CREATE TABLE IF NOT EXISTS thread_entity_collections(
	thread_id TEXT NOT NULL,
	collection TEXT NOT NULL,
	item_count INTEGER NOT NULL,
	PRIMARY KEY(thread_id, collection)
);
CREATE TABLE IF NOT EXISTS thread_entities(
	thread_id TEXT NOT NULL,
	collection TEXT NOT NULL,
	entity_id TEXT NOT NULL,
	ord INTEGER NOT NULL,
	digest TEXT NOT NULL,
	body TEXT NOT NULL,
	PRIMARY KEY(thread_id, collection, entity_id)
);
CREATE INDEX IF NOT EXISTS thread_entities_ord ON thread_entities(thread_id, collection, ord);
`

func initThreadEntitiesSchema(db *sql.DB) error {
	_, err := db.Exec(threadEntitiesSchemaSQL)
	return err
}

func isSplitEntityCollection(name string) bool {
	for _, c := range splitEntityCollections {
		if c == name {
			return true
		}
	}
	return false
}

func (t *Tx) splitEntityCollectionSet(id string) (map[string]int, error) {
	rows, err := t.tx.Query(
		"SELECT collection, item_count FROM thread_entity_collections WHERE thread_id=?",
		id,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]int)
	for rows.Next() {
		var col string
		var cnt int
		if err = rows.Scan(&col, &cnt); err != nil {
			return nil, err
		}
		out[col] = cnt
	}
	return out, rows.Err()
}

func (t *Tx) HasSplitEntityCollection(id, collection string) (bool, error) {
	var cnt int
	err := t.tx.QueryRow(
		"SELECT item_count FROM thread_entity_collections WHERE thread_id=? AND collection=?",
		id, collection,
	).Scan(&cnt)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func (t *Tx) SplitEntityCount(id, collection string) (int, error) {
	var cnt int
	err := t.tx.QueryRow(
		"SELECT item_count FROM thread_entity_collections WHERE thread_id=? AND collection=?",
		id, collection,
	).Scan(&cnt)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return cnt, err
}

func (t *Tx) HasSplitEntity(id, collection, entityID string) (bool, error) {
	var one int
	err := t.tx.QueryRow(
		"SELECT 1 FROM thread_entities WHERE thread_id=? AND collection=? AND entity_id=?",
		id, collection, entityID,
	).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func (t *Tx) GetSplitEntity(id, collection, entityID string) (Object, error) {
	var raw string
	err := t.tx.QueryRow(
		"SELECT body FROM thread_entities WHERE thread_id=? AND collection=? AND entity_id=?",
		id, collection, entityID,
	).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var obj Object
	if err = json.Unmarshal([]byte(raw), &obj); err != nil {
		return nil, err
	}
	return obj, nil
}

func (t *Tx) UpsertSplitEntity(id, collection string, entity Object) error {
	if !isSplitEntityCollection(collection) {
		return errors.New("unsupported entity collection: " + collection)
	}
	entityID, _ := entity["id"].(string)
	if entityID == "" {
		return errors.New("entity id is required")
	}
	raw, err := json.Marshal(entity)
	if err != nil {
		return err
	}
	digest := sha256Hex(raw)

	var existingOrd int
	err = t.tx.QueryRow(
		"SELECT ord FROM thread_entities WHERE thread_id=? AND collection=? AND entity_id=?",
		id, collection, entityID,
	).Scan(&existingOrd)
	isNew := errors.Is(err, sql.ErrNoRows)
	if err != nil && !isNew {
		return err
	}
	ord := existingOrd
	if isNew {
		var maxOrd int
		if err = t.tx.QueryRow(
			"SELECT COALESCE(MAX(ord), -1) FROM thread_entities WHERE thread_id=? AND collection=?",
			id, collection,
		).Scan(&maxOrd); err != nil {
			return err
		}
		ord = maxOrd + 1
	}
	if _, err = t.tx.Exec(`
		INSERT INTO thread_entities(thread_id,collection,entity_id,ord,digest,body)
		VALUES(?,?,?,?,?,?)
		ON CONFLICT(thread_id,collection,entity_id) DO UPDATE SET
			digest=excluded.digest,
			body=excluded.body
	`, id, collection, entityID, ord, digest, string(raw)); err != nil {
		return err
	}
	if isNew {
		if _, err = t.tx.Exec(`
			INSERT INTO thread_entity_collections(thread_id,collection,item_count)
			VALUES(?,?,1)
			ON CONFLICT(thread_id,collection) DO UPDATE SET
				item_count=item_count+1
		`, id, collection); err != nil {
			return err
		}
	}
	t.touchThreadRevision(id)
	return nil
}

// extractAndSyncThreadEntities moves splittable entity arrays out of skeleton
// into thread_entities (digest-diffed so unchanged rows are never rewritten).
func (t *Tx) extractAndSyncThreadEntities(id string, obj, skeleton Object) error {
	for _, col := range splitEntityCollections {
		rawVal, present := obj[col]
		if !present || rawVal == nil {
			continue
		}
		slice, ok := extractObjectSlice(rawVal)
		if !ok {
			continue
		}
		valid := true
		seen := make(map[string]struct{}, len(slice))
		for _, el := range slice {
			m, mOK := asObjectMap(el)
			if !mOK {
				valid = false
				break
			}
			eid, eidOK := m["id"].(string)
			if !eidOK || eid == "" {
				valid = false
				break
			}
			if _, dup := seen[eid]; dup {
				valid = false
				break
			}
			seen[eid] = struct{}{}
		}
		if !valid {
			if _, err := t.tx.Exec("DELETE FROM thread_entities WHERE thread_id=? AND collection=?", id, col); err != nil {
				return err
			}
			if _, err := t.tx.Exec("DELETE FROM thread_entity_collections WHERE thread_id=? AND collection=?", id, col); err != nil {
				return err
			}
			continue
		}
		if err := t.syncEntityCollection(id, col, slice); err != nil {
			return err
		}
		delete(skeleton, col)
	}
	return nil
}

func (t *Tx) syncEntityCollection(id, col string, slice []any) error {
	existing := make(map[string]splitItemMeta)
	rows, err := t.tx.Query(
		"SELECT entity_id, ord, digest FROM thread_entities WHERE thread_id=? AND collection=?",
		id, col,
	)
	if err != nil {
		return err
	}
	for rows.Next() {
		var eid, digest string
		var ord int
		if err = rows.Scan(&eid, &ord, &digest); err != nil {
			rows.Close()
			return err
		}
		existing[eid] = splitItemMeta{ord: ord, digest: digest}
	}
	if err = rows.Close(); err != nil {
		return err
	}
	if err = rows.Err(); err != nil {
		return err
	}

	var upsertStmt *sql.Stmt
	defer func() {
		if upsertStmt != nil {
			upsertStmt.Close()
		}
	}()
	for ord, el := range slice {
		m := el.(Object)
		eid := m["id"].(string)
		raw, mErr := json.Marshal(m)
		if mErr != nil {
			return mErr
		}
		digest := sha256Hex(raw)
		prev, found := existing[eid]
		delete(existing, eid)
		if found && prev.ord == ord && prev.digest == digest {
			continue
		}
		if upsertStmt == nil {
			upsertStmt, err = t.tx.Prepare(`
				INSERT INTO thread_entities(thread_id,collection,entity_id,ord,digest,body)
				VALUES(?,?,?,?,?,?)
				ON CONFLICT(thread_id,collection,entity_id) DO UPDATE SET
					ord=excluded.ord,
					digest=excluded.digest,
					body=excluded.body
			`)
			if err != nil {
				return err
			}
		}
		if _, err = upsertStmt.Exec(id, col, eid, ord, digest, string(raw)); err != nil {
			return err
		}
	}
	if len(existing) > 0 {
		delStmt, dErr := t.tx.Prepare(
			"DELETE FROM thread_entities WHERE thread_id=? AND collection=? AND entity_id=?",
		)
		if dErr != nil {
			return dErr
		}
		defer delStmt.Close()
		for eid := range existing {
			if _, err = delStmt.Exec(id, col, eid); err != nil {
				return err
			}
		}
	}
	_, err = t.tx.Exec(`
		INSERT INTO thread_entity_collections(thread_id,collection,item_count)
		VALUES(?,?,?)
		ON CONFLICT(thread_id,collection) DO UPDATE SET
			item_count=excluded.item_count
	`, id, col, len(slice))
	return err
}

func (t *Tx) attachThreadEntities(id string, obj Object) error {
	cols, err := t.splitEntityCollectionSet(id)
	if err != nil || len(cols) == 0 {
		return err
	}
	for _, col := range splitEntityCollections {
		if _, ok := cols[col]; !ok {
			continue
		}
		rows, qErr := t.tx.Query(
			"SELECT body FROM thread_entities WHERE thread_id=? AND collection=? ORDER BY ord",
			id, col,
		)
		if qErr != nil {
			return qErr
		}
		list := make([]any, 0, cols[col])
		for rows.Next() {
			var raw string
			if err = rows.Scan(&raw); err != nil {
				rows.Close()
				return err
			}
			var el Object
			if err = json.Unmarshal([]byte(raw), &el); err != nil {
				rows.Close()
				return err
			}
			list = append(list, el)
		}
		if err = rows.Close(); err != nil {
			return err
		}
		if err = rows.Err(); err != nil {
			return err
		}
		obj[col] = list
	}
	return nil
}

func (t *Tx) appendThreadEntityBytes(id string, buf *bytes.Buffer, needComma *bool) error {
	cols, err := t.splitEntityCollectionSet(id)
	if err != nil || len(cols) == 0 {
		return err
	}
	for _, col := range splitEntityCollections {
		if _, ok := cols[col]; !ok {
			continue
		}
		rows, qErr := t.tx.Query(
			"SELECT body FROM thread_entities WHERE thread_id=? AND collection=? ORDER BY ord",
			id, col,
		)
		if qErr != nil {
			return qErr
		}
		if *needComma {
			buf.WriteByte(',')
		}
		buf.WriteByte('"')
		buf.WriteString(col)
		buf.WriteString(`":[`)
		first := true
		for rows.Next() {
			var raw string
			if err = rows.Scan(&raw); err != nil {
				rows.Close()
				return err
			}
			if !first {
				buf.WriteByte(',')
			}
			first = false
			buf.WriteString(strings.TrimSpace(raw))
		}
		if err = rows.Close(); err != nil {
			return err
		}
		if err = rows.Err(); err != nil {
			return err
		}
		buf.WriteByte(']')
		*needComma = true
	}
	return nil
}
