package turnrunner

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"t3lite.local/server/internal/provider"
	"t3lite.local/server/internal/runtimeipc"
)

type Backend interface {
	Run(ctx context.Context, req provider.Request, emit func(provider.Event)) error
	Respond(runID, requestID string, result map[string]any) error
	Steer(ctx context.Context, runID string, req provider.Request) error
	StopSubagent(ctx context.Context, runID, id string) error
	Interrupt(runID string) error
	Close() error
}

// An outbox claim authorizes one submission. A replacement host may only
// observe its receipt, including when the original socket has disappeared.
type controlReceipt struct {
	submitted chan struct{}
	done      chan struct{}
	result    runnerFrame
}

type turnRunner struct {
	controls map[string]*controlReceipt
	sockPath string
	sockInfo os.FileInfo
	ln       net.Listener
	backend  Backend

	mu                  sync.Mutex
	cond                *sync.Cond
	started             bool
	runID               string
	runCtx              context.Context
	runCancel           context.CancelFunc
	events              []SequencedEvent
	lastSeq             int64
	sentSeq             int64
	reasoningBytes      int64
	streamFlushInterval time.Duration
	done                bool
	doneErr             string
	cancelled           bool
	acked               bool
	attachGen           int64
	attachConn          net.Conn
	startTimer          *time.Timer
	doneTimer           *time.Timer

	shutdownOnce sync.Once
	shutdownCh   chan struct{}
}

func RunTurnRunner(ctx context.Context, args []string) error {
	return RunTurnRunnerWithBackend(ctx, args, nil)
}

func RunTurnRunnerWithBackend(ctx context.Context, args []string, factory func(baseDir string) (Backend, error)) error {
	fs := flag.NewFlagSet("t3lite-turn-runner", flag.ContinueOnError)
	baseDir := fs.String("base-dir", "", "base directory")
	sockPath := fs.String("socket", "", "unix socket path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*baseDir) == "" || strings.TrimSpace(*sockPath) == "" {
		return errors.New("turn runner requires --base-dir and --socket")
	}
	signal.Ignore(syscall.SIGHUP)
	var backend Backend
	var err error
	if factory != nil {
		backend, err = factory(*baseDir)
	} else {
		backend, err = provider.New(provider.Config{BaseDir: *baseDir})
	}
	if err != nil {
		return err
	}
	defer func() {
		_ = backend.Close()
	}()
	ln, info, err := listenRunner(*sockPath)
	if err != nil {
		return err
	}
	r := &turnRunner{
		sockPath:   *sockPath,
		sockInfo:   info,
		ln:         ln,
		backend:    backend,
		shutdownCh: make(chan struct{}),
	}
	r.cond = sync.NewCond(&r.mu)
	r.startTimer = time.AfterFunc(10*time.Second, func() {
		r.mu.Lock()
		started := r.started
		r.mu.Unlock()
		if !started {
			r.shutdown()
		}
	})
	defer r.cleanup()

	go func() {
		select {
		case <-ctx.Done():
			r.interruptRun()
			r.shutdown()
		case <-r.shutdownCh:
		}
	}()

	for {
		conn, acceptErr := ln.Accept()
		if acceptErr != nil {
			select {
			case <-r.shutdownCh:
				return nil
			default:
				if errors.Is(acceptErr, net.ErrClosed) {
					return nil
				}
				return acceptErr
			}
		}
		go r.handleConn(conn)
	}
}

// A finished attempt can keep serving uncommitted receipts after the same
// run ID starts again. Serialize bind and compare-and-unlink across processes.
func withSocketLock(path string, fn func() error) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, ".runner-bind.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	return fn()
}

func listenRunner(path string) (ln net.Listener, info os.FileInfo, err error) {
	err = withSocketLock(path, func() error {
		var err error
		ln, err = runtimeipc.ListenUnix(path)
		if err != nil {
			return err
		}
		ln.(*net.UnixListener).SetUnlinkOnClose(false)
		info, err = os.Lstat(path)
		if err != nil {
			_ = ln.Close()
		}
		return err
	})
	return
}

