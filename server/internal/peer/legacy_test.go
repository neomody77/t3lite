package peer

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestLegacyMetadataImportKeepsSecretsAndDoesNotResurrectUnlinkedRows(t *testing.T) {
	r := newRealm(t, "source")
	var calls atomic.Int32
	r.s.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		return nil, errors.New("fixture transport never opens a socket")
	})
	db, err := sql.Open("sqlite", filepath.Join(r.root, "userdata", "statev2.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`CREATE TABLE peer_environment_links(environment_id TEXT PRIMARY KEY,secret_name TEXT NOT NULL,label TEXT NOT NULL,urls_json TEXT NOT NULL,access TEXT NOT NULL,linked_at TEXT NOT NULL,expires_at TEXT NOT NULL,last_reached_at TEXT,last_error TEXT,fenced INTEGER NOT NULL DEFAULT 0)`)
	if err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{"legacy", "unfenced"} {
		name := "peer-link-" + strings.Repeat(string(rune('a'+i)), 32)
		path := filepath.Join(r.root, "userdata", "secrets", name+".bin")
		if err = os.WriteFile(path, []byte("fixture-opaque-peer-session"), 0600); err != nil {
			t.Fatal(err)
		}
		fence := 1
		if id == "unfenced" {
			fence = 0
		}
		_, err = db.Exec(`INSERT INTO peer_environment_links VALUES(?,?,?,?,?,?,?,?,?,?)`, id, name, id, `["http://127.0.0.1:1"]`, "read-only", time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano), time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano), nil, nil, fence)
		if err != nil {
			t.Fatal(err)
		}
	}
	count, err := r.s.ImportLegacy(context.Background())
	if err != nil || count != 2 {
		t.Fatal(count, err)
	}
	if calls.Load() != 0 {
		t.Fatal("metadata import contacted remote")
	}
	legacy, err := r.s.get(r.ctx, "legacy")
	if err != nil || legacy.SecretName != "peer-link-"+strings.Repeat("a", 32) || !legacy.Fenced {
		t.Fatal(legacy, err)
	}
	unfenced, err := r.s.get(r.ctx, "unfenced")
	if err != nil || unfenced.ExpiresAt.After(time.Now()) {
		t.Fatal("unfenced legacy link received new authority", err)
	}
	sourceBytes, err := os.ReadFile(filepath.Join(r.root, "userdata", "secrets", legacy.SecretName+".bin"))
	if err != nil || string(sourceBytes) != "fixture-opaque-peer-session" {
		t.Fatal("legacy secret was changed", err)
	}
	result, err := r.s.Unlink(r.ctx, "legacy")
	if err != nil || result["removed"] != true || result["endedThere"] != false {
		t.Fatal(result, err)
	}
	restarted, err := New(r.s.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	if _, err = restarted.get(r.ctx, "legacy"); err == nil {
		t.Fatal("restart resurrected old link")
	}
	count, err = restarted.ImportLegacy(r.ctx)
	if err != nil || count != 0 {
		t.Fatal(count, err)
	}
}
func TestNewImportsLegacyMetadataWithoutProbing(t *testing.T) {
	r := newRealm(t, "source")
	db, err := sql.Open("sqlite", filepath.Join(r.root, "userdata", "statev2.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`CREATE TABLE peer_environment_links(environment_id TEXT PRIMARY KEY,secret_name TEXT NOT NULL,label TEXT NOT NULL,urls_json TEXT NOT NULL,access TEXT NOT NULL,linked_at TEXT NOT NULL,expires_at TEXT NOT NULL,last_reached_at TEXT,last_error TEXT,fenced INTEGER NOT NULL DEFAULT 0)`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`INSERT INTO peer_environment_links VALUES(?,?,?,?,?,?,?,?,?,?)`, "legacy", "peer-link-"+strings.Repeat("c", 32), "fixture legacy", `["http://127.0.0.1:1"]`, "read-only", time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano), time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano), nil, nil, 1)
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	cfg := r.s.cfg
	cfg.HTTPClient = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		return nil, errors.New("fixture no-network transport")
	})}
	restarted, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	if calls.Load() != 0 {
		t.Fatal("constructor sent network request")
	}
	if _, err = restarted.get(r.ctx, "legacy"); err != nil {
		t.Fatal(err)
	}
}
