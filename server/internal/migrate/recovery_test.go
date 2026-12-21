package migrate

import (
	"context"
	"errors"
	"sync"
	"testing"

	"t3lite.local/server/internal/store"
)

func TestImportRetiresRequestsAndPreservesUnboundProviderData(t *testing.T) {
	path, db := fixture(t)
	if _, err := db.Exec("UPDATE "+prefix+"provider_threads SET payload_json=json_set(payload_json,'$.pendingBackgroundTasks',json(?))", `[{"kind":"command","taskId":"background-command","description":"Synthetic work"}]`); err != nil {
		t.Fatal(err)
	}
	session := clone(fixturePayloads()["providerSessions"][0])
	session["id"] = "unbound-session"
	for _, spec := range tables {
		if spec.field == "providerSessions" {
			insertPayload(t, db, spec, session)
		}
	}
	if _, err := db.Exec("UPDATE " + prefix + "provider_sessions SET thread_id=NULL WHERE provider_session_id='unbound-session'"); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"secret_request", "link_request"} {
		item := fixtureItem(kind, kind, 7)
		item["status"] = "waiting"
		item["reason"] = "Synthetic request"
		if kind == "secret_request" {
			item["label"] = "Synthetic value"
			item["secretStatus"] = "pending"
		} else {
			item["linkStatus"] = "pending"
		}
		for _, spec := range tables {
			if spec.field == "turnItems" {
				insertPayload(t, db, spec, item)
			}
		}
	}
	db.Close()
	s := testStore(t)
	report, err := Import(context.Background(), path, s)
	if err != nil {
		t.Fatal(err)
	}
	if report.Counts["retainedAuxiliaryProviderRecords"] != 2 {
		t.Fatalf("auxiliary records missing: %+v", report.Counts)
	}
	var root object
	err = s.View(context.Background(), func(tx *store.Tx) error {
		var e error
		root, e = tx.Get("thread", "thread")
		if e != nil {
			return e
		}
		if len(wireRows(root["providerSessions"])) != 1 {
			t.Fatal("unbound session attached to an unrelated thread")
		}
		providerThread := obj(wireRows(root["providerThreads"])[0])
		if len(wireRows(providerThread["pendingBackgroundTasks"])) != 0 {
			t.Fatal("lost process still shown as pending work")
		}
		retained, e := tx.Get("node.retained.retired_provider_work", "provider-thread")
		if e != nil {
			return e
		}
		if len(wireRows(retained["pendingBackgroundTasks"])) != 1 {
			t.Fatal("retired background work details lost")
		}
		detached, e := tx.Get("node.retained.provider_sessions", "unbound-session")
		if e != nil {
			return e
		}
		if detached["id"] != "unbound-session" {
			t.Fatal("unbound session lost")
		}
		for _, r := range wireRows(root["turnItems"]) {
			item := obj(r)
			if item["secretStatus"] == "pending" || item["linkStatus"] == "pending" || item["streaming"] == true {
				t.Fatal("request or stream remained active")
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	verifyContracts(t, object{"projects": []object{}, "threads": []object{root}})
}

func TestConcurrentImportCommitsOnceAndSurvivesReopen(t *testing.T) {
	path, db := fixture(t)
	db.Close()
	base := t.TempDir()
	s, err := store.Open(base)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() { defer wg.Done(); _, e := Import(context.Background(), path, s); results <- e }()
	}
	wg.Wait()
	close(results)
	successes, refusals := 0, 0
	for e := range results {
		if e == nil {
			successes++
		} else if errors.Is(e, ErrDestinationNotEmpty) {
			refusals++
		} else {
			t.Fatal(e)
		}
	}
	if successes != 1 || refusals != 1 {
		t.Fatalf("imports committed %d times, refused %d times", successes, refusals)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := store.Open(base)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if err = reopened.View(context.Background(), func(tx *store.Tx) error {
		rows, e := tx.List("thread")
		if e != nil {
			return e
		}
		if len(rows) != 2 {
			t.Fatal("reopened store lost imported threads")
		}
		root, e := tx.Get("thread", "thread")
		if e != nil {
			return e
		}
		for _, run := range wireRows(root["runs"]) {
			switch obj(run)["status"] {
			case "queued", "running", "waiting", "starting", "preparing":
				t.Fatal("restart could resume imported run")
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestImportCancellationAndNilDestination(t *testing.T) {
	if _, err := Import(context.Background(), "anything", nil); err == nil {
		t.Fatal("nil destination accepted")
	}
	path, db := fixture(t)
	db.Close()
	s := testStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Import(ctx, path, s); err == nil {
		t.Fatal("cancelled import succeeded")
	}
	if err := s.View(context.Background(), func(tx *store.Tx) error {
		empty, e := tx.IsEmpty()
		if e != nil {
			return e
		}
		if !empty {
			t.Fatal("cancelled import wrote destination")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
