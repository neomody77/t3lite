package orchestration

import (
	"testing"

	"t3lite.local/server/internal/store"
)

func TestProjectUpdateShellRoundTrip(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	e, ctx := New(st), t.Context()
	if _, err := e.MutateProject(ctx, Object{"type": "project.create", "commandId": "create", "projectId": "project", "workspaceRoot": t.TempDir(), "title": "Project"}); err != nil {
		t.Fatal(err)
	}
	update := func(id string, fields Object) Object {
		t.Helper()
		fields["type"], fields["projectId"], fields["commandId"] = "project.update", "project", id
		if _, err := e.MutateProject(ctx, fields); err != nil {
			t.Fatal(err)
		}
		shell, err := New(e.Store).Shell(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return shell["projects"].([]Object)[0]
	}
	a, b := t.TempDir(), t.TempDir()
	first := update("pin", Object{"pinned": true, "faviconPath": "icon.png", "trackFolders": []any{Object{"path": a, "name": "A"}}})
	if first["pinnedAt"] != first["updatedAt"] || first["faviconPath"] != "icon.png" || len(Arr(first["trackedFolders"])) != 1 {
		t.Fatalf("pin and customize: %v", first)
	}
	second := update("archive", Object{"pinned": true, "archived": true, "trackFolders": []any{Object{"path": a, "name": "duplicate"}, Object{"path": b, "name": "B"}}})
	if second["pinnedAt"] != first["pinnedAt"] || second["archivedAt"] != second["updatedAt"] || len(Arr(second["trackedFolders"])) != 2 || Obj(Arr(second["trackedFolders"])[0])["name"] != "A" {
		t.Fatalf("archive and merge: %v", second)
	}
	third := update("unpin", Object{"pinned": false, "archived": true, "untrackFolders": []any{a}, "faviconPath": nil})
	if third["pinnedAt"] != nil || third["archivedAt"] != second["archivedAt"] || third["faviconPath"] != nil || len(Arr(third["trackedFolders"])) != 1 || Obj(Arr(third["trackedFolders"])[0])["path"] != b {
		t.Fatalf("unpin and remove: %v", third)
	}
	invalid := Object{
		"trackFolders": []any{Object{"path": "relative", "name": "bad"}},
		"faviconPath":  "../outside.png",
		"archived":     "false",
	}
	for key, value := range invalid {
		if _, err := e.MutateProject(ctx, Object{"type": "project.update", "commandId": "bad-" + key, "projectId": "project", "pinned": true, key: value}); err == nil {
			t.Errorf("invalid %s accepted", key)
		}
	}
	last := update("restore", Object{"archived": false})
	if last["pinnedAt"] != nil || last["archivedAt"] != nil || len(Arr(last["trackedFolders"])) != 1 {
		t.Fatalf("restore: %v", last)
	}
}
