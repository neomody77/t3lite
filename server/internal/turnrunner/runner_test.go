package turnrunner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"t3lite.local/server/internal/provider"
)

type fakeBackend struct {
	mu      sync.Mutex
	respCh  chan map[string]any
	steerCh chan string
	cancel  context.CancelFunc
}

func newFakeBackend(string) (Backend, error) {
	return &fakeBackend{
		respCh:  make(chan map[string]any, 4),
		steerCh: make(chan string, 4),
	}, nil
}

func (f *fakeBackend) Run(ctx context.Context, req provider.Request, emit func(provider.Event)) error {
	f.mu.Lock()
	ctx, f.cancel = context.WithCancel(ctx)
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		f.cancel = nil
		f.mu.Unlock()
	}()
	emit(provider.Event{Type: "turn.started", Data: map[string]any{"nativeTurnId": "t-1"}})
	emit(provider.Event{Type: "text.delta", Data: map[string]any{"delta": "part-1:"}})
	switch req.Prompt {
	case "interactive":
		emit(provider.Event{Type: "approval.requested", Data: map[string]any{"requestId": "req-1"}})
		select {
		case resp := <-f.respCh:
			emit(provider.Event{Type: "text.delta", Data: map[string]any{"delta": fmt.Sprint(resp["decision"])}})
		case <-ctx.Done():
			return ctx.Err()
		}
		select {
		case steerText := <-f.steerCh:
			emit(provider.Event{Type: "text.delta", Data: map[string]any{"delta": ":" + steerText}})
		case <-ctx.Done():
			return ctx.Err()
		}
		emit(provider.Event{Type: "turn.completed", Data: map[string]any{}})
		return nil
	case "finish-during-detach":
		time.Sleep(250 * time.Millisecond)
		emit(provider.Event{Type: "text.delta", Data: map[string]any{"delta": "done-offline"}})
		emit(provider.Event{Type: "turn.completed", Data: map[string]any{}})
		return nil
	case "burst":
		for i := range 5000 {
			emit(provider.Event{Type: "reasoning.delta", Data: map[string]any{"delta": "r"}})
			if i%2 == 0 {
				emit(provider.Event{Type: "usage", Data: map[string]any{"usedTokens": i + 1, "maxTokens": 100000}})
			}
		}
		emit(provider.Event{Type: "turn.completed", Data: map[string]any{}})
		return nil
	default:
		<-ctx.Done()
		return ctx.Err()
	}
}

func (f *fakeBackend) Respond(_ string, _ string, result map[string]any) error {
	f.respCh <- result
	return nil
}

