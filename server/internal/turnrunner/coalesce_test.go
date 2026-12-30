package turnrunner

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"

	"t3lite.local/server/internal/provider"
)

func TestCoalesceIntoUnsentInterleavedAndSentSeq(t *testing.T) {
	var events []SequencedEvent
	appendEv := func(seq int64, ev provider.Event, sentSeq int64) int64 {
		var merged bool
		events, merged = coalesceIntoUnsent(events, sentSeq, ev)
		if !merged {
			seq++
			events = append(events, SequencedEvent{Seq: seq, Event: ev})
		}
		return seq
	}

	seq := int64(0)
	seq = appendEv(seq, provider.Event{Type: "reasoning.delta", Data: map[string]any{"delta": "a"}}, 0)
	seq = appendEv(seq, provider.Event{Type: "usage", Data: map[string]any{"usedTokens": 10}}, 0)
	seq = appendEv(seq, provider.Event{Type: "reasoning.delta", Data: map[string]any{"delta": "b"}}, 0)
	seq = appendEv(seq, provider.Event{Type: "usage", Data: map[string]any{"usedTokens": 20}}, 0)
	// Invalid usage must not overwrite valid usage.
	seq = appendEv(seq, provider.Event{Type: "usage", Data: map[string]any{"totalTokens": 9999}}, 0)
	if len(events) != 3 {
		t.Fatalf("expected 3 events (reasoning, valid usage, invalid usage), got %d: %#v", len(events), events)
	}
	if events[0].Event.Data["delta"] != "ab" {
		t.Fatalf("unexpected reasoning delta: %#v", events[0])
	}
	if events[1].Event.Data["usedTokens"] != 20 {
		t.Fatalf("unexpected usage: %#v", events[1])
	}

	// Simulate transmitting through seq; subsequent deltas must not mutate sent entries.
	sentSeq := seq
	origDelta := events[0].Event.Data["delta"]
	seq = appendEv(seq, provider.Event{Type: "reasoning.delta", Data: map[string]any{"delta": "c"}}, sentSeq)
	if events[0].Event.Data["delta"] != origDelta {
		t.Fatalf("mutated already-sent event: %#v", events[0])
	}
	if len(events) != 4 || events[3].Event.Data["delta"] != "c" {
		t.Fatalf("expected new unsent reasoning delta, got %#v", events)
	}
}

func TestCoalesceWireBatchPreservesBarriersAndCapsSize(t *testing.T) {
	big := strings.Repeat("x", (maxCoalescedDeltaBytes/2)+100)
	raw := []SequencedEvent{
		{Seq: 1, Event: provider.Event{Type: "reasoning.delta", Data: map[string]any{"delta": "a"}}},
		{Seq: 2, Event: provider.Event{Type: "usage", Data: map[string]any{"usedTokens": 10}}},
		{Seq: 3, Event: provider.Event{Type: "reasoning.delta", Data: map[string]any{"delta": "b"}}},
		{Seq: 4, Event: provider.Event{Type: "usage", Data: map[string]any{"usedTokens": 20}}},
		{Seq: 5, Event: provider.Event{Type: "tool.started", Data: map[string]any{"itemId": "t1"}}},
		{Seq: 6, Event: provider.Event{Type: "tool.delta", Data: map[string]any{"itemId": "t1", "delta": "h"}}},
		{Seq: 7, Event: provider.Event{Type: "tool.delta", Data: map[string]any{"itemId": "t1", "delta": "i"}}},
		{Seq: 8, Event: provider.Event{Type: "tool.delta", Data: map[string]any{"itemId": "t1", "delta": "!", "exitCode": 0}}},
		{Seq: 9, Event: provider.Event{Type: "tool.completed", Data: map[string]any{"itemId": "t1"}}},
		{Seq: 10, Event: provider.Event{Type: "text.delta", Data: map[string]any{"messageId": "m1", "delta": big}}},
		{Seq: 11, Event: provider.Event{Type: "text.delta", Data: map[string]any{"messageId": "m1", "delta": big}}},
	}
	out, maxSeq := coalesceWireBatch(raw)
	if maxSeq != 11 {
		t.Fatalf("expected maxSeq=11, got %d", maxSeq)
	}
	for i := 1; i < len(out); i++ {
		if out[i].Seq <= out[i-1].Seq {
			t.Fatalf("non-ascending seq at %d: %#v", i, out)
		}
	}
	if out[len(out)-1].Seq != maxSeq {
		t.Fatalf("expected last seq=%d, got %d", maxSeq, out[len(out)-1].Seq)
	}
	if len(out) != 8 {
		t.Fatalf("expected 8 coalesced events, got %d: %#v", len(out), out)
	}
	if out[0].Event.Data["delta"] != "ab" {
		t.Fatalf("unexpected reasoning merge: %#v", out[0])
	}
	if out[1].Event.Data["usedTokens"] != 20 {
		t.Fatalf("unexpected usage merge: %#v", out[1])
	}
	if out[3].Event.Data["delta"] != "hi" {
		t.Fatalf("unexpected tool.delta merge: %#v", out[3])
	}
	if out[4].Event.Data["exitCode"] != 0 || out[4].Event.Data["delta"] != "!" {
		t.Fatalf("tool.delta with metadata should not merge: %#v", out[4])
	}
	if out[6].Event.Data["delta"] != big || out[7].Event.Data["delta"] != big {
		t.Fatalf("expected oversized text.delta to stay split")
	}
}

