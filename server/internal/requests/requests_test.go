package requests

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"t3lite.local/server/internal/store"
)

const fixtureSecret = "synthetic-retained-answer-value"

func fixtureService(t *testing.T) (*Service, *store.Store) {
	t.Helper()
	base := t.TempDir()
	db, e := store.Open(base)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = db.Close() })
	s, e := New(Config{BaseDir: base, Store: db, Settings: func() Object { return Object{"agentFeedback": Object{"mode": "on-request"}} }, Now: func() time.Time { return time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC) }})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = s.Close() })
	seed(t, db, "thread", nil)
	return s, db
}
func seed(t *testing.T, db *store.Store, thread string, fields []any) {
	t.Helper()
	secret := Object{"id": "turn-item:secret-request:fixture", "threadId": thread, "runId": "run", "nodeId": "node", "type": "secret_request", "status": "waiting", "secretStatus": "pending", "label": "Fixture value", "reason": "Fixture only", "ordinal": 0}
	if fields != nil {
		secret["fields"] = fields
	}
	feedback := Object{"id": feedbackPrefix + "fixture", "threadId": thread, "runId": "run", "nodeId": "node", "type": "feedback_request", "status": "waiting", "feedbackStatus": "pending", "ordinal": 1, "preview": Object{"kind": "other", "subject": "Fixture report", "expected": "expected", "actual": "actual", "workaround": "none", "trace": Object{"turns": 1, "textTurns": 1, "truncated": false, "entries": []any{}}}, "conversationTrace": Object{"turns": 1, "textTurns": 1, "truncated": false, "entries": []any{Object{"turn": 1, "type": "user", "text": "synthetic conversation"}}}}
	p := Object{"thread": Object{"id": thread, "projectId": "project", "snoozedUntil": nil}, "runs": []any{Object{"id": "run", "status": "running", "rootNodeId": "node"}}, "turnItems": []any{secret, feedback}, "visibleTurnItems": []any{Object{"position": 0, "visibility": "local", "sourceThreadId": thread, "sourceItemId": secret["id"], "item": secret}, Object{"position": 1, "visibility": "local", "sourceThreadId": thread, "sourceItemId": feedback["id"], "item": feedback}}}
	if _, e := db.Update(t.Context(), "", nil, func(tx *store.Tx) (any, error) { return nil, tx.Put("thread", thread, p) }); e != nil {
		t.Fatal(e)
	}
}
func mutate(t *testing.T, db *store.Store, fn func(Object)) {
	t.Helper()
	_, e := db.Update(t.Context(), "", nil, func(tx *store.Tx) (any, error) {
		p, e := tx.Get("thread", "thread")
		if e != nil {
			return nil, e
		}
		fn(p)
		return nil, tx.Put("thread", "thread", p)
	})
	if e != nil {
		t.Fatal(e)
	}
}
func secretPayload(answer Object) Object {
	return Object{"threadId": "thread", "turnItemId": "turn-item:secret-request:fixture", "answer": answer}
}
func feedbackPayload(answer string, conversation bool) Object {
	return Object{"threadId": "thread", "turnItemId": feedbackPrefix + "fixture", "answer": answer, "includeConversation": conversation}
}
func wantReason(t *testing.T, e error, tag, reason string) {
	t.Helper()
	var wire *Error
	if !errors.As(e, &wire) || wire.Tag != tag || wire.Reason != reason {
		t.Fatalf("expected %s/%s; received %T", tag, reason, e)
	}
}
func loadFixture(t *testing.T, db *store.Store) Object {
	t.Helper()
	var p Object
	e := db.View(t.Context(), func(tx *store.Tx) error { var e error; p, e = tx.Get("thread", "thread"); return e })
	if e != nil {
		t.Fatal(e)
	}
	return p
}
func TestSecretAnswerIsDurablePrivateAndConsumedOnce(t *testing.T) {
	s, db := fixtureService(t)
	changes, unsubscribe := db.Subscribe()
	defer unsubscribe()
	p := secretPayload(Object{"type": "save", "secret": "  " + fixtureSecret + "  ", "value": "ignored"})
	if e := s.AnswerSecret(t.Context(), p); e != nil {
		t.Fatal(e)
	}
	<-changes
	wantReason(t, s.AnswerSecret(t.Context(), p), "SecretRequestError", "already_answered")
	projection := loadFixture(t, db)
	if find(projection, "turnItems", "turn-item:secret-request:fixture")["secretStatus"] != "saved" {
		t.Fatal("saved status not recorded")
	}
	events, e := db.Events(t.Context(), 0, "thread", 100)
	if e != nil || len(events) != 1 {
		t.Fatal("status event missing")
	}
	encoded, _ := json.Marshal(events)
	if bytes.Contains(encoded, []byte(fixtureSecret)) {
		t.Fatal("secret entered event stream")
	}
	encoded, _ = json.Marshal(projection)
	if bytes.Contains(encoded, []byte(fixtureSecret)) {
		t.Fatal("secret entered projection")
	}
	refs, e := s.SavedRefs(t.Context(), "thread", "turn-item:secret-request:fixture")
	if e != nil {
		t.Fatal(e)
	}
	ref := refs[""]
	if !validRef(ref) {
		t.Fatal("invalid one-use ref")
	}
	if _, e = s.Consume(t.Context(), ref, "another-project"); e != nil {
		wantReason(t, e, "SecretRequestError", "ref_unavailable")
	} else {
		t.Fatal("cross-project read succeeded")
	}
	if e = s.Close(); e != nil {
		t.Fatal(e)
	}
	reopened, e := New(s.config)
	if e != nil {
		t.Fatal(e)
	}
	defer reopened.Close()
	var used atomic.Int32
	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			value, e := reopened.Consume(context.Background(), ref, "project")
			if e == nil {
				if value != fixtureSecret {
					t.Error("secret value changed")
				}
				used.Add(1)
			} else {
				var typed *Error
				if !errors.As(e, &typed) || typed.Reason != "ref_unavailable" {
					t.Error("unexpected consume failure")
				}
			}
		}()
	}
	wg.Wait()
	if used.Load() != 1 {
		t.Fatal("secret ref was not one-use")
	}
	e = filepath.WalkDir(filepath.Join(s.config.BaseDir, "userdata"), func(path string, d os.DirEntry, e error) error {
		if e != nil || d.IsDir() {
			return e
		}
		b, e := os.ReadFile(path)
		if e != nil {
			return e
		}
		if bytes.Contains(b, []byte(fixtureSecret)) {
			t.Error("plaintext secret found outside the consuming call")
		}
		return nil
	})
	if e != nil {
		t.Fatal(e)
	}
}
func TestSecretFieldsMismatchCancellationAndReference(t *testing.T) {
	s, db := fixtureService(t)
	fields := []any{Object{"name": "email", "label": "Email", "secret": false}, Object{"name": "token", "label": "Token", "secret": true}}
	seed(t, db, "thread", fields)
	wantReason(t, s.AnswerSecret(t.Context(), secretPayload(Object{"type": "save", "secret": fixtureSecret})), "SecretRequestError", "fields_mismatch")
	wantReason(t, s.AnswerSecret(t.Context(), secretPayload(Object{"type": "save", "values": Object{"email": "fixture", "token": fixtureSecret, "extra": "fixture"}})), "SecretRequestError", "fields_mismatch")
	wantReason(t, s.AnswerSecret(t.Context(), secretPayload(Object{"type": "reference", "reference": Object{"provider": "fixture", "reference": "path"}})), "SecretRequestError", "fields_mismatch")
	if e := s.AnswerSecret(t.Context(), secretPayload(Object{"type": "save", "values": Object{"email": "fixture@example.invalid", "token": fixtureSecret}})); e != nil {
		t.Fatal(e)
	}
	refs, e := s.SavedRefs(t.Context(), "thread", "turn-item:secret-request:fixture")
	if e != nil || len(refs) != 2 || refs["email"] == refs["token"] {
		t.Fatal("field refs are not separate")
	}
	seed(t, db, "thread", nil)
	s.config.ResolveReference = func(ctx context.Context, reference Object) (string, error) {
		mutate(t, db, func(p Object) { find(p, "turnItems", "turn-item:secret-request:fixture")["secretStatus"] = "cancelled" })
		return fixtureSecret, nil
	}
	wantReason(t, s.AnswerSecret(t.Context(), secretPayload(Object{"type": "reference", "reference": Object{"provider": "fixture", "reference": "path"}})), "SecretRequestError", "agent_stopped")
	if _, e := s.root.Stat(vaultPath(s.ref("thread", "turn-item:secret-request:fixture", ""))); !os.IsNotExist(e) {
		t.Fatal("cancelled answer retained secret material")
	}
}
func TestSecretUnknownStoppedDeclineAndExpiry(t *testing.T) {
	for _, status := range []string{"completed", "failed", "cancelled", "interrupted", "rolled_back"} {
		t.Run(status, func(t *testing.T) {
			s, db := fixtureService(t)
			mutate(t, db, func(p Object) { find(p, "runs", "run")["status"] = status })
			wantReason(t, s.AnswerSecret(t.Context(), secretPayload(Object{"type": "save", "secret": fixtureSecret})), "SecretRequestError", "agent_stopped")
		})
	}
	s, db := fixtureService(t)
	unknown := secretPayload(Object{"type": "decline"})
	unknown["turnItemId"] = "missing"
	wantReason(t, s.AnswerSecret(t.Context(), unknown), "SecretRequestError", "not_found")
	unknown["threadId"] = "missing-thread"
	wantReason(t, s.AnswerSecret(t.Context(), unknown), "SecretRequestError", "load_failed")
	if e := s.AnswerSecret(t.Context(), secretPayload(Object{"type": "decline", "secret": fixtureSecret})); e != nil {
		t.Fatal(e)
	}
	if find(loadFixture(t, db), "turnItems", "turn-item:secret-request:fixture")["secretStatus"] != "declined" {
		t.Fatal("decline missing")
	}
	wantReason(t, s.AnswerSecret(t.Context(), secretPayload(Object{"type": "decline"})), "SecretRequestError", "already_answered")
	seed(t, db, "thread", nil)
	wantReason(t, s.AnswerSecret(t.Context(), secretPayload(Object{"type": "reference", "reference": Object{"provider": "fixture", "reference": "path"}})), "SecretRequestError", "reference_unreadable")
	if e := s.AnswerSecret(t.Context(), secretPayload(Object{"type": "save", "secret": fixtureSecret})); e != nil {
		t.Fatal(e)
	}
	refs, e := s.SavedRefs(t.Context(), "thread", "turn-item:secret-request:fixture")
	if e != nil {
		t.Fatal(e)
	}
	oldNow := s.config.Now
	s.config.Now = func() time.Time { return oldNow().Add(24*time.Hour + time.Millisecond) }
	_, e = s.Consume(t.Context(), refs[""], "project")
	wantReason(t, e, "SecretRequestError", "ref_expired")
	_, e = s.Consume(t.Context(), refs[""], "project")
	wantReason(t, e, "SecretRequestError", "ref_unavailable")
}
func TestFeedbackDeclineAfterRunEndsAndNoHookNeverSends(t *testing.T) {
	s, db := fixtureService(t)
	mutate(t, db, func(p Object) { find(p, "runs", "run")["status"] = "completed" })
	if e := s.AnswerFeedback(t.Context(), feedbackPayload("decline", false)); e != nil {
		t.Fatal(e)
	}
	item := find(loadFixture(t, db), "turnItems", feedbackPrefix+"fixture")
	if item["feedbackStatus"] != "declined" || item["conversationTrace"] != nil {
		t.Fatal("decline retained unapproved conversation")
	}
	wantReason(t, s.AnswerFeedback(t.Context(), feedbackPayload("decline", false)), "AgentFeedbackRequestError", "already_answered")
	seed(t, db, "thread", nil)
	wantReason(t, s.AnswerFeedback(t.Context(), feedbackPayload("send", true)), "AgentFeedbackRequestError", "record_failed")
	if find(loadFixture(t, db), "turnItems", feedbackPrefix+"fixture")["feedbackStatus"] != "pending" {
		t.Fatal("missing delivery hook pretended to settle")
	}
	s.config.Settings = func() Object { return Object{"agentFeedback": Object{"mode": "off"}} }
	wantReason(t, s.AnswerFeedback(t.Context(), feedbackPayload("send", true)), "AgentFeedbackRequestError", "feedback_off")
	if find(loadFixture(t, db), "turnItems", feedbackPrefix+"fixture")["feedbackStatus"] != "cancelled" {
		t.Fatal("disabled feedback card was not closed")
	}
}
func TestFeedbackApprovalContentClaimRecoveryAndConcurrency(t *testing.T) {
	for _, include := range []bool{false, true} {
		t.Run(map[bool]string{false: "outline", true: "conversation"}[include], func(t *testing.T) {
			s, db := fixtureService(t)
			var calls atomic.Int32
			s.config.DeliverFeedback = func(ctx context.Context, report Object) (bool, error) {
				calls.Add(1)
				entries := arr(obj(report["trace"])["entries"])
				if include && len(entries) != 1 || !include && len(entries) != 0 {
					t.Error("conversation choice was not respected")
				}
				return true, nil
			}
			var wg sync.WaitGroup
			var successes atomic.Int32
			for range 10 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					e := s.AnswerFeedback(context.Background(), feedbackPayload("send", include))
					if e == nil {
						successes.Add(1)
					} else {
						var typed *Error
						if !errors.As(e, &typed) || typed.Reason != "already_answered" {
							t.Error("unexpected repeat feedback error")
						}
					}
				}()
			}
			wg.Wait()
			if calls.Load() != 1 || successes.Load() != 1 || find(loadFixture(t, db), "turnItems", feedbackPrefix+"fixture")["feedbackStatus"] != "sent" {
				t.Fatal("feedback answer was not consumed once")
			}
		})
	}
	s, db := fixtureService(t)
	calls := 0
	s.config.DeliverFeedback = func(context.Context, Object) (bool, error) {
		calls++
		return false, errors.New("synthetic delivery interruption")
	}
	wantReason(t, s.AnswerFeedback(t.Context(), feedbackPayload("send", false)), "AgentFeedbackRequestError", "record_failed")
	s.config.DeliverFeedback = nil
	if e := s.AnswerFeedback(t.Context(), feedbackPayload("send", true)); e != nil {
		t.Fatal(e)
	}
	if calls != 1 || find(loadFixture(t, db), "turnItems", feedbackPrefix+"fixture")["feedbackStatus"] != "sent" {
		t.Fatal("claimed feedback was redelivered instead of recovered")
	}
}
func TestFeedbackRefusalDropsUnsentConversationFromCard(t *testing.T) {
	s, db := fixtureService(t)
	s.config.DeliverFeedback = func(context.Context, Object) (bool, error) { return false, nil }
	if e := s.AnswerFeedback(t.Context(), feedbackPayload("send", true)); e != nil {
		t.Fatal(e)
	}
	card := find(loadFixture(t, db), "turnItems", feedbackPrefix+"fixture")
	if card["feedbackStatus"] != "cancelled" || len(arr(obj(obj(card["preview"])["trace"])["entries"])) != 0 || card["conversationTrace"] != nil {
		t.Fatal("refused delivery retained conversation text in the card")
	}
}

