package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"
)

func turnItemOrdinal(item Object) int {
	switch value := item["ordinal"].(type) {
	case int:
		return value
	case int64:
		return int(value)
	case float64:
		return int(value)
	default:
		return -1
	}
}

func NextTurnItemOrdinal(projection Object) int {
	next := 0
	items, _ := projection["turnItems"].([]any)
	for _, value := range items {
		if ordinal := turnItemOrdinal(compatObject(value)); ordinal >= next {
			next = ordinal + 1
		}
	}
	return next
}

type TimelineOrdinalRepair struct {
	ThreadID         string `json:"threadId"`
	ChangedItems     int    `json:"changedItems"`
	Applied          bool   `json:"applied"`
	SnapshotSequence int64  `json:"snapshotSequence"`
	SourceSHA256     string `json:"sourceSha256,omitempty"`
}

type TimelineImportProvenance struct {
	SourceSHA256 string
	Counts       map[string]int64
	Thread       Object
	TurnItems    []Object
}

func validateTimelineImport(tx *Tx, projection Object, source *TimelineImportProvenance) error {
	migration, err := tx.Get("migration", "node-v2")
	if err != nil {
		return errors.New("timeline repair requires the original Node migration audit")
	}
	counts := compatObject(migration["counts"])
	for key, want := range source.Counts {
		got, ok := counts[key].(float64)
		if !ok || int64(got) != want {
			return errors.New("Node source counts do not match the migration audit")
		}
	}
	for key, want := range counts {
		if key != "projection_projects" && !strings.HasPrefix(key, "orchestration_v2_projection_") {
			continue
		}
		got, ok := source.Counts[key]
		number, valid := want.(float64)
		if !ok || !valid || got != int64(number) {
			return errors.New("Node source is missing or differs from an audited projection table")
		}
	}
	thread := compatObject(projection["thread"])
	for _, key := range []string{"id", "projectId", "createdAt"} {
		if !reflect.DeepEqual(thread[key], source.Thread[key]) {
			return errors.New("Node source thread does not match the imported target")
		}
	}
	items, _ := projection["turnItems"].([]any)
	if len(source.TurnItems) == 0 || len(items) < len(source.TurnItems) {
		return errors.New("Node source has an incomplete imported prefix")
	}
	for index, expected := range source.TurnItems {
		actual := compatObject(items[index])
		for _, key := range []string{"id", "threadId", "type", "runId", "nodeId", "providerThreadId", "providerTurnId", "parentItemId"} {
			if !reflect.DeepEqual(actual[key], expected[key]) {
				return errors.New("Node source does not match imported item identity and binding")
			}
		}
		if turnItemOrdinal(actual) != turnItemOrdinal(expected) {
			return errors.New("Node source does not match the correct imported ordinals")
		}
	}
	return nil
}

