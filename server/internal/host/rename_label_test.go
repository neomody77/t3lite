package host

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"

	"t3lite.local/server/internal/config"
	"t3lite.local/server/internal/orchestration"
	"t3lite.local/server/internal/store"
)

func newRenameLabelTestServer(t *testing.T) (*Server, func()) {
	t.Helper()
	base := t.TempDir()
	settings, err := config.New(base)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(base)
	if err != nil {
		t.Fatal(err)
	}
	engine := orchestration.New(st)
	srv := &Server{
		Config:   Config{BaseDir: base, EnvironmentID: "env-test", Label: "Test", Cwd: base},
		Settings: settings,
		Store:    st,
		Engine:   engine,
	}
	return srv, func() { _ = st.Close() }
}

func seedThreadRecord(t *testing.T, st *store.Store, id, updatedAt string, tags []any, extra Object) {
	t.Helper()
	thread := Object{
		"id":        id,
		"title":     id,
		"updatedAt": updatedAt,
		"tags":      tags,
	}
	for k, v := range extra {
		thread[k] = v
	}
	if _, err := st.Update(context.Background(), "", nil, func(tx *store.Tx) (any, error) {
		return nil, tx.Put("thread", id, Object{"thread": thread})
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRenameThreadLabelAtomicAndPreservesSettings(t *testing.T) {
	ctx := context.Background()
	srv, cleanup := newRenameLabelTestServer(t)
	defer cleanup()

	if _, err := srv.Settings.Update(Object{
		"folderThreadTags": []any{"Old", "Other"},
		"hiddenThreadTags": []any{"Old"},
	}, nil); err != nil {
		t.Fatal(err)
	}
	seedThreadRecord(t, srv.Store, "active", "2026-01-01T00:00:00Z", []any{"Old", "Keep"}, nil)
	seedThreadRecord(t, srv.Store, "settled", "2026-01-02T00:00:00Z", []any{"Old"}, Object{"settledOverride": "settled"})
	seedThreadRecord(t, srv.Store, "archived", "2026-01-03T00:00:00Z", []any{"Old"}, Object{"archivedAt": "2026-01-03T00:00:00Z"})
	seedThreadRecord(t, srv.Store, "deleted", "2026-01-04T00:00:00Z", []any{"Old"}, Object{"deletedAt": "2026-01-04T00:00:00Z"})

	res, err := srv.renameThreadLabel(ctx, Object{"oldTag": "Old", "newTag": "New"})
	if err != nil {
		t.Fatalf("renameThreadLabel failed: %v", err)
	}
	if res["renamedThreadCount"] != 3 {
		t.Fatalf("renamedThreadCount = %#v, want 3", res["renamedThreadCount"])
	}
	for id, want := range map[string]struct {
		updatedAt string
		tags      []any
	}{
		"active":   {"2026-01-01T00:00:00Z", []any{"New", "Keep"}},
		"settled":  {"2026-01-02T00:00:00Z", []any{"New"}},
		"archived": {"2026-01-03T00:00:00Z", []any{"New"}},
		"deleted":  {"2026-01-04T00:00:00Z", []any{"Old"}},
	} {
		var got Object
		if err := srv.Store.View(ctx, func(tx *store.Tx) error {
			rec, e := tx.Get("thread", id)
			if e != nil {
				return e
			}
			got = orchestration.Obj(rec["thread"])
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if got["updatedAt"] != want.updatedAt {
			t.Fatalf("%s updatedAt = %v, want %v", id, got["updatedAt"], want.updatedAt)
		}
		if !reflect.DeepEqual(got["tags"], want.tags) {
			t.Fatalf("%s tags = %#v, want %#v", id, got["tags"], want.tags)
		}
	}
	tagEvents := 0
	for _, id := range []string{"active", "settled", "archived"} {
		var events []store.Event
		if err := srv.Store.View(ctx, func(tx *store.Tx) error {
			var e error
			events, e = tx.ThreadEvents(id, 0, 100)
			return e
		}); err != nil {
			t.Fatal(err)
		}
		for _, ev := range events {
			if ev.Body["type"] == "thread.tags-updated" {
				tagEvents++
			}
		}
	}
	if tagEvents != 3 {
		raw, _ := json.Marshal(tagEvents)
		t.Fatalf("expected 3 thread.tags-updated events, got %s", raw)
	}
	settings := res["settings"].(Object)
	if !reflect.DeepEqual(settings["folderThreadTags"], []any{"New", "Other"}) {
		t.Fatalf("folderThreadTags = %#v", settings["folderThreadTags"])
	}
	if !reflect.DeepEqual(settings["hiddenThreadTags"], []any{"New"}) {
		t.Fatalf("hiddenThreadTags = %#v", settings["hiddenThreadTags"])
	}

	// Duplicate target rejected with zero partial writes.
	if _, err := srv.renameThreadLabel(ctx, Object{"oldTag": "New", "newTag": "Keep"}); err == nil {
		t.Fatal("expected duplicate label error")
	}
	// Missing old label rejected.
	if _, err := srv.renameThreadLabel(ctx, Object{"oldTag": "Missing", "newTag": "Fresh"}); err == nil {
		t.Fatal("expected missing label error")
	}
	// Empty folder-only label rename succeeds.
	if _, err := srv.renameThreadLabel(ctx, Object{"oldTag": "Other", "newTag": "EmptyRenamed"}); err != nil {
		t.Fatalf("empty folder rename failed: %v", err)
	}
	_ = filepath.Base(srv.Config.BaseDir)
	if !config.HasTagInSlice(srv.Settings.Get()["folderThreadTags"], "EmptyRenamed") {
		t.Fatalf("expected EmptyRenamed in folderThreadTags: %#v", srv.Settings.Get()["folderThreadTags"])
	}
}