func (r *turnRunner) cleanup() {
	r.mu.Lock()
	if r.startTimer != nil {
		r.startTimer.Stop()
	}
	if r.doneTimer != nil {
		r.doneTimer.Stop()
	}
	conn := r.attachConn
	r.attachConn = nil
	r.cond.Broadcast()
	r.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
	_ = r.ln.Close()
	_ = withSocketLock(r.sockPath, func() error {
		if info, err := os.Lstat(r.sockPath); err == nil && os.SameFile(info, r.sockInfo) {
			return os.Remove(r.sockPath)
		}
		return nil
	})
}

func (r *turnRunner) shutdown() {
	r.shutdownOnce.Do(func() {
		r.mu.Lock()
		close(r.shutdownCh)
		r.cond.Broadcast()
		r.mu.Unlock()
		_ = r.ln.Close()
	})
}

func (r *turnRunner) interruptRun() {
	r.mu.Lock()
	cancel := r.runCancel
	runID := r.runID
	r.mu.Unlock()
	if runID != "" {
		_ = r.backend.Interrupt(runID)
	}
	if cancel != nil {
		cancel()
	}
}

func (r *turnRunner) flushInterval() time.Duration {
	if r.streamFlushInterval > 0 {
		return r.streamFlushInterval
	}
	return 150 * time.Millisecond
}

func (r *turnRunner) startRun(start StartRequest) error {
	r.mu.Lock()
	if r.started {
		r.mu.Unlock()
		return nil
	}
	if strings.TrimSpace(start.RunID) == "" || strings.TrimSpace(start.ThreadID) == "" {
		r.mu.Unlock()
		return errors.New("runId and threadId are required")
	}
	if r.startTimer != nil {
		r.startTimer.Stop()
	}
	runCtx, runCancel := context.WithCancel(context.Background())
	r.started = true
	r.runID = start.RunID
	r.runCtx = runCtx
	r.runCancel = runCancel
	r.mu.Unlock()

	req := start.ToProviderRequest()
	go func() {
		defer runCancel()
		err := r.backend.Run(runCtx, req, func(ev provider.Event) {
			r.mu.Lock()
			r.reasoningBytes += int64(reasoningDeltaBytes(ev))
			var merged bool
			r.events, merged = coalesceIntoUnsent(r.events, r.sentSeq, ev)
			if !merged {
				r.lastSeq++
				r.events = append(r.events, SequencedEvent{Seq: r.lastSeq, Event: ev})
			}
			r.cond.Broadcast()
			r.mu.Unlock()
		})
		r.mu.Lock()
		r.done = true
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				r.cancelled = true
			} else {
				r.doneErr = err.Error()
			}
		} else if runCtx.Err() != nil {
			r.cancelled = true
		}
		if !r.acked {
			// Retain terminal state briefly so a turn finishing mid-upgrade still delivers done.
			r.doneTimer = time.AfterFunc(10*time.Minute, func() {
				r.shutdown()
			})
		}
		r.cond.Broadcast()
		r.mu.Unlock()
	}()
	return nil
}

func (r *turnRunner) trimAckedLocked(ackSeq int64) {
	if ackSeq <= 0 || len(r.events) == 0 {
		return
	}
	cut := 0
	for cut < len(r.events) && r.events[cut].Seq <= ackSeq {
		cut++
	}
	if cut > 0 {
		remaining := make([]SequencedEvent, len(r.events)-cut)
		copy(remaining, r.events[cut:])
		r.events = remaining
	}
}

