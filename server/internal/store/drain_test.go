package store

import (
	"errors"
	"testing"
)

func TestDrainRequiresExactHeldQueuePairs(t *testing.T) {
	ctx := t.Context()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, tc := range []struct{ name, change string }{
		{"valid", ""},
		{"working run", `UPDATE outbox SET status='working'`},
		{"unknown effect status", `UPDATE outbox SET status='other'`},
		{"other kind", `UPDATE outbox SET kind='restart'`},
		{"wrong id", `UPDATE outbox SET id='other'`},
		{"wrong payload run", `UPDATE outbox SET payload=json_set(payload,'$.runId','other')`},
		{"wrong payload thread", `UPDATE outbox SET payload=json_set(payload,'$.threadId','other')`},
		{"broken payload", `UPDATE outbox SET payload='{'`},
		{"missing effect", `DELETE FROM outbox`},
		{"completed effect", `UPDATE outbox SET status='completed'`},
		{"missing projection", `DELETE FROM records`},
		{"wrong projection", `UPDATE records SET body=json_set(body,'$.thread.id','other')`},
		{"wrong run thread", `UPDATE records SET body=json_set(body,'$.runs[0].threadId','other')`},
		{"duplicate", `UPDATE records SET body=json_set(body,'$.runs[#]',body->'runs'->0)`},
		{"unknown status", `UPDATE records SET body=json_set(body,'$.runs[0].status','unknown')`},
		{"missing hold", `UPDATE records SET body=json_remove(body,'$.runs[0].queueHeld')`},
		{"numeric hold", `UPDATE records SET body=json_set(body,'$.runs[0].queueHeld',1)`},
		{"active attempt", `UPDATE records SET body=json_set(body,'$.runs[0].activeAttemptId','attempt')`},
		{"running attempt", `UPDATE records SET body=json_set(body,'$.attempts',json('[{"status":"running"}]'))`},
		{"broken runs", `UPDATE records SET body=json_set(body,'$.runs',json('{}'))`},
		{"active sibling", `UPDATE records SET body=json_set(body,'$.runs[#]',json('{"status":"running"}'))`},
		{"pending approval", `UPDATE records SET body=json_set(body,'$.runtimeRequests',json('[{"status":"pending"}]'))`},
		{"unknown request", `UPDATE records SET body=json_set(body,'$.runtimeRequests',json('[{}]'))`},
		{"extra effect", `INSERT INTO outbox VALUES('other','interrupt','{}','pending','')`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := s.Update(ctx, "", nil, func(tx *Tx) (any, error) {
				if _, err := tx.tx.Exec(`DELETE FROM outbox`); err != nil {
					return nil, err
				}
				run := Object{"threadId": "t", "id": "r", "status": "queued", "queueHeld": true}
				if err := tx.Put("thread", "t", Object{"thread": Object{"id": "t"}, "runs": []Object{run, {"id": "old", "status": "rolled_back"}}, "runtimeRequests": []Object{{"status": "expired"}}, "attempts": []Object{{"status": "superseded"}}}); err != nil {
					return nil, err
				}
				if err := tx.Enqueue("r", "run", Object{"threadId": "t", "runId": "r"}); err != nil {
					return nil, err
				}
				if tc.change != "" {
					_, err := tx.tx.Exec(tc.change)
					return nil, err
				}
				return nil, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			resume, err := s.TryDrain(ctx)
			if err == nil {
				defer resume()
			}
			if tc.change != "" {
				if err == nil {
					t.Fatal("unexpected drain")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.ClaimEffect(ctx, "r"); !errors.Is(err, errDraining) {
				t.Fatalf("claim: %v", err)
			}
			if _, err := s.Update(ctx, "", nil, func(tx *Tx) (any, error) { return nil, tx.CompleteEffect("r") }); !errors.Is(err, errDraining) {
				t.Fatalf("write: %v", err)
			}
		})
	}
}
