package orchestration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"unicode"

	"t3lite.local/server/internal/store"
)

func findCase(text string) string {
	return strings.Map(func(r rune) rune {
		switch r {
		case '‘', '’':
			return '\''
		case 'ς':
			return 'σ'
		}
		return unicode.ToLower(r)
	}, text)
}

type findEntry struct {
	EntryID string  `json:"entryId"`
	RunID   *string `json:"runId"`
	Start   int     `json:"startIndex"`
	Count   int     `json:"count"`
}

func (e *Engine) Find(ctx context.Context, input Object) (Object, error) {
	q := strings.TrimSpace(Text(input["query"]))
	if q == "" || clip(q, 200) != q {
		return nil, errors.New("invalid search query")
	}
	q = findCase(q)
	var data []byte
	var sequence int64
	err := e.Store.View(ctx, func(tx *store.Tx) error {
		sequence = tx.Sequence()
		var err error
		data, err = tx.SearchTimeline(ctx, Text(input["threadId"]))
		return err
	})
	if err != nil {
		return nil, err
	}
	start := Obj(input["start"])
	anchor, total := 0, 0
	anchored := false
	entries := []findEntry{}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if len(data) > 0 {
		if _, err := decoder.Token(); err != nil {
			return nil, err
		}
	}
	for decoder.More() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var row struct {
			Item struct {
				Type, ID, MessageID, Text, Markdown string
				RunID                               *string
			}
		}
		if err := decoder.Decode(&row); err != nil {
			return nil, err
		}
		item := row.Item
		var id, text string
		switch item.Type {
		case "user_message", "assistant_message":
			id, text = item.MessageID, item.Text
		case "proposed_plan":
			id, text = item.ID, item.Markdown
		default:
			continue
		}
		if id == "" {
			continue
		}
		if item.Type != "user_message" {
			text = plainMarkdown(text)
		}
		count := strings.Count(findCase(text), q)
		if !anchored && id == start["entryId"] {
			anchor = total + min(max(integer(start["occurrence"]), 0), count)
			anchored = true
		}
		if count > 0 {
			entries = append(entries, findEntry{id, item.RunID, total, count})
			total += count
		}
	}
	index := 0
	if total > 0 {
		if input["index"] != nil {
			index = min(max(integer(input["index"]), 0), total-1)
		} else {
			index = (anchor + integer(input["offset"])%total + total) % total
		}
	}
	var match any
	for i, entry := range entries {
		if index < entry.Start+entry.Count {
			var run any
			if entry.RunID != nil {
				run = *entry.RunID
			}
			match = Object{"entryId": entry.EntryID, "runId": run, "occurrence": index - entry.Start}
			if len(entries) > 17 {
				window := make([]findEntry, 17)
				for j := range window {
					window[j] = entries[(i+j-8+len(entries))%len(entries)]
				}
				entries = window
			}
			break
		}
	}
	return Object{"complete": true, "snapshotSequence": sequence, "totalMatches": total, "activeIndex": index, "match": match, "navigation": entries}, nil
}
