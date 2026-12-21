package host

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"

	"t3lite.local/server/internal/orchestration"
	"t3lite.local/server/internal/store"
)

func archiveFixture(t *testing.T) (*Server, context.Context) {
	t.Helper()
	ctx := context.Background()
	base := t.TempDir()
	s, err := New(ctx, Config{BaseDir: base, Cwd: base, EnvironmentID: "archive-fixture", BaseURL: "http://fixture.invalid"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, ctx
}

func archiveSnapshot(t *testing.T, s *Server, ctx context.Context) Object {
	t.Helper()
	value, err := s.unary(ctx, "orchestration.getArchivedShellSnapshot", Object{})
	if err != nil {
		t.Fatal(err)
	}
	return value.(Object)
}

func archiveCodec(t *testing.T, fixture Object) {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	evidence := os.Getenv("T3_ARCHIVE_EVIDENCE_DIR")
	if evidence == "" {
		evidence = t.TempDir()
	}
	if err := os.MkdirAll(evidence, 0700); err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(evidence, t.Name()+".json")
	data, err := json.Marshal(fixture)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(name, data, 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("node", filepath.Join(filepath.Dir(file), "testdata", "archive-oracle.mjs"), name)
	cmd.Dir = filepath.Clean(filepath.Join(filepath.Dir(file), "../../../clients/web"))
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("original archive codec: %v\n%.5000s", err, output)
	}
}

func TestArchivedShellEmptyOriginalCodec(t *testing.T) {
	s, ctx := archiveFixture(t)
	snapshot := archiveSnapshot(t, s, ctx)
	archiveCodec(t, Object{"snapshot": snapshot, "projectIds": []string{}, "threadIds": []string{}})
}

func TestArchivedShellAssociationsAndOrdering(t *testing.T) {
	s, ctx := archiveFixture(t)
	for _, id := range []string{"a-new", "z-old", "b-old", "archived-project", "deleted-project", "no-threads"} {
		if _, err := s.Engine.MutateProject(ctx, Object{"type": "project.create", "commandId": "create-" + id, "projectId": id, "workspaceRoot": s.Config.Cwd, "title": id}); err != nil {
			t.Fatal(err)
		}
	}
	for _, pair := range [][2]string{{"a-newer", "a-new"}, {"z-older", "z-old"}, {"b-older", "z-old"}, {"archived-project-thread", "archived-project"}, {"active", "z-old"}, {"deleted", "z-old"}} {
		if _, err := s.Engine.Dispatch(ctx, Object{"type": "thread.create", "commandId": "create-" + pair[0], "threadId": pair[0], "projectId": pair[1], "title": pair[0], "modelSelection": Object{"instanceId": "fixture", "model": "offline"}}); err != nil {
			t.Fatal(err)
		}
	}
	_, err := s.Store.Update(ctx, "", Object{}, func(tx *store.Tx) (any, error) {
		for _, id := range []string{"a-new", "z-old", "b-old", "archived-project", "deleted-project", "no-threads"} {
			p, err := tx.Get("project", id)
			if err != nil {
				return nil, err
			}
			p["createdAt"] = "2026-01-01T00:00:00.000Z"
			if id == "a-new" {
				p["createdAt"] = "2026-02-01T00:00:00.000Z"
			}
			if id == "archived-project" {
				p["archivedAt"] = "2026-03-01T00:00:00.000Z"
			}
			if id == "deleted-project" {
				p["deletedAt"] = "2026-03-01T00:00:00.000Z"
			}
			if err = tx.Put("project", id, p); err != nil {
				return nil, err
			}
		}
		for _, id := range []string{"a-newer", "z-older", "b-older", "archived-project-thread", "active", "deleted"} {
			p, err := tx.Get("thread", id)
			if err != nil {
				return nil, err
			}
			th := orchestration.Obj(p["thread"])
			th["updatedAt"] = "2026-01-01T00:00:00.000Z"
			if id == "a-newer" {
				th["updatedAt"] = "2026-02-01T00:00:00.000Z"
			}
			if id != "active" {
				th["archivedAt"] = "2026-03-01T00:00:00.000Z"
			}
			if id == "deleted" {
				th["deletedAt"] = "2026-03-01T00:00:00.000Z"
			}
			if err = tx.Put("thread", id, p); err != nil {
				return nil, err
			}
		}
		return nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	before, err := s.Engine.Shell(ctx)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := archiveSnapshot(t, s, ctx)
	archiveCodec(t, Object{"snapshot": snapshot, "projectIds": []string{"archived-project", "b-old", "no-threads", "z-old", "a-new"}, "threadIds": []string{"archived-project-thread", "b-older", "z-older", "a-newer"}, "associations": Object{"archived-project-thread": "archived-project", "b-older": "z-old", "z-older": "z-old", "a-newer": "a-new"}})
	after, err := s.Engine.Shell(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Fatal("archive read mutated stored state or sequence")
	}
	if snapshot["snapshotSequence"] != before["snapshotSequence"] {
		t.Fatal("archive sequence differs from atomic shell read")
	}
}

func TestArchivedShellReadFailureOriginalCodec(t *testing.T) {
	s, ctx := archiveFixture(t)
	if err := s.Store.Close(); err != nil {
		t.Fatal(err)
	}
	value, err := s.unary(ctx, "orchestration.getArchivedShellSnapshot", Object{})
	if err == nil || value != nil {
		t.Fatalf("read failure became success: value=%v error=%v", value, err)
	}
	archiveCodec(t, Object{"error": s.rpcError("orchestration.getArchivedShellSnapshot", Object{}, err)})
}