func (r *turnRunner) handleAttach(conn net.Conn, dec *json.Decoder, enc *json.Encoder, afterSeq int64) {
	defer conn.Close()
	r.mu.Lock()
	if !r.started {
		r.mu.Unlock()
		_ = enc.Encode(runnerFrame{Type: "error", Error: "run not started"})
		return
	}
	r.attachGen++
	gen := r.attachGen
	if afterSeq > r.sentSeq {
		r.sentSeq = afterSeq
	}
	prevConn := r.attachConn
	r.attachConn = conn
	r.cond.Broadcast()
	r.mu.Unlock()
	if prevConn != nil && prevConn != conn {
		_ = prevConn.Close()
	}

	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		for {
			var ack runnerCommand
			if err := dec.Decode(&ack); err != nil {
				r.mu.Lock()
				if r.attachGen == gen {
					r.attachConn = nil
					r.cond.Broadcast()
				}
				r.mu.Unlock()
				return
			}
			if ack.Type == "ack" {
				r.mu.Lock()
				r.trimAckedLocked(ack.Seq)
				r.mu.Unlock()
			}
		}
	}()

	cursor := afterSeq
	var lastStreamSend time.Time
	for {
		r.mu.Lock()
		for r.attachGen == gen && r.attachConn == conn {
			hasNext := false
			for _, ev := range r.events {
				if ev.Seq > cursor {
					hasNext = true
					break
				}
			}
			if hasNext || r.done {
				break
			}
			select {
			case <-r.shutdownCh:
				r.mu.Unlock()
				return
			default:
			}
			r.cond.Wait()
		}
		if r.attachGen != gen || r.attachConn != conn {
			r.mu.Unlock()
			return
		}
		var batch []SequencedEvent
		allCoalescible := true
		allReasoningOrUsage := true
		totalDeltaBytes := 0
		for _, ev := range r.events {
			if ev.Seq > cursor {
				batch = append(batch, ev)
				if !isCoalescibleStreamEvent(ev.Event) {
					allCoalescible = false
					allReasoningOrUsage = false
				} else {
					if !isReasoningOrUsage(ev.Event) {
						allReasoningOrUsage = false
					}
					totalDeltaBytes += deltaPayloadBytes(ev.Event)
				}
			}
		}
		if len(batch) > 0 && !r.done && allCoalescible && totalDeltaBytes < immediateFlushBytes && !lastStreamSend.IsZero() {
			interval := r.flushInterval()
			if allReasoningOrUsage {
				if r.reasoningBytes >= 256<<10 && interval < 2000*time.Millisecond {
					interval = 2000 * time.Millisecond
				} else if r.reasoningBytes >= 64<<10 && interval < 1000*time.Millisecond {
					interval = 1000 * time.Millisecond
				} else if r.reasoningBytes >= 16<<10 && interval < 400*time.Millisecond {
					interval = 400 * time.Millisecond
				}
			}
			if wait := interval - time.Since(lastStreamSend); wait > 0 {
				timer := time.AfterFunc(wait, func() {
					r.mu.Lock()
					r.cond.Broadcast()
					r.mu.Unlock()
				})
				r.cond.Wait()
				timer.Stop()
				r.mu.Unlock()
				continue
			}
		}
		if len(batch) > 0 && batch[len(batch)-1].Seq > r.sentSeq {
			r.sentSeq = batch[len(batch)-1].Seq
		}
		done := r.done
		lastSeq := r.lastSeq
		doneErr := r.doneErr
		cancelled := r.cancelled
		r.mu.Unlock()

		for _, ev := range batch {
			if err := enc.Encode(runnerFrame{Type: "event", Seq: ev.Seq, Event: ev.Event}); err != nil {
				r.mu.Lock()
				if r.attachGen == gen {
					r.attachConn = nil
				}
				r.mu.Unlock()
				return
			}
			cursor = ev.Seq
		}
		if len(batch) > 0 {
			if allCoalescible {
				lastStreamSend = time.Now()
			} else {
				lastStreamSend = time.Time{}
			}
		}
		if done {
			_ = enc.Encode(runnerFrame{Type: "done", Seq: lastSeq, Error: doneErr, Cancelled: cancelled})
			// Keep connection open briefly or wait for reader EOF / ack_done.
			select {
			case <-readerDone:
			case <-r.shutdownCh:
			case <-time.After(5 * time.Second):
			}
			return
		}
	}
}

