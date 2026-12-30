package host

import (
	"context"
	"sync"
	"time"
)

const (
	panelEventHistoryLimit = 64
	panelEventBufferSize   = 32
)

type panelEventHub struct {
	mu      sync.Mutex
	seq     int64
	nextSub int
	history []Object
	subs    map[int]chan Object
}

func newPanelEventHub() *panelEventHub {
	return &panelEventHub{
		subs: make(map[int]chan Object),
	}
}

func (h *panelEventHub) Publish(threadID, resolvedPath, kind, title string, focus bool) Object {
	h.mu.Lock()
	h.seq++
	seq := h.seq
	event := Object{
		"type":      "panel.open",
		"sequence":  seq,
		"threadId":  threadID,
		"path":      resolvedPath,
		"kind":      kind,
		"focus":     focus,
		"createdAt": time.Now().UTC().Format(time.RFC3339Nano),
	}
	if title != "" {
		event["title"] = title
	}
	h.history = append(h.history, event)
	if len(h.history) > panelEventHistoryLimit {
		h.history = append([]Object(nil), h.history[len(h.history)-panelEventHistoryLimit:]...)
	}
	for _, ch := range h.subs {
		select {
		case ch <- event:
		default:
		}
	}
	h.mu.Unlock()
	return event
}

func (h *panelEventHub) Subscribe(ctx context.Context, afterSeq *int64, send func(any) error) error {
	ch := make(chan Object, panelEventBufferSize)
	h.mu.Lock()
	subID := h.nextSub
	h.nextSub++
	h.subs[subID] = ch
	snapSeq := h.seq
	var replay []Object
	if afterSeq != nil {
		for _, ev := range h.history {
			if seq, _ := ev["sequence"].(int64); seq > *afterSeq {
				replay = append(replay, ev)
			}
		}
	}
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.subs, subID)
		h.mu.Unlock()
	}()

	lastSent := snapSeq
	if afterSeq != nil {
		lastSent = *afterSeq
		for _, ev := range replay {
			if err := send(ev); err != nil {
				return err
			}
			if seq, _ := ev["sequence"].(int64); seq > lastSent {
				lastSent = seq
			}
		}
		if snapSeq > lastSent {
			lastSent = snapSeq
		}
	}
	if err := send(Object{"type": "ready", "sequence": snapSeq}); err != nil {
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case ev := <-ch:
			seq, _ := ev["sequence"].(int64)
			if seq <= lastSent {
				continue
			}
			lastSent = seq
			if err := send(ev); err != nil {
				return err
			}
		}
	}
}

func (s *Server) subscribePanelEvents(ctx context.Context, p Object, send func(any) error) error {
	if s.panelEvents == nil {
		return send(Object{"type": "ready", "sequence": int64(0)})
	}
	var afterSeq *int64
	switch v := p["afterSequence"].(type) {
	case float64:
		n := int64(v)
		afterSeq = &n
	case int64:
		n := v
		afterSeq = &n
	case int:
		n := int64(v)
		afterSeq = &n
	}
	return s.panelEvents.Subscribe(ctx, afterSeq, send)
}
