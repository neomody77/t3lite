package orchestration

import (
	"context"
	"sort"

	"t3lite.local/server/internal/store"
)

func (e *Engine) ArchivedShell(ctx context.Context) (Object, error) {
	var out Object
	err := e.Store.View(ctx, func(tx *store.Tx) error {
		projects, err := tx.List("project")
		if err != nil {
			return err
		}
		headers, err := tx.ListThreadHeaders()
		if err != nil {
			return err
		}
		shells := []Object{}
		for _, project := range projects {
			if project["deletedAt"] != nil {
				continue
			}
			delete(project, "deletedAt")
			shells = append(shells, project)
		}
		threads := []Object{}
		for _, header := range headers {
			thread := Obj(header["thread"])
			if thread["deletedAt"] == nil && thread["archivedAt"] != nil {
				projection, err := tx.Get("thread", Text(thread["id"]))
				if err != nil {
					return err
				}
				threads = append(threads, ShellThread(projection))
			}
		}
		// Match Node's complete archive query; project shells include every undeleted project.
		sort.Slice(shells, func(i, j int) bool {
			a, b := Text(shells[i]["createdAt"]), Text(shells[j]["createdAt"])
			if a != b {
				return a < b
			}
			return Text(shells[i]["id"]) < Text(shells[j]["id"])
		})
		sort.Slice(threads, func(i, j int) bool {
			a, b := Text(threads[i]["updatedAt"]), Text(threads[j]["updatedAt"])
			if a != b {
				return a < b
			}
			return Text(threads[i]["id"]) < Text(threads[j]["id"])
		})
		out = Object{"schemaVersion": 2, "snapshotSequence": tx.Sequence(), "projects": shells, "threads": threads}
		return nil
	})
	return out, err
}