func (r *turnRunner) handleConn(conn net.Conn) {
	dec := json.NewDecoder(bufio.NewReaderSize(conn, 64<<10))
	enc := json.NewEncoder(conn)
	var cmd runnerCommand
	if err := dec.Decode(&cmd); err != nil {
		_ = conn.Close()
		return
	}
	if cmd.Type == "steer" && cmd.EffectID == "" {
		r.mu.Lock()
		done := r.done
		r.mu.Unlock()
		if done {
			_ = enc.Encode(runnerFrame{Type: "steer_result", Error: "turn already finished", NotDelivered: true})
			_ = conn.Close()
			return
		}
	}
	var receipt *controlReceipt
	if cmd.EffectID != "" && (cmd.Type == "steer" || cmd.Type == "respond" || cmd.Type == "observe") {
		r.mu.Lock()
		if r.controls == nil {
			r.controls = make(map[string]*controlReceipt)
		}
		var known bool
		receipt, known = r.controls[cmd.EffectID]
		if !known && cmd.Type == "steer" && r.done {
			r.mu.Unlock()
			_ = enc.Encode(runnerFrame{Type: "steer_result", Error: "turn already finished", NotDelivered: true})
			_ = conn.Close()
			return
		}
		if known || cmd.Type == "observe" || r.done || (cmd.Type == "steer" && cmd.Steer == nil) {
			// A missing observation wins against a late socket reader. Retain
			// a tombstone until runner exit, even after host acknowledgement.
			if !known {
				r.controls[cmd.EffectID] = nil
			}
			r.mu.Unlock()
			defer conn.Close()
			if receipt == nil {
				_ = enc.Encode(runnerFrame{Type: "result", Error: "control delivery could not be confirmed; not retried"})
				return
			}
			disconnected := make(chan struct{})
			go func() { _, _ = conn.Read(make([]byte, 1)); close(disconnected) }()
			select {
			case <-disconnected:
				return
			case <-receipt.submitted:
				if enc.Encode(runnerFrame{Type: "steer_submitted", OK: true}) != nil {
					return
				}
			case <-receipt.done:
			case <-r.shutdownCh:
				return
			}
			select {
			case <-disconnected:
				return
			case <-receipt.done:
				_ = enc.Encode(receipt.result)
			case <-r.shutdownCh:
			}
			return
		}
		receipt = &controlReceipt{submitted: make(chan struct{}), done: make(chan struct{})}
		r.controls[cmd.EffectID] = receipt
		r.mu.Unlock()
		_ = enc.Encode(runnerFrame{Type: "control_registered", OK: true})
	}
	finish := func(frame runnerFrame) {
		if receipt != nil {
			receipt.result = frame
			close(receipt.done)
		}
		_ = enc.Encode(frame)
		_ = conn.Close()
	}
	switch cmd.Type {
	case "start":
		if cmd.Start == nil {
			_ = enc.Encode(runnerFrame{Type: "result", OK: false, Error: "missing start payload"})
			_ = conn.Close()
			return
		}
		if err := r.startRun(*cmd.Start); err != nil {
			_ = enc.Encode(runnerFrame{Type: "result", OK: false, Error: err.Error()})
			_ = conn.Close()
			return
		}
		_ = enc.Encode(runnerFrame{Type: "result", OK: true, RunnerPID: os.Getpid()})
		_ = conn.Close()
	case "attach":
		r.handleAttach(conn, dec, enc, cmd.AfterSeq)
	case "respond":
		r.mu.Lock()
		runID := r.runID
		r.mu.Unlock()
		if cmd.RunID != "" {
			runID = cmd.RunID
		}
		err := r.backend.Respond(runID, cmd.RequestID, cmd.Result)
		result := runnerFrame{Type: "result", OK: err == nil}
		if err != nil {
			result.Error = err.Error()
		}
		finish(result)
	case "steer":
		if cmd.Steer == nil {
			finish(runnerFrame{Type: "steer_result", Error: "missing steer payload"})
			return
		}
		r.mu.Lock()
		runID := r.runID
		runCtx := r.runCtx
		r.mu.Unlock()
		if cmd.Steer.RunID != "" {
			runID = cmd.Steer.RunID
		}
		if runCtx == nil {
			runCtx = context.Background()
		}
		var writeMu sync.Mutex
		submitted := sync.OnceFunc(func() {
			writeMu.Lock()
			if receipt != nil {
				close(receipt.submitted)
			}
			_ = enc.Encode(runnerFrame{Type: "steer_submitted", OK: true})
			writeMu.Unlock()
		})
		callCtx, cancel := context.WithCancel(runCtx)
		stopWatch := make(chan struct{})
		go func() {
			select {
			case <-r.shutdownCh:
				cancel()
			case <-stopWatch:
			}
		}()
		err := r.backend.Steer(callCtx, runID, provider.Request{
			RunID:              runID,
			ThreadID:           cmd.Steer.ThreadID,
			ProviderInstanceID: cmd.Steer.ProviderInstanceID,
			Prompt:             cmd.Steer.Prompt,
			Context:            cmd.Steer.Context,
			Attachments:        cmd.Steer.Attachments,
			OnSteerSubmitted:   submitted,
		})
		close(stopWatch)
		cancel()
		writeMu.Lock()
		result := runnerFrame{Type: "steer_result", OK: err == nil, NotDelivered: errors.Is(err, provider.ErrSteerNotDelivered)}
		if err != nil {
			result.Error = err.Error()
		}
		finish(result)
		writeMu.Unlock()
	case "stop_subagent":
		r.mu.Lock()
		runID := r.runID
		r.mu.Unlock()
		if cmd.RunID != "" {
			runID = cmd.RunID
		}
		callCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		err := r.backend.StopSubagent(callCtx, runID, cmd.TargetID)
		cancel()
		if err != nil {
			_ = enc.Encode(runnerFrame{Type: "result", OK: false, Error: err.Error()})
		} else {
			_ = enc.Encode(runnerFrame{Type: "result", OK: true})
		}
		_ = conn.Close()
	case "interrupt":
		r.interruptRun()
		_ = enc.Encode(runnerFrame{Type: "result", OK: true})
		_ = conn.Close()
	case "ack_done", "ack_control":
		r.mu.Lock()
		if cmd.Type == "ack_done" {
			r.acked = true
		} else {
			if r.controls == nil {
				r.controls = make(map[string]*controlReceipt)
			}
			r.controls[cmd.EffectID] = nil
		}
		shutdown := r.acked
		if shutdown {
			for _, c := range r.controls {
				if c != nil {
					shutdown = false
					break
				}
			}
		}
		if shutdown && r.doneTimer != nil {
			r.doneTimer.Stop()
		}
		r.mu.Unlock()
		_ = enc.Encode(runnerFrame{Type: "result", OK: true})
		_ = conn.Close()
		if shutdown {
			r.shutdown()
		}
	case "ping":
		r.mu.Lock()
		resp := runnerFrame{
			Type:      "pong",
			OK:        r.started,
			RunID:     r.runID,
			Done:      r.done,
			LastSeq:   r.lastSeq,
			RunnerPID: os.Getpid(),
		}
		r.mu.Unlock()
		_ = enc.Encode(resp)
		_ = conn.Close()
	default:
		_ = enc.Encode(runnerFrame{Type: "result", OK: false, Error: "unknown command"})
		_ = conn.Close()
	}
}
