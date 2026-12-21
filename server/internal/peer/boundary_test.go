package peer

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

func TestRelayRejectsAnotherThreadsSnapshotAndTimesOutSilentResponses(t *testing.T) {
	for _, kind := range []string{"wrong_thread", "silent"} {
		t.Run(kind, func(t *testing.T) {
			source, target := newRealm(t, "source"), newRealm(t, "target")
			remote := startOAuthPeer(t, target)
			linkRealFixture(t, source, remote, "read-only")
			source.s.cfg.SilentStreamTimeout = 50 * time.Millisecond
			remote.mu.Lock()
			remote.threadHandler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				thread := "one"
				if kind == "wrong_thread" {
					thread = "another"
				}
				_ = sendSSE(w, Object{"kind": "snapshot", "snapshotSequence": 0, "projection": Object{"thread": Object{"id": thread}, "turnItems": []any{}, "visibleTurnItems": []any{}, "runs": []any{}, "messages": []any{}}})
				if kind == "silent" {
					<-r.Context().Done()
				}
			})
			remote.mu.Unlock()
			var sent atomic.Int32
			ctx, cancel := context.WithTimeout(source.ctx, 3*time.Second)
			defer cancel()
			err := source.s.Subscribe(ctx, "peerLinks.subscribeThread", Object{"environmentId": "target", "threadId": "one"}, func(Object) error { sent.Add(1); return nil })
			reason := "rejected"
			expected := int32(0)
			if kind == "silent" {
				reason = "unreachable"
				expected = 1
			}
			requirePeerReason(t, err, "PeerLinkThreadReadError", reason)
			if sent.Load() != expected {
				t.Fatal("wrong-thread snapshot was forwarded or valid snapshot lost")
			}
		})
	}
}
func TestPeerReadRefusalsHaveExactReasonMapping(t *testing.T) {
	for _, test := range []struct {
		status       int
		code, reason string
	}{{401, "unauthorized", "rejected"}, {403, "linked_environments_off", "rejected"}, {404, "thread_not_found", "thread_not_found"}, {404, "missing_route", "incompatible"}, {500, "thread_read_failed", "unreachable"}} {
		t.Run(test.code, func(t *testing.T) {
			source, target := newRealm(t, "source"), newRealm(t, "target")
			remote := startOAuthPeer(t, target)
			linkRealFixture(t, source, remote, "read-only")
			remote.mu.Lock()
			remote.threadHandler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { refusal(w, test.status, test.code) })
			remote.mu.Unlock()
			_, err := source.s.Dispatch(source.ctx, "peerLinks.threadItem", Object{"environmentId": "target", "threadId": "one", "itemId": "item"})
			requirePeerReason(t, err, "PeerLinkThreadReadError", test.reason)
		})
	}
}
