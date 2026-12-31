package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

// Search reads only the visible timeline from the split tables, without cloning the full projection or tool history.
func (t *Tx) SearchTimeline(ctx context.Context, id string) ([]byte, error) {
	split, _, hasVisible, err := t.isThreadSplit(id)
	if err != nil {
		return nil, err
	}
	var ok int
	err = t.tx.QueryRowContext(ctx, `SELECT 1 FROM records r
 JOIN records p ON p.kind='project' AND p.id=json_extract(r.body,'$.thread.projectId')
 WHERE r.kind='thread' AND r.id=? AND json_extract(r.body,'$.thread.deletedAt') IS NULL
 AND json_extract(p.body,'$.deletedAt') IS NULL`, id).Scan(&ok)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if !split {
		var raw sql.NullString
		if err = t.tx.QueryRowContext(ctx,
			`SELECT json_extract(body, '$.visibleTurnItems') FROM records WHERE kind='thread' AND id=?`,
			id,
		).Scan(&raw); err != nil {
			return nil, err
		}
		if !raw.Valid || raw.String == "" || raw.String == "null" {
			return nil, nil
		}
		return []byte(raw.String), nil
	}
	if hasVisible != 1 {
		return nil, nil
	}
	visible := make([]any, 0)
	rows, qErr := t.tx.QueryContext(ctx, `
		SELECT v.position, v.is_ref, v.visibility, v.source_thread_id, v.source_item_id, v.item_json, ti.body
		FROM thread_visible_items v
		LEFT JOIN thread_turn_items ti
		  ON v.is_ref = 1 AND ti.thread_id = v.thread_id AND ti.item_id = v.source_item_id
		WHERE v.thread_id = ?
		ORDER BY v.position
	`, id)
	if qErr != nil {
		return nil, qErr
	}
	defer rows.Close()
	for rows.Next() {
		var pos, isRef int
		var vis, stID, siID string
		var itemJSON, refBody sql.NullString
		if err = rows.Scan(&pos, &isRef, &vis, &stID, &siID, &itemJSON, &refBody); err != nil {
			return nil, err
		}
		if isRef == 1 {
			if !refBody.Valid {
				continue
			}
			var itemObj Object
			if err = json.Unmarshal([]byte(refBody.String), &itemObj); err != nil {
				return nil, err
			}
			visible = append(visible, Object{
				"position":       float64(pos),
				"visibility":     vis,
				"sourceThreadId": stID,
				"sourceItemId":   siID,
				"item":           itemObj,
			})
			continue
		}
		if !itemJSON.Valid {
			continue
		}
		var rowVal any
		if err = json.Unmarshal([]byte(itemJSON.String), &rowVal); err != nil {
			return nil, err
		}
		visible = append(visible, rowVal)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	return json.Marshal(visible)
}

// Sort IDs only. Materializing projection bodies in the sorter duplicates entire histories.
func (t *Tx) SearchCandidates(ctx context.Context, limit int, visit func(Object, string) error) error {
	rows, err := t.tx.QueryContext(ctx, `
 WITH recent AS (
   SELECT r.rowid AS rid, json_extract(p.body,'$.title') AS projectTitle,
          COALESCE(json_extract(s.body,'$.shell.updatedAt'), json_extract(r.body,'$.thread.updatedAt')) AS updated
   FROM records r NOT INDEXED
   LEFT JOIN records s ON s.kind='thread_shell' AND s.id=r.id
   CROSS JOIN records p ON p.kind='project' AND p.id=json_extract(r.body,'$.thread.projectId')
   WHERE r.kind='thread' AND json_extract(p.body,'$.deletedAt') IS NULL
     AND json_extract(r.body,'$.thread.deletedAt') IS NULL
     AND json_extract(r.body,'$.thread.archivedAt') IS NULL
     AND json_extract(r.body,'$.thread.lineage.relationshipToParent') IS NOT 'subagent'
     AND json_extract(r.body,'$.thread.lineage.sideChat') IS NOT 1
   ORDER BY updated DESC, r.rowid DESC LIMIT ?
 )
 SELECT (SELECT json_extract(body,'$.thread') FROM records WHERE rowid=recent.rid),
        coalesce(projectTitle,'')
 FROM recent
 ORDER BY updated DESC, rid DESC`, limit)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var raw, project string
		if err := rows.Scan(&raw, &project); err != nil {
			return err
		}
		thread, err := decode(raw)
		if err != nil {
			return err
		}
		if err := visit(thread, project); err != nil {
			return err
		}
	}
	return rows.Err()
}

func (t *Tx) SearchMessages(ctx context.Context, id string, limit int, visit func([]byte) bool) error {
	split, err := t.HasSplitEntityCollection(id, "messages")
	if err != nil {
		return err
	}
	var rows *sql.Rows
	if split {
		rows, err = t.tx.QueryContext(ctx,
			`SELECT CAST(body AS BLOB) FROM thread_entities WHERE thread_id=? AND collection='messages' ORDER BY ord DESC LIMIT ?`,
			id, limit)
	} else {
		rows, err = t.tx.QueryContext(ctx, `SELECT m.value FROM records r,json_each(r.body,'$.messages') m
 WHERE r.kind='thread' AND r.id=? AND m.key >= (
 SELECT json_array_length(body,'$.messages')-? FROM records WHERE kind='thread' AND id=?
 ) ORDER BY m.key DESC LIMIT ?`, id, limit, id, limit)
	}
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			return err
		}
		if !visit(data) {
			break
		}
	}
	return rows.Err()
}
