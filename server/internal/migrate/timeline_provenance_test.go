package migrate

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"net/url"
	"os"
	"reflect"
	"testing"

	"t3lite.local/server/internal/store"
)

func openFixtureSource(path string) (*sql.DB, error) {
	source := url.URL{Scheme: "file", Path: path}
	return sql.Open("sqlite", source.String())
}

func pinnedSource(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(raw)
	return hex.EncodeToString(hash[:])
}

func importedOrdinalFixture(t *testing.T) (*store.Store, string, string, object) {
	t.Helper()
	path, db := fixture(t)
	if _, err := db.Exec("UPDATE " + prefix + "turn_items SET ordinal=ordinal*1000000,payload_json=json_set(payload_json,'$.ordinal',ordinal*1000000)"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	hash := pinnedSource(t, path)
	destination, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { destination.Close() })
	if _, err := Import(context.Background(), path, destination); err != nil {
		t.Fatal(err)
	}
	var imported object
	if err := destination.View(context.Background(), func(tx *store.Tx) error {
		var err error
		imported, err = tx.Get("thread", "thread")
		if err != nil {
			return err
		}
		for _, kind := range []string{"node.retained.threads", "node.retained.turn_items"} {
			rows, err := tx.List(kind)
			if err != nil {
				return err
			}
			if len(rows) != 0 {
				t.Fatal("real importer unexpectedly retained normal projection rows")
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_, err = destination.Update(context.Background(), "", nil, func(tx *store.Tx) (any, error) {
		p, err := tx.Get("thread", "thread")
		if err != nil {
			return nil, err
		}
		items := p["turnItems"].([]any)
		for _, kind := range []string{"user_message", "assistant_message"} {
			item := fixtureItem("go-"+kind, kind, len(items))
			item["runId"] = "run-done"
			item["messageId"], item["text"], item["streaming"] = "go-message-"+kind, "synthetic post-import message", false
			if kind == "user_message" {
				item["createdBy"], item["creationSource"], item["inputIntent"], item["attachments"] = "user", "web", "turn_start", []any{}
			}
			items = append(items, item)
			if _, err := tx.Emit("thread", "domain", object{"id": "creation:" + text(item["id"]), "threadId": "thread", "occurredAt": stamp, "type": "turn-item.updated", "payload": item}); err != nil {
				return nil, err
			}
		}
		p["turnItems"] = items
		visible := []any{}
		for index, value := range items {
			item := obj(value)
			visible = append(visible, object{"position": index, "visibility": "local", "sourceThreadId": "thread", "sourceItemId": item["id"], "item": item})
		}
		p["visibleTurnItems"] = visible
		return nil, tx.Put("thread", "thread", p)
	})
	if err != nil {
		t.Fatal(err)
	}
	return destination, path, hash, imported
}

func TestTimelineRepairUsesRealImporterAndPinnedOriginalSource(t *testing.T) {
	destination, path, hash, imported := importedOrdinalFixture(t)
	ctx := context.Background()
	if _, err := destination.RepairTimelineOrdinals(ctx, "thread", false); err == nil {
		t.Fatal("missing original source should refuse repair")
	}
	provenance, err := ReadTimelineImportProvenance(ctx, path, hash, "thread")
	if err != nil {
		t.Fatal(err)
	}
	dry, err := destination.RepairTimelineOrdinals(ctx, "thread", false, provenance)
	if err != nil || dry.ChangedItems != 2 || dry.SourceSHA256 != hash {
		t.Fatalf("real imported dry run: %+v %v", dry, err)
	}
	applied, err := destination.RepairTimelineOrdinals(ctx, "thread", true, provenance)
	if err != nil || applied.ChangedItems != 2 || applied.SnapshotSequence != dry.SnapshotSequence+2 {
		t.Fatalf("real imported apply: %+v %v", applied, err)
	}
	if err := destination.View(ctx, func(tx *store.Tx) error {
		p, err := tx.Get("thread", "thread")
		if err != nil {
			return err
		}
		for _, key := range []string{"messages", "runs", "providerThreads", "providerSessions"} {
			if !reflect.DeepEqual(p[key], imported[key]) {
				t.Fatalf("changed imported %s", key)
			}
		}
		items := p["turnItems"].([]any)
		sourceItems := imported["turnItems"].([]any)
		if !reflect.DeepEqual(items[:len(sourceItems)], sourceItems) {
			t.Fatal("changed correct imported items")
		}
		max := number(obj(sourceItems[len(sourceItems)-1])["ordinal"])
		if number(obj(items[len(sourceItems)])["ordinal"]) != max+1 || number(obj(items[len(sourceItems)+1])["ordinal"]) != max+2 {
			t.Fatal("did not rebase Go suffix above imported maximum")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	again, err := destination.RepairTimelineOrdinals(ctx, "thread", true, provenance)
	if err != nil || again.ChangedItems != 0 || again.SnapshotSequence != applied.SnapshotSequence {
		t.Fatalf("not idempotent: %+v %v", again, err)
	}
	if pinnedSource(t, path) != hash {
		t.Fatal("read-only provenance changed the original Node backup")
	}
}

func TestTimelineProvenanceRejectsWrongPartialOrUnpinnedSources(t *testing.T) {
	for _, scenario := range []string{"missing-pin", "wrong-pin", "wrong-counts", "wrong-binding", "missing-table", "missing-derived", "wrong-ordinal", "unknown-table", "missing-target", "column-mismatch", "pending-transcript", "nonempty-wal"} {
		t.Run(scenario, func(t *testing.T) {
			destination, path, hash, _ := importedOrdinalFixture(t)
			switch scenario {
			case "missing-pin":
				hash = ""
			case "wrong-pin":
				hash = "0000000000000000000000000000000000000000000000000000000000000000"
			case "nonempty-wal":
				if err := os.WriteFile(path+"-wal", []byte("uncheckpointed"), 0600); err != nil {
					t.Fatal(err)
				}
			default:
				db, err := openFixtureSource(path)
				if err != nil {
					t.Fatal(err)
				}
				var statement string
				switch scenario {
				case "wrong-counts":
					statement = "DELETE FROM " + prefix + "messages WHERE message_id='answer'"
				case "wrong-binding":
					statement = "UPDATE " + prefix + "turn_items SET payload_json=json_set(payload_json,'$.providerThreadId','another-provider') WHERE thread_id='thread'"
				case "missing-table":
					statement = "DROP TABLE " + prefix + "plans"
				case "missing-derived":
					statement = "DROP TABLE " + prefix + "metadata"
				case "wrong-ordinal":
					statement = "UPDATE " + prefix + "turn_items SET ordinal=ordinal+1,payload_json=json_set(payload_json,'$.ordinal',ordinal+1) WHERE thread_id='thread'"
				case "unknown-table":
					statement = "CREATE TABLE " + prefix + "unknown_extra (id TEXT)"
				case "missing-target":
					statement = "DELETE FROM " + prefix + "threads WHERE thread_id='thread'"
				case "column-mismatch":
					statement = "UPDATE " + prefix + "turn_items SET payload_json=json_set(payload_json,'$.ordinal',999) WHERE thread_id='thread'"
				case "pending-transcript":
					statement = "CREATE TABLE IF NOT EXISTS timeline_fixture_pending (id TEXT)"
				}
				if _, err := db.Exec(statement); err != nil {
					db.Close()
					t.Fatal(err)
				}
				if scenario == "pending-transcript" {
					if _, err := db.Exec("DROP TABLE IF EXISTS orchestration_v2_legacy_imports"); err != nil {
						t.Fatal(err)
					}
					if _, err := db.Exec("CREATE TABLE orchestration_v2_legacy_imports (transcript_imported_at TEXT)"); err != nil {
						t.Fatal(err)
					}
					if _, err := db.Exec("INSERT INTO orchestration_v2_legacy_imports VALUES(NULL)"); err != nil {
						t.Fatal(err)
					}
				}
				if err := db.Close(); err != nil {
					t.Fatal(err)
				}
				hash = pinnedSource(t, path)
			}
			provenance, err := ReadTimelineImportProvenance(context.Background(), path, hash, "thread")
			if err == nil {
				_, err = destination.RepairTimelineOrdinals(context.Background(), "thread", true, provenance)
			}
			if err == nil {
				t.Fatal("accepted unproven Node source")
			}
			if err := destination.View(context.Background(), func(tx *store.Tx) error {
				rows, err := tx.List("timeline-ordinal-audit")
				if len(rows) != 0 {
					t.Fatal("rejected provenance left an audit/write")
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
