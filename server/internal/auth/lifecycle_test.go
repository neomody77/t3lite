package auth

import (
	"sync"
	"sync/atomic"
	"testing"
)

func expectChange(t *testing.T, changes <-chan struct{}) {
	t.Helper()
	select {
	case _, ok := <-changes:
		if !ok {
			t.Fatal("subscriber unexpectedly closed")
		}
	default:
		t.Fatal("committed change did not notify subscriber")
	}
}
func drainChanges(changes <-chan struct{}) {
	for {
		select {
		case _, ok := <-changes:
			if !ok {
				return
			}
		default:
			return
		}
	}
}
func TestConnectionLifecycleOwnershipAndImmediateRevocation(t *testing.T) {
	s, _ := newTestService(t)
	a, err := s.Issue(IssueInput{})
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.Issue(IssueInput{})
	if err != nil {
		t.Fatal(err)
	}
	changes, cancel := s.SubscribeChanges()
	defer cancel()
	var a1closed, a2closed, bclosed atomic.Int32
	a1release := s.TrackConnection(a.SessionID, func() { a1closed.Add(1) })
	a2release := s.TrackConnection(a.SessionID, func() {
		a2closed.Add(1)
		if _, err := s.List(); err != nil {
			t.Error(err)
		}
	})
	brelease := s.TrackConnection(b.SessionID, func() { bclosed.Add(1) })
	defer a2release()
	defer brelease()
	expectChange(t, changes)
	sessions, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	for _, session := range sessions {
		if !session.Connected {
			t.Fatal("registered session not connected")
		}
	}
	a1release()
	a1release()
	if a1closed.Load() != 0 || a2closed.Load() != 0 {
		t.Fatal("release closed a connection")
	}
	if !s.connected(a.SessionID) {
		t.Fatal("first disconnect removed sibling connection")
	}
	drainChanges(changes)
	if revoked, err := s.Revoke(a.SessionID); err != nil || !revoked {
		t.Fatal(revoked, err)
	}
	if a1closed.Load() != 0 || a2closed.Load() != 1 || bclosed.Load() != 0 {
		t.Fatalf("wrong connection closed: %d %d %d", a1closed.Load(), a2closed.Load(), bclosed.Load())
	}
	if s.connected(a.SessionID) || !s.connected(b.SessionID) {
		t.Fatal("revocation changed unrelated lifecycle")
	}
	expectChange(t, changes)
	brelease()
	if bclosed.Load() != 0 || s.connected(b.SessionID) {
		t.Fatal("normal release invoked close callback")
	}
	sessions, err = s.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 || sessions[0].LastConnectedAt == nil || sessions[0].Connected {
		t.Fatal("disconnect metadata missing", sessions)
	}
	lateRelease := s.TrackConnection(a.SessionID, func() { a2closed.Add(1) })
	lateRelease()
	if a2closed.Load() != 2 {
		t.Fatal("registration after revoke remained live")
	}
}
func TestRevokeOthersOnlyClosesAffectedConnections(t *testing.T) {
	s, _ := newTestService(t)
	keeper, err := s.Issue(IssueInput{})
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.Issue(IssueInput{})
	if err != nil {
		t.Fatal(err)
	}
	var keepClosed, otherClosed atomic.Int32
	keepRelease := s.TrackConnection(keeper.SessionID, func() { keepClosed.Add(1) })
	defer keepRelease()
	otherRelease := s.TrackConnection(other.SessionID, func() { otherClosed.Add(1) })
	defer otherRelease()
	n, err := s.RevokeOthers(keeper.SessionID)
	if err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if keepClosed.Load() != 0 || otherClosed.Load() != 1 || !s.connected(keeper.SessionID) {
		t.Fatal("revoke others closed keeper or missed target")
	}
}
func TestAuthChangeNotificationsAndCancellation(t *testing.T) {
	s, _ := newTestService(t)
	a, stopA := s.SubscribeChanges()
	b, stopB := s.SubscribeChanges()
	defer stopB()
	pairing, err := s.CreatePairing(PairingInput{})
	if err != nil {
		t.Fatal(err)
	}
	expectChange(t, a)
	expectChange(t, b)
	stopA()
	stopA()
	if _, open := <-a; open {
		t.Fatal("cancelled subscription remains open")
	}
	if _, err = s.RevokePairing(pairing.ID); err != nil {
		t.Fatal(err)
	}
	expectChange(t, b)
	issued, err := s.Issue(IssueInput{})
	if err != nil {
		t.Fatal(err)
	}
	expectChange(t, b)
	if _, err = s.Revoke(issued.SessionID); err != nil {
		t.Fatal(err)
	}
	expectChange(t, b)
	// A slow observer receives one wake, not a blocking queue of every mutation.
	for range 4 {
		if _, err = s.CreatePairing(PairingInput{}); err != nil {
			t.Fatal(err)
		}
	}
	expectChange(t, b)
	select {
	case <-b:
		t.Fatal("notifications were not coalesced")
	default:
	}
}
func TestConnectionRegistrationRacingRevocation(t *testing.T) {
	s, _ := newTestService(t)
	issued, err := s.Issue(IssueInput{})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var closed atomic.Int32
	start := make(chan struct{})
	const count = 16
	for range count {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			release := s.TrackConnection(issued.SessionID, func() { closed.Add(1) })
			defer release()
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		if _, err := s.Revoke(issued.SessionID); err != nil {
			t.Error(err)
		}
	}()
	close(start)
	wg.Wait()
	// Connections released before the revoke no longer belong to the service;
	// later registrations are rejected. No sibling remains registered either way.
	if s.connected(issued.SessionID) {
		t.Fatal("revoke/registration race left a connected session")
	}
	if closed.Load() > count {
		t.Fatal("one connection was closed more than once")
	}
}
func TestServiceCloseDisposesOnlyItsOwnLifecycle(t *testing.T) {
	s, _ := newTestService(t)
	other, _ := newTestService(t)
	a, err := s.Issue(IssueInput{})
	if err != nil {
		t.Fatal(err)
	}
	b, err := other.Issue(IssueInput{})
	if err != nil {
		t.Fatal(err)
	}
	var aClosed, bClosed atomic.Int32
	release := s.TrackConnection(a.SessionID, func() { aClosed.Add(1) })
	defer release()
	otherRelease := other.TrackConnection(b.SessionID, func() { bClosed.Add(1) })
	defer otherRelease()
	changes, cancel := s.SubscribeChanges()
	defer cancel()
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	if aClosed.Load() != 1 || bClosed.Load() != 0 {
		t.Fatal("service close crossed ownership")
	}
	if _, open := <-changes; open {
		t.Fatal("service close did not dispose subscription")
	}
}