func (f *fakeBackend) Steer(ctx context.Context, _ string, req provider.Request) error {
	if req.OnSteerSubmitted != nil {
		req.OnSteerSubmitted()
	}
	if req.Prompt == "wait-for-ctx" {
		<-ctx.Done()
		return ctx.Err()
	}
	delay := 50 * time.Millisecond
	if req.Prompt == "delayed-ack" {
		delay = 350 * time.Millisecond
	}
	select {
	case <-time.After(delay):
		f.steerCh <- req.Prompt
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (f *fakeBackend) StopSubagent(context.Context, string, string) error { return nil }

func (f *fakeBackend) Interrupt(string) error {
	f.mu.Lock()
	cancel := f.cancel
	f.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return nil
}

func (f *fakeBackend) Close() error { return nil }

func TestMain(m *testing.M) {
	if len(os.Args) >= 2 && os.Args[1] == InternalTurnRunnerFlag {
		if err := RunTurnRunnerWithBackend(context.Background(), os.Args[2:], newFakeBackend); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestTurnRunnerDetachReattachRespondSteer(t *testing.T) {
	base := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	m1 := NewManager(base, exe)
	gotPart1 := make(chan int64, 1)
	var seen []int64
	var mu sync.Mutex
	runErrCh := make(chan error, 1)

	go func() {
		err := m1.StartAndRun(context.Background(), StartRequest{
			RunID:              "run-1",
			ThreadID:           "thread-1",
			Cwd:                base,
			Prompt:             "interactive",
			ProviderInstanceID: "codex",
			Model:              "test",
		}, func(seq int64, ev provider.Event) error {
			mu.Lock()
			seen = append(seen, seq)
			mu.Unlock()
			if ev.Type == "approval.requested" {
				select {
				case gotPart1 <- seq:
				default:
				}
			}
			return nil
		})
		runErrCh <- err
	}()

	lastSeq := <-gotPart1
	m1.DetachAllForUpgrade()
	if err := <-runErrCh; !errors.Is(err, ErrDetachedForUpgrade) {
		t.Fatalf("expected ErrDetachedForUpgrade, got %v", err)
	}

	m2 := NewManager(base, exe)
	if !m2.Probe("run-1") {
		t.Fatal("expected live runner probe after detach")
	}
	var reattachedEvents []provider.Event
	var reattachedSeqs []int64
	reattachDone := make(chan error, 1)
	go func() {
		reattachDone <- m2.ReattachAndRun(context.Background(), "run-1", lastSeq, func(seq int64, ev provider.Event) error {
			mu.Lock()
			reattachedSeqs = append(reattachedSeqs, seq)
			reattachedEvents = append(reattachedEvents, ev)
			mu.Unlock()
			return nil
		})
	}()

	if err := m2.Respond("run-1", "req-1", map[string]any{"decision": "approved"}); err != nil {
		t.Fatalf("respond failed: %v", err)
	}
	submitted := false
	if err := m2.Steer(context.Background(), "run-1", provider.Request{
		RunID:              "run-1",
		ThreadID:           "thread-1",
		ProviderInstanceID: "codex",
		Prompt:             "keep-going",
		OnSteerSubmitted:   func() { submitted = true },
	}); err != nil {
		t.Fatalf("steer failed: %v", err)
	}
	if !submitted {
		t.Fatal("expected OnSteerSubmitted callback to fire")
	}
	if err := <-reattachDone; err != nil {
		t.Fatalf("reattached run failed: %v", err)
	}
	for _, seq := range reattachedSeqs {
		if seq <= lastSeq {
			t.Fatalf("received duplicate seq %d <= %d", seq, lastSeq)
		}
	}
	text := ""
	for _, ev := range reattachedEvents {
		if ev.Type == "text.delta" {
			text += fmt.Sprint(ev.Data["delta"])
		}
	}
	if text != "approved:keep-going" {
		t.Fatalf("unexpected reattached text: %q", text)
	}
	if m2.Probe("run-1") {
		t.Fatal("expected completed runner to exit after ack_done")
	}
}

func TestTurnRunnerFinishesDuringDetachWindow(t *testing.T) {
	base := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	m1 := NewManager(base, exe)
	gotPart1 := make(chan int64, 1)
	runErrCh := make(chan error, 1)
	go func() {
		runErrCh <- m1.StartAndRun(context.Background(), StartRequest{
			RunID:              "run-finish",
			ThreadID:           "thread-1",
			Cwd:                base,
			Prompt:             "finish-during-detach",
			ProviderInstanceID: "codex",
			Model:              "test",
		}, func(seq int64, ev provider.Event) error {
			if ev.Type == "text.delta" {
				select {
				case gotPart1 <- seq:
				default:
				}
			}
			return nil
		})
	}()
	afterSeq := <-gotPart1
	m1.DetachAllForUpgrade()
	if err := <-runErrCh; !errors.Is(err, ErrDetachedForUpgrade) {
		t.Fatalf("expected ErrDetachedForUpgrade, got %v", err)
	}
	// Let the runner finish completely while detached.
	time.Sleep(450 * time.Millisecond)

	m2 := NewManager(base, exe)
	if !m2.Probe("run-finish") {
		t.Fatal("expected finished unacked runner to remain reachable for replay")
	}
	var got string
	err = m2.ReattachAndRun(context.Background(), "run-finish", afterSeq, func(_ int64, ev provider.Event) error {
		if ev.Type == "text.delta" {
			got += fmt.Sprint(ev.Data["delta"])
		}
		return nil
	})
	if err != nil {
		t.Fatalf("reattach after finish failed: %v", err)
	}
	if got != "done-offline" {
		t.Fatalf("expected %q, got %q", "done-offline", got)
	}
}

func TestTurnRunnerInterrupt(t *testing.T) {
	base := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	m := NewManager(base, exe)
	started := make(chan struct{}, 1)
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- m.StartAndRun(ctx, StartRequest{
			RunID:              "run-stop",
			ThreadID:           "thread-1",
			Cwd:                base,
			Prompt:             "block",
			ProviderInstanceID: "codex",
			Model:              "test",
		}, func(_ int64, ev provider.Event) error {
			if ev.Type == "turn.started" {
				select {
				case started <- struct{}{}:
				default:
				}
			}
			return nil
		})
	}()
	<-started
	cancel()
	if err := <-errCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

func TestTurnRunnerSteerWaitsForDelayedAckAndRespectsContext(t *testing.T) {
	base := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	m := NewManager(base, exe)
	started := make(chan struct{}, 1)
	runDone := make(chan error, 1)
	runCtx, runCancel := context.WithCancel(context.Background())
	defer runCancel()
	go func() {
		runDone <- m.StartAndRun(runCtx, StartRequest{
			RunID:              "run-steer-wait",
			ThreadID:           "thread-1",
			Cwd:                base,
			Prompt:             "block",
			ProviderInstanceID: "codex",
			Model:              "test",
		}, func(_ int64, ev provider.Event) error {
			if ev.Type == "turn.started" {
				select {
				case started <- struct{}{}:
				default:
				}
			}
			return nil
		})
	}()
	<-started

	// Delayed ack succeeds cleanly after OnSteerSubmitted fires.
	submitted := make(chan struct{}, 1)
	if err := m.Steer(context.Background(), "run-steer-wait", provider.Request{
		RunID:              "run-steer-wait",
		ThreadID:           "thread-1",
		ProviderInstanceID: "codex",
		Prompt:             "delayed-ack",
		OnSteerSubmitted:   func() { submitted <- struct{}{} },
	}); err != nil {
		t.Fatalf("expected delayed steer ack to succeed, got %v", err)
	}
	select {
	case <-submitted:
	default:
		t.Fatal("expected OnSteerSubmitted callback to fire")
	}

	// Caller cancellation aborts a pending steer promptly.
	steerCtx, steerCancel := context.WithCancel(context.Background())
	submitted2 := make(chan struct{}, 1)
	steerErr := make(chan error, 1)
	go func() {
		steerErr <- m.Steer(steerCtx, "run-steer-wait", provider.Request{
			RunID:              "run-steer-wait",
			ThreadID:           "thread-1",
			ProviderInstanceID: "codex",
			Prompt:             "wait-for-ctx",
			OnSteerSubmitted:   func() { submitted2 <- struct{}{} },
		})
	}()
	<-submitted2
	steerCancel()
	select {
	case err := <-steerErr:
		if err == nil {
			t.Fatal("expected cancelled steer to return error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancelled steer did not return promptly")
	}

	// Cancelling the run itself exits the runner cleanly.
	runCancel()
	if err := <-runDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

func TestTurnRunnerSteerMissingSocketReturnsNotDelivered(t *testing.T) {
	base := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	m := NewManager(base, exe)
	err = m.Steer(context.Background(), "run-already-exited", provider.Request{
		RunID:              "run-already-exited",
		ThreadID:           "thread-1",
		ProviderInstanceID: "codex",
		Prompt:             "hello",
	})
	if !errors.Is(err, provider.ErrSteerNotDelivered) {
		t.Fatalf("expected ErrSteerNotDelivered for missing runner socket, got %v", err)
	}
}
