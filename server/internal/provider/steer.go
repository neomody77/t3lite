package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
)

// ErrSteerUnconfirmed means delivery may already have occurred. Never replay it automatically.
var ErrSteerUnconfirmed = errors.New("provider steering delivery unconfirmed")

// ErrSteerNotDelivered means zero bytes were written to the provider CLI, so an auto follow-up may safely queue a new turn.
var ErrSteerNotDelivered = errors.New("provider steering not delivered")

type steering struct {
	ctx                      context.Context
	thread, instance, driver string
	ready, acpSupported      atomic.Bool
	requests                 chan *steerRequest
	cancelled                chan struct{}
	// Only the adapter loop owns the writer and pending acknowledgements.
	written   chan error
	writingID string
	pending   map[string]*steerRequest
}

type steerRequest struct {
	ctx            context.Context
	id             string
	input          json.RawMessage
	submitted, ack chan error
}

// Steer submits only user input to an existing turn. Call outside the synchronous
// Run event callback, since the same stream loop handles the acknowledgement.
func (m *Manager) Steer(ctx context.Context, runID string, req Request) error {
	m.mu.Lock()
	run := m.runs[runID]
	m.mu.Unlock()
	if run == nil {
		return fmt.Errorf("%w: unknown provider run", ErrSteerNotDelivered)
	}
	s := &run.steering
	if req.RunID != "" && req.RunID != runID || req.ThreadID != "" && req.ThreadID != s.thread || req.ProviderInstanceID != "" && req.ProviderInstanceID != s.instance {
		return errors.New("provider steer target mismatch")
	}
	if (s.driver == "antigravity" || s.driver == "grok" || s.driver == "kiro") && !s.acpSupported.Load() {
		return fmt.Errorf("this %s session cannot steer this input", s.driver)
	}
	if !s.ready.Load() {
		return fmt.Errorf("%w: provider turn is not ready for steering", ErrSteerNotDelivered)
	}
	if strings.TrimSpace(req.Prompt) == "" && req.Context == nil && len(req.Attachments) == 0 {
		return errors.New("empty provider steer")
	}
	dispatch, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	// Codex, Grok, Kiro, OpenCode, Muse, and Cursor acknowledge steering
	// separately from turn completion.
	switch s.driver {
	case "codex", "grok", "kiro", "opencode", "muse", "cursor":
		ctx = dispatch
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	r := &steerRequest{ctx: ctx, id: uuid.NewString(), submitted: make(chan error, 1), ack: make(chan error, 1)}
	var err error
	var input any
	switch s.driver {
	case "codex":
		input, err = m.codexInput(req)
	case "claudeAgent":
		input, err = m.claudeInput(req)
	case "antigravity":
		input, err = m.acpPromptBlocks(req)
	case "pi":
		input, err = m.piInput(req)
	case "grok", "kiro", "opencode", "muse", "cursor":
		var prompt string
		prompt, err = m.promptWithAttachments(req)
		if err == nil {
			input = map[string]any{"text": prompt}
		}
	default:
		return fmt.Errorf("%s does not support active steering", s.driver)
	}
	if err != nil {
		return err
	}
	r.input, err = json.Marshal(input)
	if err != nil {
		return err
	}
	select {
	case <-dispatch.Done():
		return fmt.Errorf("%w: %w", ErrSteerNotDelivered, dispatch.Err())
	case <-s.ctx.Done():
		return fmt.Errorf("%w: %w", ErrSteerNotDelivered, s.ctx.Err())
	case s.requests <- r:
	}
	// The receiving loop always decides admission synchronously, even when
	// cancellation races the handoff. Never call host code on the stream loop.
	if err := <-r.submitted; err != nil {
		return fmt.Errorf("%w: %w", ErrSteerNotDelivered, err)
	}
	if req.OnSteerSubmitted != nil {
		req.OnSteerSubmitted()
	}
	select {
	case err := <-r.ack:
		return err
	case <-ctx.Done():
		err = ctx.Err()
		select {
		case s.cancelled <- struct{}{}:
		default:
		}
	case <-s.ctx.Done():
		err = s.ctx.Err()
	}
	// An acknowledgement and process exit can arrive in the same scheduler tick.
	select {
	case result := <-r.ack:
		return result
	default:
		return fmt.Errorf("%w: %w", ErrSteerUnconfirmed, err)
	}
}

func (s *steering) pruneCancelled() {
	for id, r := range s.pending {
		if r.ctx.Err() != nil {
			delete(s.pending, id)
		}
	}
}

func (s *steering) inbox() <-chan *steerRequest {
	if s.written != nil {
		return nil
	}
	return s.requests
}

func (s *steering) send(p *cliProcess, r *steerRequest, frame map[string]any) bool {
	if r.ctx.Err() != nil || s.ctx.Err() != nil || !s.ready.Load() {
		r.submitted <- errors.New("provider steer cancelled before delivery")
		return false
	}
	s.pending[r.id] = r
	s.writingID = r.id
	// A full stdin pipe must not block reading the terminal frame. Only one
	// writer can exist; closing the process unblocks it even if the CLI never reads.
	written := make(chan error, 1)
	s.written = written
	r.input = nil
	go func() {
		if err := r.ctx.Err(); err != nil {
			written <- err
			return
		}
		if err := s.ctx.Err(); err != nil {
			written <- err
			return
		}
		written <- p.write(frame)
	}()
	r.submitted <- nil
	return true
}

func (s *steering) wrote(err error) {
	if err != nil {
		s.finish(s.writingID, fmt.Errorf("%w: %w", ErrSteerUnconfirmed, err))
	}
	s.written, s.writingID = nil, ""
}

func (s *steering) finish(id string, err error) {
	if r := s.pending[id]; r != nil {
		delete(s.pending, id)
		r.ack <- err
	}
}
