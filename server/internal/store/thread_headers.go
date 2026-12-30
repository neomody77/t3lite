package store

// ListThreadHeaders returns decoded thread record skeletons from records WHERE
// kind='thread' without calling attachThreadSplit. Callers that only inspect
// thread metadata avoid rehydrating split turnItems/visibleTurnItems across
// every thread.
func (t *Tx) ListThreadHeaders() ([]Object, error) {
	rows, err := t.tx.Query("SELECT body FROM records WHERE kind='thread' ORDER BY id")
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
