package host

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"t3lite.local/server/internal/orchestration"
)

// Readers are admitted operations, not connections. Neither side waits for the
// other: an upgrade is optional, and a rejected write must never run later.
type drainGate = sync.RWMutex

var errDraining = errors.New("server is draining for upgrade")

func (s *Server) TryDrain() (resume func(), err error) {
	if !s.drain.TryLock() {
		return nil, errors.New("server is busy or already draining")
	}
	// Login and install can outlive their start RPC and launch further probes.
	for _, flows := range s.Providers.PublicSnapshot() {
		for _, flow := range orchestration.Arr(flows) {
			switch orchestration.Obj(flow)["phase"] {
			case "idle", "succeeded", "failed", "cancelled":
			default:
				s.drain.Unlock()
				return nil, errors.New("provider setup in progress")
			}
		}
	}
	resumeTerminals, err := s.Terminal.TryDrain()
	if err != nil {
		s.drain.Unlock()
		return nil, err
	}
	ctx, cancel := context.WithTimeout(s.ctx, 2*time.Second)
	defer cancel()
	resumeEngine, err := s.Engine.TryDrain(ctx)
	if err != nil {
		resumeTerminals()
		s.drain.Unlock()
		return nil, err
	}
	return sync.OnceFunc(func() {
		resumeEngine()
		resumeTerminals()
		s.drain.Unlock()
	}), nil
}

func (s *Server) drainHTTP(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.drain.TryRLock() {
			http.Error(w, errDraining.Error(), http.StatusServiceUnavailable)
			return
		}
		// GET includes long-lived SSE and WebSocket connections. Each socket
		// request has its own admission check, including discard deliveries.
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			s.drain.RUnlock()
		} else {
			defer s.drain.RUnlock()
		}
		next.ServeHTTP(w, r)
	})
}
