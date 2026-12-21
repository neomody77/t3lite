package peer

import (
	"context"
	"errors"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"t3lite.local/server/internal/orchestration"
	"t3lite.local/server/internal/store"
)

func (r *realm) seedCard(t *testing.T, thread, id, environment string) {
	t.Helper()
	_, err := r.engine.Store.Update(context.Background(), "", nil, func(tx *store.Tx) (any, error) {
		p, err := tx.Get("thread", thread)
		if err != nil {
			return nil, err
		}
		item := Object{"id": id, "threadId": thread, "runId": "run-" + thread, "nodeId": "node-" + thread, "providerThreadId": nil, "providerTurnId": nil, "nativeItemRef": nil, "parentItemId": nil, "ordinal": len(arr(p["turnItems"])), "status": "running", "title": nil, "startedAt": orchestration.Now(), "completedAt": nil, "updatedAt": orchestration.Now(), "type": "link_request", "reason": "fixture request", "linkStatus": "pending"}
		if environment != "" {
			item["environmentId"] = environment
		}
		p["turnItems"] = append(arr(p["turnItems"]), item)
		p["visibleTurnItems"] = append(arr(p["visibleTurnItems"]), Object{"position": len(arr(p["visibleTurnItems"])), "visibility": "local", "sourceThreadId": thread, "sourceItemId": id, "item": item})
		return nil, tx.Put("thread", thread, p)
	})
	if err != nil {
		t.Fatal(err)
	}
}
func durableNotify(r *realm, calls *atomic.Int32) func(context.Context, string, Object) error {
	return func(ctx context.Context, thread string, notice Object) error {
		calls.Add(1)
		if text(notice["messageId"]) == "" || text(notice["requestId"]) == "" || text(notice["turnItemId"]) == "" || text(notice["text"]) == "" || text(obj(notice["notification"])["summary"]) == "" {
			return errors.New("incomplete notice")
		}
		_, err := r.engine.Store.Update(ctx, text(notice["requestId"]), notice, func(tx *store.Tx) (any, error) {
			return nil, tx.Put("fixture-notice", text(notice["messageId"]), Object{"threadId": thread, "notice": notice})
		})
		return err
	}
}
func TestAnswerRequestPersistsOutcomeAndDurableNotificationWithoutSecrets(t *testing.T) {
	source, target := newRealm(t, "source"), newRealm(t, "target")
	source.seedThread(t, "one", 0)
	source.seedThread(t, "other", 0)
	source.seedCard(t, "one", "card", "target")
	source.seedCard(t, "one", "older-card", "target")
	source.seedCard(t, "other", "foreign-card", "target")
	remote := startOAuthPeer(t, target)
	var calls atomic.Int32
	source.s.cfg.Notify = durableNotify(source, &calls)
	_, err := source.s.Dispatch(source.ctx, "peerLinks.answerRequest", Object{"threadId": "one", "turnItemId": "card", "answer": Object{"type": "link", "environmentId": "target", "urls": []any{remote.server.URL}, "access": "read-only", "pairingCode": remote.pairingCode}})
	if err != nil {
		t.Fatal(err)
	}
	p, _, err := source.s.projection(source.ctx, "one")
	if err != nil {
		t.Fatal(err)
	}
	if findCard(p, "card")["linkStatus"] != "linked" || findCard(p, "older-card")["linkStatus"] != "linked" || calls.Load() != 1 {
		t.Fatal("outcome/notice not persisted")
	}
	other, _, err := source.s.projection(source.ctx, "other")
	if err != nil || findCard(other, "foreign-card")["linkStatus"] != "pending" {
		t.Fatal("answer modified another thread")
	}
	serialized := string(jsonValue(p))
	if strings.Contains(serialized, remote.pairingCode) || strings.Contains(serialized, "access_token") {
		t.Fatal("credential entered thread projection")
	}
	_ = source.engine.Store.View(source.ctx, func(tx *store.Tx) error {
		for _, kind := range []string{"peer-link-notice", "fixture-notice"} {
			records, err := tx.List(kind)
			if err != nil {
				return err
			}
			if len(records) != 1 || strings.Contains(string(jsonValue(records)), remote.pairingCode) {
				t.Error("notice was not safely persisted")
			}
		}
		return nil
	})
	_, err = source.s.Dispatch(source.ctx, "peerLinks.answerRequest", Object{"threadId": "one", "turnItemId": "card", "answer": Object{"type": "decline"}})
	requirePeerReason(t, err, "PeerLinkRequestError", "already_answered")
}
func TestAnswerRequestRetriesFailedAckWithoutRelinking(t *testing.T) {
	r := newRealm(t, "source")
	r.seedThread(t, "one", 0)
	r.seedCard(t, "one", "card", "")
	var calls atomic.Int32
	persist := durableNotify(r, &calls)
	var fail atomic.Bool
	fail.Store(true)
	r.s.cfg.Notify = func(ctx context.Context, thread string, notice Object) error {
		if fail.Swap(false) {
			return errors.New("fixture queue did not persist")
		}
		return persist(ctx, thread, notice)
	}
	input := Object{"threadId": "one", "turnItemId": "card", "answer": Object{"type": "decline"}}
	_, err := r.s.Dispatch(r.ctx, "peerLinks.answerRequest", input)
	requirePeerReason(t, err, "PeerLinkRequestError", "record_failed")
	p, _, err := r.s.projection(r.ctx, "one")
	if err != nil || findCard(p, "card")["linkStatus"] != "declined" {
		t.Fatal("committed card missing")
	}
	_, err = r.s.Dispatch(r.ctx, "peerLinks.answerRequest", input)
	if err != nil {
		t.Fatal(err)
	}
	p, _, err = r.s.projection(r.ctx, "one")
	if err != nil || len(arr(p["turnItems"])) != 2 || calls.Load() != 1 {
		t.Fatal("notice retry duplicated card or item")
	}
	var pending Object
	_ = r.engine.Store.View(r.ctx, func(tx *store.Tx) error {
		var err error
		pending, err = tx.Get("peer-link-notice", noticeKey("one", "card"))
		return err
	})
	if pending["delivered"] != true {
		t.Fatal("durable ack not marked")
	}
}
func TestAnswerRequestConcurrentAnswersAndFailureKeepCodesOutOfStorage(t *testing.T) {
	r := newRealm(t, "source")
	r.seedThread(t, "one", 0)
	r.seedCard(t, "one", "card", "")
	var calls atomic.Int32
	r.s.cfg.Notify = durableNotify(r, &calls)
	results := make(chan error, 2)
	start := make(chan struct{})
	for range 2 {
		go func() {
			<-start
			_, err := r.s.Dispatch(r.ctx, "peerLinks.answerRequest", Object{"threadId": "one", "turnItemId": "card", "answer": Object{"type": "decline"}})
			results <- err
		}()
	}
	close(start)
	success := 0
	for range 2 {
		err := <-results
		if err == nil {
			success++
		} else {
			requirePeerReason(t, err, "PeerLinkRequestError", "already_answered")
		}
	}
	if success != 1 || calls.Load() != 1 {
		t.Fatal("multiple answers committed")
	}
	target := newRealm(t, "target")
	remote := startOAuthPeer(t, target)
	r.seedCard(t, "one", "bad-card", "")
	const code = "SHOULD-NEVER-PERSIST-THIS-CODE"
	_, err := r.s.Dispatch(r.ctx, "peerLinks.answerRequest", Object{"threadId": "one", "turnItemId": "bad-card", "answer": Object{"type": "link", "urls": []any{remote.server.URL}, "access": "read-only", "pairingCode": code}})
	if err != nil {
		t.Fatal(err)
	}
	p, _, err := r.s.projection(r.ctx, "one")
	if err != nil || findCard(p, "bad-card")["linkStatus"] != "failed" {
		t.Fatal("refused link was not recorded as failed")
	}
	if strings.Contains(string(jsonValue(p)), code) {
		t.Fatal("failed pairing code stored in transcript")
	}
	events, err := r.engine.Store.Events(r.ctx, 0, "one", 512)
	if err != nil || strings.Contains(string(jsonValue(events)), code) {
		t.Fatal("failed pairing code stored in event log")
	}
}
func TestReadStatusMappingExpiredLinksAndMissingSecret(t *testing.T) {
	source, target := newRealm(t, "source"), newRealm(t, "target")
	remote := startOAuthPeer(t, target)
	linkRealFixture(t, source, remote, "full-access")
	_, err := source.s.Dispatch(source.ctx, "peerLinks.threadItem", Object{"environmentId": "target", "threadId": "missing", "itemId": "item"})
	requirePeerReason(t, err, "PeerLinkThreadReadError", "thread_not_found")
	path := ""
	stored, err := source.s.get(source.ctx, "target")
	if err != nil {
		t.Fatal(err)
	}
	path, err = source.s.secretPath(stored.SecretName)
	if err != nil {
		t.Fatal(err)
	}
	// The descriptor remains trustworthy, but the remote has revoked its bearer.
	remote.mu.Lock()
	token := remote.token
	remote.mu.Unlock()
	req := httptest.NewRequest("GET", "http://example.test/mcp", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	session, err := target.auth.AuthenticatePeer(req)
	if err != nil {
		t.Fatal(err)
	}
	_, err = target.auth.Revoke(session.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = source.s.Dispatch(source.ctx, "peerLinks.threadItem", Object{"environmentId": "target", "threadId": "missing", "itemId": "item"})
	requirePeerReason(t, err, "PeerLinkThreadReadError", "rejected")
	if err = source.s.update(source.ctx, "target", func(v *storedLink) { v.ExpiresAt = time.Now().Add(-time.Hour) }); err != nil {
		t.Fatal(err)
	}
	names, err := source.s.Names(source.ctx)
	if err != nil || len(names) != 0 {
		t.Fatal(names, err)
	}
	listed, err := source.s.List(source.ctx)
	if err != nil || listed[0]["status"] != "expired" {
		t.Fatal(listed, err)
	}
	_, err = source.s.Dispatch(source.ctx, "peerLinks.threadItem", Object{"environmentId": "target", "threadId": "missing", "itemId": "item"})
	requirePeerReason(t, err, "PeerLinkThreadReadError", "expired")
	if err = source.s.update(source.ctx, "target", func(v *storedLink) { v.ExpiresAt = time.Now().Add(time.Hour) }); err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	_, err = source.s.resolve(source.ctx, "target")
	requirePeerReason(t, err, "PeerLinkError", "unknown_link")
}
func TestParallelRelayCancellationAndSettingsBelongToTheirLifecycle(t *testing.T) {
	source, target := newRealm(t, "source"), newRealm(t, "target")
	target.seedThread(t, "one", 1)
	target.seedThread(t, "two", 1)
	remote := startOAuthPeer(t, target)
	linkRealFixture(t, source, remote, "read-only")
	aCtx, aCancel := context.WithCancel(source.ctx)
	bCtx, bCancel := context.WithCancel(source.ctx)
	defer aCancel()
	defer bCancel()
	a, b := make(chan Object, 8), make(chan Object, 8)
	aDone, bDone := make(chan error, 1), make(chan error, 1)
	go func() {
		aDone <- source.s.Subscribe(aCtx, "peerLinks.subscribeThread", Object{"environmentId": "target", "threadId": "one"}, func(item Object) error { a <- item; return nil })
	}()
	go func() {
		bDone <- source.s.Subscribe(bCtx, "peerLinks.subscribeThread", Object{"environmentId": "target", "threadId": "two"}, func(item Object) error { b <- item; return nil })
	}()
	for _, stream := range []<-chan Object{a, b} {
		select {
		case <-stream:
		case <-time.After(3 * time.Second):
			t.Fatal("parallel relay not open")
		}
	}
	aCancel()
	select {
	case <-aDone:
	case <-time.After(3 * time.Second):
		t.Fatal("cancelled relay remains open")
	}
	target.appendItem(t, "two", "survivor")
	select {
	case item := <-b:
		if obj(obj(item["event"])["payload"])["id"] != "survivor" {
			t.Fatal(item)
		}
	case <-bDone:
		t.Fatal("cancelling sibling closed this relay")
	case <-time.After(3 * time.Second):
		t.Fatal("sibling relay stopped reading")
	}
	source.setEnabled(false)
	select {
	case <-bDone:
	case <-time.After(3 * time.Second):
		t.Fatal("settings disable did not end relay")
	}
	_, err := source.s.Dispatch(source.ctx, "peerLinks.pairClient", Object{"environmentId": "target"})
	requirePeerReason(t, err, "PeerLinkError", "disabled")
}
func TestLocalPeerHTTPOriginAndSettingsCloseStream(t *testing.T) {
	r := newRealm(t, "target")
	r.seedThread(t, "one", 1)
	issued, err := r.auth.IssuePeerSession("read-only", "peer")
	if err != nil {
		t.Fatal(err)
	}
	w := callHTTP(r.mux, "GET", "/api/links/thread/item?thread=one&item=one-item-000", issued.Token, nil, "Origin", "http://example.test")
	requireStatus(t, w, 403)
	if decodeResponse(t, w)["error"] != "origin_not_allowed" {
		t.Fatal(w.Body.String())
	}
	server := httptest.NewServer(r.mux)
	defer server.Close()
	_, events := openThreadStream(t, server.URL, issued.Token, "one")
	_ = nextStream(t, events)
	r.setEnabled(false)
	select {
	case result := <-events:
		if result.item != nil {
			t.Fatal(result.item)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("disabled local peer stream remained open")
	}
}