func TestCoalesceWireBatchDoesNotSkipAcrossDifferentDelta(t *testing.T) {
	raw := []SequencedEvent{
		{Seq: 1, Event: provider.Event{Type: "text.delta", Data: map[string]any{"messageId": "m1", "delta": "a"}}},
		{Seq: 2, Event: provider.Event{Type: "reasoning.delta", Data: map[string]any{"delta": "r"}}},
		{Seq: 3, Event: provider.Event{Type: "text.delta", Data: map[string]any{"messageId": "m1", "delta": "b"}}},
	}
	out, maxSeq := coalesceWireBatch(raw)
	if maxSeq != 3 || len(out) != 3 {
		t.Fatalf("expected 3 events without reordering across content deltas, got %d: %#v", len(out), out)
	}
}

func TestCoalesceWireBatchTrailingInvalidUsagePreservesMaxSeq(t *testing.T) {
	raw := []SequencedEvent{
		{Seq: 1, Event: provider.Event{Type: "usage", Data: map[string]any{"used": 17, "size": 100}}},
		{Seq: 2, Event: provider.Event{Type: "usage", Data: map[string]any{"totalTokens": 9999}}},
	}
	out, maxSeq := coalesceWireBatch(raw)
	if maxSeq != 2 || len(out) != 2 || out[0].Event.Data["used"] != 17 || out[1].Seq != 2 {
		t.Fatalf("unexpected result: maxSeq=%d out=%#v", maxSeq, out)
	}
}

func TestTurnRunnerBurstCoalescing(t *testing.T) {
	base := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	m := NewManager(base, exe)
	var mu sync.Mutex
	var eventCount int
	var reasoning strings.Builder
	var lastUsed int
	var sawCompleted bool

	err = m.StartAndRunBatch(context.Background(), StartRequest{
		RunID:              "run-burst",
		ThreadID:           "thread-burst",
		Cwd:                base,
		Prompt:             "burst",
		ProviderInstanceID: "codex",
		Model:              "test",
	}, func(batch []SequencedEvent) error {
		mu.Lock()
		defer mu.Unlock()
		eventCount += len(batch)
		for _, ev := range batch {
			switch ev.Event.Type {
			case "reasoning.delta":
				reasoning.WriteString(strField(ev.Event.Data, "delta"))
			case "usage":
				if n, ok := asNonNegInt(ev.Event.Data["usedTokens"]); ok {
					lastUsed = int(n)
				}
			case "turn.completed":
				sawCompleted = true
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("burst run failed: %v", err)
	}
	if !sawCompleted {
		t.Fatal("missing turn.completed")
	}
	if reasoning.Len() != 5000 || reasoning.String() != strings.Repeat("r", 5000) {
		t.Fatalf("reasoning mismatch: len=%d", reasoning.Len())
	}
	if lastUsed != 4999 {
		t.Fatalf("expected final usage 4999, got %d", lastUsed)
	}
	if eventCount >= 50 {
		t.Fatalf("expected burst to coalesce below 50 events, got %d", eventCount)
	}
}
