package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

const boardSchema = `
CREATE TABLE IF NOT EXISTS thread_board_messages (
	thread_id TEXT NOT NULL,
	seq INTEGER NOT NULL,
	id TEXT NOT NULL,
	sender TEXT NOT NULL,
	mentions_json TEXT NOT NULL DEFAULT '[]',
	text TEXT NOT NULL,
	group_name TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	PRIMARY KEY (thread_id, seq)
);
`

type BoardMessage struct {
	ThreadID  string   `json:"threadId"`
	Seq       int64    `json:"seq"`
	ID        string   `json:"id"`
	Sender    string   `json:"sender"`
	Mentions  []string `json:"mentions,omitempty"`
	Text      string   `json:"text"`
	Group     string   `json:"group,omitempty"`
	CreatedAt string   `json:"createdAt"`
}

func (s *Store) ensureBoardTable(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, boardSchema)
	return err
}

func (s *Store) AppendBoardMessage(ctx context.Context, msg BoardMessage) (BoardMessage, error) {
	msg.ThreadID = strings.TrimSpace(msg.ThreadID)
	msg.Sender = strings.TrimSpace(msg.Sender)
	msg.Text = strings.TrimSpace(msg.Text)
	msg.Group = strings.TrimSpace(msg.Group)
	if msg.ThreadID == "" || msg.Sender == "" || msg.Text == "" {
		return BoardMessage{}, fmt.Errorf("threadId, sender, and text are required")
	}
	if len(msg.Text) > 16384 {
		msg.Text = msg.Text[:16384]
	}
	if msg.CreatedAt == "" {
		msg.CreatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}
	mentionsJSON, err := json.Marshal(msg.Mentions)
	if err != nil {
		mentionsJSON = []byte("[]")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureBoardTable(ctx); err != nil {
		return BoardMessage{}, err
	}
	var nextSeq int64
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0) + 1 FROM thread_board_messages WHERE thread_id = ?`, msg.ThreadID).Scan(&nextSeq); err != nil {
		return BoardMessage{}, err
	}
	msg.Seq = nextSeq
	if msg.ID == "" {
		msg.ID = fmt.Sprintf("board:%s:%d", msg.ThreadID, nextSeq)
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO thread_board_messages(thread_id, seq, id, sender, mentions_json, text, group_name, created_at) VALUES(?,?,?,?,?,?,?,?)`,
		msg.ThreadID, msg.Seq, msg.ID, msg.Sender, string(mentionsJSON), msg.Text, msg.Group, msg.CreatedAt,
	); err != nil {
		return BoardMessage{}, err
	}
	return msg, nil
}

func (s *Store) ListBoardMessages(ctx context.Context, threadID string, afterSeq int64, limit int) ([]BoardMessage, error) {
	threadID = strings.TrimSpace(threadID)
	if threadID == "" {
		return []BoardMessage{}, nil
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureBoardTable(ctx); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT thread_id, seq, id, sender, mentions_json, text, group_name, created_at
		 FROM thread_board_messages
		 WHERE thread_id = ? AND seq > ?
		 ORDER BY seq ASC
		 LIMIT ?`,
		threadID, afterSeq, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []BoardMessage{}
	for rows.Next() {
		var m BoardMessage
		var mentionsRaw string
		if err := rows.Scan(&m.ThreadID, &m.Seq, &m.ID, &m.Sender, &mentionsRaw, &m.Text, &m.Group, &m.CreatedAt); err != nil {
			return nil, err
		}
		if mentionsRaw != "" {
			_ = json.Unmarshal([]byte(mentionsRaw), &m.Mentions)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
