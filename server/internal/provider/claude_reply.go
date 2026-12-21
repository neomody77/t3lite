package provider

import (
	"fmt"
	"time"
)

// A CLI result can precede the current reply on resume. Observe the same
// stdout stream only; never write the prompt again or extend the first deadline.
type claudeReplyWait struct {
	deadline                    <-chan time.Time
	first                       time.Time
	empty, unrelated            int
	matched                     bool
	turns, input, output, apiMS int
	stop                        string
}

func (w *claudeReplyWait) begin() {
	if w.deadline == nil {
		w.first = time.Now()
		w.deadline = time.After(15 * time.Second)
	}
}

func (w *claudeReplyWait) observeEmpty(msg map[string]any, matched bool) {
	w.begin()
	w.empty++
	if w.matched && !matched {
		return
	}
	w.matched = matched
	counter := func(v any) int {
		if n, ok := asInt(v); ok && n >= 0 {
			return n
		}
		return -1
	}
	usage := obj(msg["usage"])
	w.turns = counter(msg["num_turns"])
	w.input = counter(usage["input_tokens"])
	w.output = counter(usage["output_tokens"])
	w.apiMS = counter(msg["duration_api_ms"])
	// Never include arbitrary provider text, identifiers, prompts or stderr.
	switch reason := str(msg["stop_reason"]); reason {
	case "end_turn", "stop_sequence", "max_tokens", "tool_use", "refusal", "pause_turn", "model_context_window_exceeded":
		w.stop = reason
	default:
		w.stop = "unknown"
	}
}

func (w *claudeReplyWait) failure(end string, resumed bool) error {
	elapsed := time.Since(w.first).Milliseconds()
	if w.empty == 0 {
		return fmt.Errorf("Claude returned a result for a different input. Execution is unconfirmed; the message was not retried. [end=%s resume=%t unrelated=%d wait_ms=%d]", end, resumed, w.unrelated, elapsed)
	}
	count := func(n int) string {
		if n < 0 {
			return "unknown"
		}
		return fmt.Sprint(n)
	}
	return fmt.Errorf("Claude returned no reply before a turn started. The message was saved but execution is unconfirmed; it was not retried. [end=%s resume=%t matched=%t empty=%d unrelated=%d wait_ms=%d turns=%s input_tokens=%s output_tokens=%s api_ms=%s stop=%s]", end, resumed, w.matched, w.empty, w.unrelated, elapsed, count(w.turns), count(w.input), count(w.output), count(w.apiMS), w.stop)
}
