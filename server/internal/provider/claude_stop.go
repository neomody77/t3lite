package provider

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
)

type stopRequest struct {
	ctx context.Context
	id  string
	ack chan error
}

// StopSubagent targets the event ID, never a caller-supplied native task ID.
// As with Steer, call outside the synchronous Run callback. Success acknowledges
// the request; only the provider's lifecycle events establish a terminal state.
func (m *Manager) StopSubagent(ctx context.Context, runID, id string) error {
	m.mu.Lock()
	run := m.runs[runID]
	m.mu.Unlock()
	if run == nil || run.stops == nil || id == "" {
		return errors.New("subagent stop unavailable")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	r := stopRequest{ctx: ctx, id: id, ack: make(chan error, 1)}
	done := run.steering.ctx.Done()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-done:
		return errors.New("provider run ended")
	case run.stops <- r:
	}
	select {
	case err := <-r.ack:
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-done:
		select {
		case err := <-r.ack:
			return err
		default:
			return errors.New("subagent stop unconfirmed")
		}
	}
}

func (a *claudeAgents) stop(p *cliProcess, r stopRequest) {
	if r.ctx.Err() != nil {
		return
	}
	c := a.byID[r.id]
	if c == nil || c.done || c.taskID == "" {
		r.ack <- errors.New("no live Claude task for subagent")
		return
	}
	for key, pending := range a.pending {
		if pending.ctx.Err() != nil {
			delete(a.pending, key)
		} else if pending.id == r.id {
			r.ack <- errors.New("subagent stop already pending")
			return
		}
	}
	key := uuid.NewString()
	a.pending[key] = r
	msg := map[string]any{"type": "control_request", "request_id": key, "request": map[string]any{"subtype": "stop_task", "task_id": c.taskID}}
	// A full stdin pipe must not prevent reading the parent's terminal frame.
	written := make(chan error, 1)
	a.written, a.writingID = written, key
	go func() { written <- p.write(msg) }()
}

func (a *claudeAgents) acknowledge(key string, err error) {
	if r, ok := a.pending[key]; ok {
		delete(a.pending, key)
		r.ack <- err
	}
}

func (a *claudeAgents) control(msg map[string]any) {
	response := obj(msg["response"])
	key := str(response["request_id"])
	switch response["subtype"] {
	case "success":
		a.acknowledge(key, nil)
	case "error":
		a.acknowledge(key, errors.New("Claude rejected subagent stop"))
	}
}