// RepairTimelineOrdinals is explicit and thread-scoped. Imported rows must match
// pinned Node-source provenance (or retained records); only later Go items whose
// creation event used their array index may be rebased. Original events and the
// exact pre-repair body are retained.
func (s *Store) RepairTimelineOrdinals(ctx context.Context, threadID string, apply bool, provenance ...*TimelineImportProvenance) (TimelineOrdinalRepair, error) {
	report := TimelineOrdinalRepair{ThreadID: threadID, Applied: apply}
	var source *TimelineImportProvenance
	if len(provenance) > 1 {
		return report, errors.New("only one Node provenance source may be supplied")
	}
	if len(provenance) == 1 {
		source = provenance[0]
	}
	if threadID == "" {
		return report, errors.New("timeline repair requires a thread id")
	}
	_, err := s.Update(ctx, "", nil, func(tx *Tx) (any, error) {
		original, err := tx.Get("thread", threadID)
		if err != nil {
			return nil, err
		}
		report.SnapshotSequence = tx.Sequence()
		if source != nil {
			if err := validateTimelineImport(tx, original, source); err != nil {
				return nil, err
			}
			report.SourceSHA256 = source.SourceSHA256
		}
		projection := compatClone(original).(map[string]any)
		items, _ := projection["turnItems"].([]any)
		previous := -1
		changed := []Object{}
		for index, value := range items {
			item := compatObject(value)
			ordinal := turnItemOrdinal(item)
			if ordinal < 0 || compatString(item["threadId"]) != threadID {
				return nil, errors.New("timeline repair requires local items with valid ordinals")
			}
			if ordinal <= previous {
				if ordinal != index {
					return nil, errors.New("timeline regression is not the Go array-index allocation defect")
				}
				item["ordinal"] = previous + 1
				changed = append(changed, item)
			}
			previous = turnItemOrdinal(item)
		}
		report.ChangedItems = len(changed)
		if len(changed) == 0 {
			return nil, nil
		}
		importedByID := map[string]Object{}
		if source == nil {
			if _, err := tx.Get("node.retained.threads", threadID); err != nil {
				return nil, errors.New("timeline repair requires explicit original Node provenance")
			}
		} else {
			for _, item := range source.TurnItems {
				importedByID[compatString(item["id"])] = item
			}
		}
		changedIDs := map[string]bool{}
		for _, item := range changed {
			changedIDs[compatString(item["id"])] = true
		}
		imported := 0
		seenGoItem := false
		for index, value := range items {
			item := compatObject(value)
			id := compatString(item["id"])
			var retained Object
			var err error
			if source == nil {
				retained, err = tx.Get("node.retained.turn_items", id)
			} else {
				retained = importedByID[id]
				if retained == nil {
					err = ErrNotFound
				}
			}
			if err == nil {
				if seenGoItem || changedIDs[id] || turnItemOrdinal(retained) != turnItemOrdinal(item) || compatString(retained["threadId"]) != threadID {
					return nil, errors.New("timeline repair would alter imported history")
				}
				imported++
			} else if !errors.Is(err, ErrNotFound) {
				return nil, err
			} else if imported == 0 {
				return nil, errors.New("timeline repair requires an imported history prefix")
			} else if changedIDs[id] {
				var body string
				if err := tx.tx.QueryRow(`SELECT body FROM events WHERE thread_id=? AND kind='domain' AND json_extract(body,'$.type')='turn-item.updated' AND json_extract(body,'$.payload.id')=? ORDER BY sequence LIMIT 1`, threadID, id).Scan(&body); err != nil {
					return nil, errors.New("timeline repair requires each Go item's creation event")
				}
				event, err := decode(body)
				if err != nil {
					return nil, err
				}
				payload := compatObject(event["payload"])
				if turnItemOrdinal(payload) != index || compatString(payload["threadId"]) != threadID {
					return nil, errors.New("timeline creation event does not prove array-index allocation")
				}
			}
			if errors.Is(err, ErrNotFound) {
				seenGoItem = true
			}
		}
		rows, _ := projection["visibleTurnItems"].([]any)
		localIndex := 0
		for _, value := range rows {
			row := compatObject(value)
			if compatString(row["sourceThreadId"]) != threadID {
				continue
			}
			if row["visibility"] != "local" || localIndex >= len(items) || row["sourceItemId"] != compatObject(items[localIndex])["id"] {
				return nil, errors.New("timeline repair requires authoritative local visible order")
			}
			item := compatObject(items[localIndex])
			if changedIDs[compatString(item["id"])] {
				rowItem := compatObject(row["item"])
				if rowItem == nil || rowItem["id"] != item["id"] || turnItemOrdinal(rowItem) != localIndex {
					return nil, errors.New("local row does not match the proven Go ordinal defect")
				}
				rowItem["ordinal"] = item["ordinal"]
			}
			localIndex++
		}
		if localIndex != len(items) {
			return nil, errors.New("timeline repair refuses incomplete local visible history")
		}
		if !apply {
			return nil, nil
		}
		var originalBody string
		if err := tx.tx.QueryRow("SELECT body FROM records WHERE kind='thread' AND id=?", threadID).Scan(&originalBody); err != nil {
			return nil, err
		}
		digest := sha256.Sum256([]byte(originalBody))
		auditID := "timeline-ordinal-v1:" + hex.EncodeToString(digest[:])
		if err := tx.Put("timeline-ordinal-audit", auditID, Object{"threadId": threadID, "originalBody": originalBody, "sourceSha256": report.SourceSHA256}); err != nil {
			return nil, err
		}
		if err := tx.Put("thread", threadID, projection); err != nil {
			return nil, err
		}
		for _, item := range changed {
			event := Object{"id": fmt.Sprintf("%s:%s", auditID, compatString(item["id"])), "threadId": threadID, "occurredAt": time.Now().UTC().Format(time.RFC3339Nano), "type": "turn-item.updated", "payload": item}
			if _, err := tx.Emit(threadID, "domain", event); err != nil {
				return nil, err
			}
		}
		report.SnapshotSequence = tx.Sequence()
		return nil, nil
	})
	return report, err
}
