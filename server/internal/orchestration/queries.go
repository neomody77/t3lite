package orchestration

import (
	"context"
	"errors"
	"sort"
	"time"

	"t3lite.local/server/internal/store"
)

func (e *Engine) Family(ctx context.Context, id string) (Object, error) {
	var result Object
	err := e.Store.View(ctx, func(tx *store.Tx) error {
		p, err := tx.Get("thread", id)
		if err != nil {
			return err
		}
		root := Text(Obj(Obj(p["thread"])["lineage"])["rootThreadId"])
		if root == "" {
			root = id
		}
		all, err := tx.ListThreadHeaders()
		if err != nil {
			return err
		}
		threads := []Object{}
		for _, header := range all {
			t := Obj(header["thread"])
			if t["deletedAt"] == nil && (Text(t["id"]) == root || Text(Obj(t["lineage"])["rootThreadId"]) == root) {
				full, err := tx.Get("thread", Text(t["id"]))
				if err != nil {
					return err
				}
				threads = append(threads, ShellThread(full))
			}
		}
		result = Object{"snapshotSequence": tx.Sequence(), "threads": threads}
		return nil
	})
	return result, err
}
func (e *Engine) WorktreeThreads(ctx context.Context, path string) (Object, error) {
	var ids = []string{}
	err := e.Store.View(ctx, func(tx *store.Tx) error {
		all, err := tx.ListThreadHeaders()
		if err != nil {
			return err
		}
		for _, p := range all {
			t := Obj(p["thread"])
			if t["deletedAt"] == nil && t["archivedAt"] == nil && t["worktreePath"] == path {
				ids = append(ids, Text(t["id"]))
			}
		}
		return nil
	})
	return Object{"threadIds": ids}, err
}
func parseTime(v any) time.Time { t, _ := time.Parse(time.RFC3339Nano, Text(v)); return t }
func (e *Engine) OlderSettled(ctx context.Context, input Object) (Object, error) {
	var result Object
	err := e.Store.View(ctx, func(tx *store.Tx) error {
		all, err := tx.ListThreadHeaders()
		if err != nil {
			return err
		}
		before := Obj(input["before"])
		cut := parseTime(before["settledAt"])
		if cut.IsZero() {
			return errors.New("invalid settled cursor")
		}
		ids := map[string]bool{}
		for _, v := range Arr(input["projectIds"]) {
			ids[Text(v)] = true
		}
		matched := []Object{}
		counts := map[string]int{}
		for _, header := range all {
			t := Obj(header["thread"])
			if t["deletedAt"] != nil || t["archivedAt"] != nil || t["settledOverride"] != "settled" || t["settledAt"] == nil {
				continue
			}
			if len(ids) > 0 && !ids[Text(t["projectId"])] {
				continue
			}
			when := parseTime(t["settledAt"])
			if when.After(cut) || (when.Equal(cut) && (Text(before["threadId"]) == "" || Text(t["id"]) <= Text(before["threadId"]))) {
				continue
			}
			counts[Text(t["projectId"])]++
			matched = append(matched, t)
		}
		sort.Slice(matched, func(i, j int) bool {
			a, b := parseTime(matched[i]["settledAt"]), parseTime(matched[j]["settledAt"])
			if a.Equal(b) {
				return Text(matched[i]["id"]) < Text(matched[j]["id"])
			}
			return a.After(b)
		})
		limit := integer(input["limit"])
		if limit < 0 || limit > 50 {
			return errors.New("invalid page limit")
		}
		cc := []Object{}
		if limit == 0 {
			for id, count := range counts {
				cc = append(cc, Object{"projectId": id, "count": count})
			}
			sort.Slice(cc, func(i, j int) bool { return Text(cc[i]["projectId"]) < Text(cc[j]["projectId"]) })
		}
		if len(matched) > limit {
			matched = matched[:limit]
		}
		threads := make([]Object, 0, len(matched))
		for _, t := range matched {
			full, err := tx.Get("thread", Text(t["id"]))
			if err != nil {
				return err
			}
			threads = append(threads, ShellThread(full))
		}
		result = Object{"snapshotSequence": tx.Sequence(), "threads": threads, "counts": cc}
		return nil
	})
	return result, err
}
func clip(s string, max int) string {
	n := 0
	for i, r := range s {
		size := 1
		if r > 0xFFFF {
			size = 2
		}
		if n+size > max {
			return s[:i]
		}
		n += size
	}
	return s
}
