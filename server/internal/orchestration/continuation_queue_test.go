package orchestration

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestContinuationQueueOutcome(t *testing.T) {
	for _, scenario := range []string{"success", "failure", "interrupt", "legacy-success", "legacy-failure", "continue-only"} {
		t.Run(scenario, func(t *testing.T) {
			started := make(chan string, 8)
			finish := make(chan struct{})
			e, ctx := fixtureEngine(t, func(ctx context.Context, r RunRequest, _ func(RunEvent) error) error {
				started <- r.RunID
				switch r.RunID {
				case coreRunID(1):
					<-ctx.Done()
					return ctx.Err()
				case coreRunID(4):
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-finish:
						if scenario == "failure" || scenario == "legacy-failure" {
							return errors.New("native resume denied")
						}
					}
				}
				return nil
			})
			ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			wake, unsub := e.Store.Subscribe()
			defer unsub()
			send := func(cmd Object) {
				t.Helper()
				if _, err := e.Dispatch(ctx, cmd); err != nil {
					t.Fatal(err)
				}
			}
			expect := func(n int) {
				t.Helper()
				select {
				case got := <-started:
					if got != coreRunID(n) {
						t.Fatalf("expected run %d, got %s", n, got)
					}
				case <-ctx.Done():
					t.Fatalf("run %d never started", n)
				}
			}
			wait := func(n int, status string) {
				t.Helper()
				waitProjection(t, ctx, e, wake, func(p Object) bool { return find(p, "runs", coreRunID(n))["status"] == status })
			}
			stop := func(n int) {
				cmd := coreCommand("run.interrupt", "stop-"+coreRunID(n))
				cmd["runId"], cmd["holdQueue"] = coreRunID(n), true
				send(cmd)
				wait(n, "interrupted")
			}
			checkHeld := func() {
				t.Helper()
				queue := coreQueueOrder(coreProjection(t, e))
				if len(queue) != 2 {
					t.Fatalf("queue length %d", len(queue))
				}
				for i, id := range []string{"b", "c"} {
					if queue[i]["id"] != coreRunID(i+2) || queue[i]["userMessageId"] != id || queue[i]["queueHeld"] != true {
						t.Fatalf("changed queue at %d: %v", i, queue[i])
					}
				}
			}
			coreSend(t, e, ctx, "a", "A", false)
			expect(1)
			coreSend(t, e, ctx, "b", "B", false)
			coreSend(t, e, ctx, "c", "C", false)
			stop(1)
			cmd := sendCommand("continue", "d")
			cmd["dispatchMode"] = Object{"type": "start_immediately"}
			cmd["manualContinuationOfRunId"] = coreRunID(1)
			legacy := scenario == "legacy-failure" || scenario == "legacy-success"
			if !legacy {
				cmd["resumeQueueOnCompletion"] = scenario != "continue-only"
			}
			send(cmd)
			send(cmd)
			cmd["commandId"], cmd["messageId"] = "duplicate", "duplicate"
			if _, err := e.Dispatch(ctx, cmd); err == nil {
				t.Fatal("accepted duplicate continuation")
			}
			if legacy {
				ack := coreCommand("queue.resume", "ack")
				send(ack)
				send(ack)
			}
			expect(4)
			checkHeld()
			if scenario == "interrupt" {
				stop(4)
			} else {
				close(finish)
			}
			if scenario == "failure" || scenario == "legacy-failure" {
				wait(4, "failed")
			}
			if scenario == "continue-only" {
				wait(4, "completed")
			}
			if scenario != "success" && scenario != "legacy-success" {
				if _, err := e.Dispatch(ctx, coreCommand("queue.resume", "late")); err == nil {
					t.Fatal("accepted ambiguous late resume")
				}
				if scenario != "continue-only" {
					if err := e.finishRun(ctx, "thread", coreRunID(4), "completed", nil); err != nil {
						t.Fatal(err)
					}
				}
				checkHeld()
				only := coreCommand("queue.resume", "explicit")
				only["queueOnly"] = true
				send(only)
				send(only)
			}
			expect(2)
			expect(3)
			wait(3, "completed")
			if len(started) != 0 || len(Arr(coreProjection(t, e)["runs"])) != 4 {
				t.Fatal("duplicate execution")
			}
		})
	}
}
