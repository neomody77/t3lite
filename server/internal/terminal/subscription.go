package terminal

import (
	"context"
	"encoding/json"
	"sync"
)

// The original terminal output queue also budgets 8 MiB. Charge each envelope
// so empty/tiny events cannot create an unbounded number of retained maps.
const DefaultMaxSubscriptionBytes = 8 * 1024 * 1024
const subscriptionEnvelopeBytes = 256
const subscriptionOverflowMessage = "Terminal output subscription exceeded its byte budget; resubscribe to recover the terminal snapshot."

type queuedEvent struct {
	value map[string]any
	bytes int
}
type subscription struct {
	thread, id         string
	metadata           bool
	ch                 chan map[string]any
	done               chan struct{}
	mu                 sync.Mutex
	pending            []queuedEvent
	head, bytes, limit int
	wake               chan struct{}
	abort              chan struct{}
	stopped            bool
	failure            map[string]any
}

func newSubscription(limit int) *subscription {
	return &subscription{ch: make(chan map[string]any), done: make(chan struct{}), limit: limit, wake: make(chan struct{}, 1), abort: make(chan struct{})}
}
func eventBytes(event map[string]any) int {
	data, err := json.Marshal(event)
	if err != nil {
		return DefaultMaxSubscriptionBytes + 1
	}
	return len(data) + subscriptionEnvelopeBytes
}

// enqueue never waits for a renderer or ACK. Manager.mu -> subscription.mu is
// the only nested lock order; the delivery pump never holds both locks.
func (s *subscription) enqueue(event map[string]any) bool {
	size := eventBytes(event)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return false
	}
	if size > s.limit-s.bytes {
		s.stopped = true
		s.pending = nil
		s.head = 0
		s.bytes = 0
		if !s.metadata {
			s.failure = map[string]any{"type": "error", "threadId": s.thread, "terminalId": s.id, "message": subscriptionOverflowMessage}
			if sequence, ok := event["sequence"]; ok {
				s.failure["sequence"] = sequence
			}
		}
		close(s.abort)
		return false
	}
	s.pending = append(s.pending, queuedEvent{value: event, bytes: size})
	s.bytes += size
	select {
	case s.wake <- struct{}{}:
	default:
	}
	return true
}
func (s *subscription) next() (queuedEvent, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return queuedEvent{}, false
	}
	if s.head == len(s.pending) {
		s.pending = nil
		s.head = 0
		return queuedEvent{}, true
	}
	event := s.pending[s.head]
	s.pending[s.head] = queuedEvent{}
	s.head++
	if s.head >= len(s.pending)/2 && s.head > 0 {
		s.pending = append([]queuedEvent(nil), s.pending[s.head:]...)
		s.head = 0
	}
	// This event stays charged while the unbuffered send waits on the transport.
	return event, true
}
func (s *subscription) delivered(size int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.stopped {
		s.bytes -= size
	}
}
func (s *subscription) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.stopped {
		s.stopped = true
		close(s.abort)
	}
	s.pending = nil
	s.head = 0
	s.bytes = 0
	s.failure = nil
}
func (s *subscription) sendFailure(ctx context.Context, shutdown <-chan struct{}) {
	s.mu.Lock()
	failure := s.failure
	s.mu.Unlock()
	if failure == nil {
		return
	}
	select {
	case s.ch <- failure:
	case <-ctx.Done():
	case <-shutdown:
	}
}
func (s *subscription) run(ctx context.Context, shutdown <-chan struct{}) {
	for {
		event, active := s.next()
		if !active {
			s.sendFailure(ctx, shutdown)
			return
		}
		if event.value == nil {
			select {
			case <-s.wake:
				continue
			case <-s.abort:
				s.sendFailure(ctx, shutdown)
				return
			case <-ctx.Done():
				return
			case <-shutdown:
				return
			}
		}
		select {
		case s.ch <- event.value:
			s.delivered(event.bytes)
		case <-s.abort:
			s.sendFailure(ctx, shutdown)
			return
		case <-ctx.Done():
			return
		case <-shutdown:
			return
		}
	}
}
