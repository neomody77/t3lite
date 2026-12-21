package auth

import (
	"sync"
	"time"
)

type trackedConnection struct{ shutdown func() }

// TrackConnection registers only this connection. The returned idempotent release
// never closes a sibling connection, including another socket for the same session.
func (s *Service) TrackConnection(sessionID string, closeConnection func()) func() {
	if closeConnection == nil {
		closeConnection = func() {}
	}
	var releaseOnce, shutdownOnce sync.Once
	s.stateMu.Lock()
	if s.lifecycleClosed {
		s.stateMu.Unlock()
		closeConnection()
		return func() {}
	}
	s.nextLifecycleID++
	id := s.nextLifecycleID
	if s.connections == nil {
		s.connections = make(map[string]map[uint64]*trackedConnection)
	}
	if s.connections[sessionID] == nil {
		s.connections[sessionID] = make(map[uint64]*trackedConnection)
	}
	release := func() {
		releaseOnce.Do(func() {
			s.stateMu.Lock()
			delete(s.connections[sessionID], id)
			if len(s.connections[sessionID]) == 0 {
				delete(s.connections, sessionID)
			}
			s.stateMu.Unlock()
			// The host may release from inside its close callback; no lifecycle lock or
			// database transaction is held while a callback runs.
			_, _ = s.db.Exec(`UPDATE auth_sessions SET last_connected_at=? WHERE session_id=?`, timestamp(time.Now()), sessionID)
			s.notifyChanges()
		})
	}
	connection := &trackedConnection{shutdown: func() { shutdownOnce.Do(func() { closeConnection(); release() }) }}
	s.connections[sessionID][id] = connection
	s.stateMu.Unlock()
	// Registration precedes this check so a revoke racing registration either sees
	// the callback or is observed here. Neither ordering leaves a live revoked socket.
	if _, err := s.lookupSession(sessionID); err != nil {
		connection.shutdown()
		return release
	}
	if _, err := s.db.Exec(`UPDATE auth_sessions SET last_connected_at=? WHERE session_id=? AND revoked_at IS NULL`, timestamp(time.Now()), sessionID); err != nil {
		connection.shutdown()
		return release
	}
	s.notifyChanges()
	return release
}
func (s *Service) connected(sessionID string) bool {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	return len(s.connections[sessionID]) > 0
}
func (s *Service) closeConnections(ids []string) {
	callbacks := []func(){}
	s.stateMu.Lock()
	for _, id := range ids {
		for _, connection := range s.connections[id] {
			callbacks = append(callbacks, connection.shutdown)
		}
	}
	s.stateMu.Unlock()
	for _, closeConnection := range callbacks {
		closeConnection()
	}
}

// SubscribeChanges coalesces changes into a one-element wake channel. Callers
// build their snapshot after subscribing, then re-read it for every notification.
func (s *Service) SubscribeChanges() (<-chan struct{}, func()) {
	s.stateMu.Lock()
	if s.lifecycleClosed {
		s.stateMu.Unlock()
		changes := make(chan struct{})
		close(changes)
		return changes, func() {}
	}
	s.nextLifecycleID++
	id := s.nextLifecycleID
	if s.subscribers == nil {
		s.subscribers = make(map[uint64]chan struct{})
	}
	changes := make(chan struct{}, 1)
	s.subscribers[id] = changes
	s.stateMu.Unlock()
	var once sync.Once
	return changes, func() {
		once.Do(func() {
			s.stateMu.Lock()
			if subscriber, ok := s.subscribers[id]; ok {
				delete(s.subscribers, id)
				close(subscriber)
			}
			s.stateMu.Unlock()
		})
	}
}
func (s *Service) closeLifecycle() {
	callbacks := []func(){}
	s.stateMu.Lock()
	s.lifecycleClosed = true
	for _, connections := range s.connections {
		for _, connection := range connections {
			callbacks = append(callbacks, connection.shutdown)
		}
	}
	for id, subscriber := range s.subscribers {
		delete(s.subscribers, id)
		close(subscriber)
	}
	s.stateMu.Unlock()
	for _, callback := range callbacks {
		callback()
	}
}
func (s *Service) notifyChanges() {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	for _, subscriber := range s.subscribers {
		select {
		case subscriber <- struct{}{}:
		default:
		}
	}
}