func TestRefFormatTamperingAndClosedCards(t *testing.T) {
	s, db := fixtureService(t)
	for _, ref := range []string{"", "secret-ref:FFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFF", "secret-ref:../outside"} {
		_, e := s.Consume(t.Context(), ref, "project")
		wantReason(t, e, "SecretRequestError", "invalid_ref")
	}
	mutate(t, db, func(p Object) {
		find(p, "turnItems", "turn-item:secret-request:fixture")["secretStatus"] = "cancelled"
		find(p, "turnItems", feedbackPrefix+"fixture")["feedbackStatus"] = "cancelled"
	})
	wantReason(t, s.AnswerSecret(t.Context(), secretPayload(Object{"type": "save", "secret": "synthetic after expiry"})), "SecretRequestError", "already_answered")
	wantReason(t, s.AnswerFeedback(t.Context(), feedbackPayload("send", true)), "AgentFeedbackRequestError", "already_answered")
	seed(t, db, "thread", nil)
	if e := s.AnswerSecret(t.Context(), secretPayload(Object{"type": "save", "secret": "synthetic tamper fixture"})); e != nil {
		t.Fatal(e)
	}
	refs, e := s.SavedRefs(t.Context(), "thread", "turn-item:secret-request:fixture")
	if e != nil {
		t.Fatal(e)
	}
	if e = s.root.WriteFile(vaultPath(refs[""]), []byte("synthetic invalid ciphertext"), 0600); e != nil {
		t.Fatal(e)
	}
	_, e = s.Consume(t.Context(), refs[""], "project")
	wantReason(t, e, "SecretRequestError", "read_failed")
}

func TestInheritedCardsUnknownIDsAndCancelledContexts(t *testing.T) {
	s, db := fixtureService(t)
	mutate(t, db, func(p Object) { find(p, "turnItems", feedbackPrefix+"fixture")["threadId"] = "origin" })
	wantReason(t, s.AnswerFeedback(t.Context(), feedbackPayload("decline", false)), "AgentFeedbackRequestError", "not_found")
	p := feedbackPayload("decline", false)
	p["turnItemId"] = feedbackPrefix + "missing"
	wantReason(t, s.AnswerFeedback(t.Context(), p), "AgentFeedbackRequestError", "not_found")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if e := s.AnswerSecret(ctx, secretPayload(Object{"type": "save", "secret": fixtureSecret})); !errors.Is(e, context.Canceled) {
		t.Fatal("cancelled request accepted")
	}
}
