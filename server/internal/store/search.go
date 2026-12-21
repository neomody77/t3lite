package store

import (
	"context"
	"database/sql"
	"errors"
)

// Search reads only the visible timeline, without cloning the full projection or tool history.
func (t *Tx) SearchTimeline(ctx context.Context, id string) ([]byte, error) {
	var data []byte
	err := t.tx.QueryRowContext(ctx, `SELECT json_extract(r.body,'$.visibleTurnItems') FROM records r
 JOIN records p ON p.kind='project' AND p.id=json_extract(r.body,'$.thread.projectId')
 WHERE r.kind='thread' AND r.id=? AND json_extract(r.body,'$.thread.deletedAt') IS NULL
 AND json_extract(p.body,'$.deletedAt') IS NULL`, id).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return data, err
}

// Sort IDs only. Materializing projection bodies in the sorter duplicates entire histories.
func (t *Tx) SearchCandidates(ctx context.Context, limit int, visit func(Object, string) error) error {
	rows, err := t.tx.QueryContext(ctx, `
 WITH recent AS (
   SELECT r.rowid AS rid, json_extract(p.body,'$.title') AS projectTitle,
          json_extract(r.body,'$.thread.updatedAt') AS updated
   FROM records r NOT INDEXED
   CROSS JOIN records p ON p.kind='project' AND p.id=json_extract(r.body,'$.thread.projectId')
   WHERE r.kind='thread' AND json_extract(p.body,'$.deletedAt') IS NULL
     AND json_extract(r.body,'$.thread.deletedAt') IS NULL
     AND json_extract(r.body,'$.thread.archivedAt') IS NULL
     AND json_extract(r.body,'$.thread.lineage.relationshipToParent') IS NOT 'subagent'
     AND json_extract(r.body,'$.thread.lineage.sideChat') IS NOT 1
   ORDER BY r.rowid DESC LIMIT ?
 )
 SELECT (SELECT json_extract(body,'$.thread') FROM records WHERE rowid=eligible.rid),
        coalesce(projectTitle,'')
 FROM (SELECT rid,projectTitle FROM recent ORDER BY updated DESC,rid DESC LIMIT ?) AS eligible`, limit, limit)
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
	rows, err := t.tx.QueryContext(ctx, `SELECT m.value FROM records r,json_each(r.body,'$.messages') m
 WHERE r.kind='thread' AND r.id=? AND m.key >= (
 SELECT json_array_length(body,'$.messages')-? FROM records WHERE kind='thread' AND id=?
 ) ORDER BY m.key DESC LIMIT ?`, id, limit, id, limit)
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
