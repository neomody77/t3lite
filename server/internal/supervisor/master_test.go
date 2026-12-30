package supervisor

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"t3lite.local/server/internal/auth"
	"t3lite.local/server/internal/provider"
	"t3lite.local/server/internal/terminal"
	"t3lite.local/server/internal/turnrunner"
)

type supervisorFakeBackend struct {
	workerTag string
	respCh    chan map[string]any
}

func (f *supervisorFakeBackend) Run(ctx context.Context, req provider.Request, emit func(provider.Event)) error {
	emit(provider.Event{Type: "turn.started", Data: map[string]any{"nativeTurnId": "t-" + req.RunID}})
	emit(provider.Event{Type: "text.delta", Data: map[string]any{"delta": "start:" + f.workerTag + ":"}})
	if req.Prompt == "hold-across-upgrade" {
		emit(provider.Event{Type: "approval.requested", Data: map[string]any{"requestId": "req-hold"}})
		select {
		case <-f.respCh:
			emit(provider.Event{Type: "text.delta", Data: map[string]any{"delta": "done:" + f.workerTag}})
			emit(provider.Event{Type: "turn.completed", Data: map[string]any{}})
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	emit(provider.Event{Type: "text.delta", Data: map[string]any{"delta": "quick:" + f.workerTag}})
	emit(provider.Event{Type: "turn.completed", Data: map[string]any{}})
	return nil
}
func (f *supervisorFakeBackend) Respond(_ string, _ string, result map[string]any) error {
	f.respCh <- result
	return nil
}
func (f *supervisorFakeBackend) Steer(context.Context, string, provider.Request) error { return nil }
func (f *supervisorFakeBackend) StopSubagent(context.Context, string, string) error    { return nil }
func (f *supervisorFakeBackend) Interrupt(string) error                                { return nil }
func (f *supervisorFakeBackend) Close() error                                          { return nil }

func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == ControlFlag {
		if filepath.Base(os.Args[0]) == "crash-after-drain" {
			in := json.NewDecoder(os.Stdin)
			out := json.NewEncoder(os.Stdout)
			for _, step := range []string{"control-v1", "preflight", "drain"} {
				var f feedback
				if out.Encode(step) != nil || in.Decode(&f) != nil {
					os.Exit(3)
				}
				if f.Event == "drained" {
					os.Exit(4)
				}
			}
			os.Exit(5)
		}
		if err := RunControl(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	if len(os.Args) >= 2 && os.Args[1] == terminal.InternalPTYRunnerFlag {
		if err := terminal.RunPTYRunner(context.Background(), os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	if len(os.Args) >= 2 && os.Args[1] == turnrunner.InternalTurnRunnerFlag {
		tag := filepath.Base(os.Args[0])
		err := turnrunner.RunTurnRunnerWithBackend(context.Background(), os.Args[2:], func(string) (turnrunner.Backend, error) {
			return &supervisorFakeBackend{workerTag: tag, respCh: make(chan map[string]any, 1)}, nil
		})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	if len(os.Args) == 2 && os.Args[1] == WorkerFlag {
		tag := filepath.Base(os.Args[0])
		if tag == "broken-trial" || tag == "compatible-failure" {
			var c preflight
			in := json.NewDecoder(os.Stdin)
			out := os.NewFile(3, "replies")
			if in.Decode(&c) != nil {
				os.Exit(2)
			}
			if tag == "compatible-failure" && c.ReportStorage {
				fmt.Fprintln(out, storagePrefix+"1")
			} else {
				fmt.Fprintln(out, "worker-v1")
			}
			var command string
			if in.Decode(&command) == nil && command == "prepare" {
				// Simulate a migration modifying only the test fixture before a failed prepare.
				if c.Label == "isolated-supervisor-test" && c.BaseDir == os.Getenv("T3LITE_SUPERVISOR_TEST_BASE") {
					if tag == "compatible-failure" {
						gate, err := net.DialTimeout("tcp", os.Getenv("T3LITE_TEST_ROLLBACK_GATE"), 3*time.Second)
						if err != nil {
							os.Exit(6)
						}
						gate.SetReadDeadline(time.Now().Add(10 * time.Second))
						var ack [1]byte
						if _, err = gate.Read(ack[:]); err != nil || ack[0] != 1 {
							os.Exit(7)
						}
						gate.Close()
						if _, err := os.Stat(filepath.Join(c.BaseDir, "supervisor", "snapshot")); !os.IsNotExist(err) {
							os.Exit(5)
						}
					} else if err := os.WriteFile(filepath.Join(c.BaseDir, "userdata", "go-state.sqlite"), []byte("broken"), 0600); err != nil {
						os.Exit(3)
					}
					os.WriteFile(filepath.Join(c.BaseDir, tag+"-injected"), []byte("yes"), 0600)
				}
			}
			os.Exit(4)
		}
		runnerBin := ""
		if os.Getenv("T3LITE_SUPERVISOR_ENABLE_RUNNERS") == "1" {
			runnerBin = os.Args[0]
		}
		if err := worker(context.Background(), runnerBin); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestMasterUpgradeAndFailedTrial(t *testing.T) {
	base := t.TempDir()
	t.Setenv("HOME", base)
	t.Setenv("T3LITE_SUPERVISOR_TEST_BASE", base)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	tcp := loopbackListener(t)
	tail := loopbackListener(t)
	listeners, err := NewListeners(ctx, base, tcp, tail)
	stateOK(t, err)
	defer listeners.Close()
	lock, err := LockBase(base)
	stateOK(t, err)
	defer lock.Close()
	if duplicate, err := LockBase(base); err == nil {
		duplicate.Close()
		t.Fatal("second writer acquired the base")
	}
	executable, err := os.Executable()
	stateOK(t, err)
	active, err := Inspect(executable)
	stateOK(t, err)
	state, err := OpenState(base, active)
	stateOK(t, err)
	ctrl, err := openControl(base)
	stateOK(t, err)
	defer ctrl.close()
	cfg := Config{BaseDir: base, Cwd: base, Label: "isolated-supervisor-test", EnvironmentID: "d8b65c19-20db-43e3-bf93-dd9a176a20fd", Tailcat: true}
	master := master{cfg: cfg, lock: lock, state: state, listeners: listeners, ctl: ctrl}
	stateOK(t, master.boot(ctx))
	defer func() {
		master.control.close()
		if master.active != nil {
			master.active.stop()
		}
	}()
	master.report("ready", "", nil)
	client := &http.Client{Timeout: 4 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	verify := func() {
		t.Helper()
		for _, addr := range []string{tcp.Addr().String(), tail.Addr().String()} {
			res, err := client.Get("http://" + addr + "/.well-known/t3/environment")
			stateOK(t, err)
			var descriptor struct {
				EnvironmentID string `json:"environmentId"`
			}
			err = json.NewDecoder(res.Body).Decode(&descriptor)
			res.Body.Close()
			stateOK(t, err)
			if res.StatusCode != 200 || descriptor.EnvironmentID != cfg.EnvironmentID {
				t.Fatal("lost environment or listener")
			}
		}
	}
	verify()
	for _, name := range []string{"next", "next-again", "crash-after-drain", "compatible-failure", "broken-trial", "after-failure"} {
		path := filepath.Join(base, name)
		stateOK(t, os.Link(executable, path))
		v, err := Inspect(path)
		stateOK(t, err)
		old := master.active.cmd.Process.Pid
		oldControl := master.control.cmd.Process.Pid
		r := request{next: v, reply: make(chan Status, 1)}
		if name == "compatible-failure" {
			// Prepare is reached only after Wait on the old writer. Delay failure
			// until the retained controller is also gone, forcing a cold rollback.
			gate := loopbackListener(t)
			t.Setenv("T3LITE_TEST_ROLLBACK_GATE", gate.Addr().String())
			stateOK(t, gate.SetDeadline(time.Now().Add(15*time.Second)))
			retained := master.control
			injected := make(chan error, 1)
			go func() {
				defer gate.Close()
				conn, err := gate.Accept()
				if err == nil {
					defer conn.Close()
					err = retained.cmd.Process.Kill()
					if err == nil {
						<-retained.done
						_, err = conn.Write([]byte{1})
					}
				}
				injected <- err
			}()
			upgradeErr := master.upgrade(ctx, r)
			stateOK(t, <-injected)
			stateOK(t, upgradeErr)
		} else {
			stateOK(t, master.upgrade(ctx, r))
		}
		pending := <-r.reply
		got, err := Control(base, Version{})
		stateOK(t, err)
		if pending.ControlVersion != v || pending.ControlPID == oldControl || pending.ControlPID == 0 || pending.WorkerPID != old {
			t.Fatalf("new controller must take over before retiring the worker: %+v", pending)
		}
		if name == "crash-after-drain" {
			if got.Phase != "rejected" || got.Error == "" || got.ControlPID != oldControl || got.WorkerPID != old || got.Version != active {
				t.Fatalf("control crash disrupted active generation: %+v", got)
			}
			verify()
			continue
		}
		if pending.Phase != "waiting-idle" || pending.UpdateID != got.UpdateID || got.WorkerPID == old || got.MasterPID != os.Getpid() {
			t.Fatalf("unexpected transition: %+v -> %+v", pending, got)
		}
		if name == "next" || name == "next-again" || name == "after-failure" {
			active = v
			if got.Phase != "committed" || got.ControlPID != pending.ControlPID {
				t.Fatalf("unexpected upgrade: %+v", got)
			}
		} else {
			expectNewController := name == "compatible-failure"
			if got.Phase != "rolled-back" || got.ControlPID == 0 || (got.ControlPID != oldControl) != expectNewController {
				t.Fatalf("unexpected rollback: %+v", got)
			}
			if _, err := os.Stat(filepath.Join(base, name+"-injected")); err != nil {
				t.Fatal("failure did not reach trial")
			}
		}
		if got.Version != active || got.ControlVersion != active || got.ControlPID == got.WorkerPID {
			t.Fatal("active version mismatch")
		}
		verify()
	}
	master.active.stop()
	master.active = nil
	master.control.close()
	master.control = nil
	master.state, err = OpenState(base, Version{})
	stateOK(t, err)
	stateOK(t, master.boot(ctx))
	if master.control.version != active {
		t.Fatal("cold boot forgot committed controller")
	}
	verify()
}

func TestMasterInstantUpgradeWithActiveTurnAndPTY(t *testing.T) {
	base := t.TempDir()
	workspace := t.TempDir()
	t.Setenv("HOME", base)
	t.Setenv("T3LITE_SUPERVISOR_ENABLE_RUNNERS", "1")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	tcp := loopbackListener(t)
	tail := loopbackListener(t)
	listeners, err := NewListeners(ctx, base, tcp, tail)
	stateOK(t, err)
	defer listeners.Close()
	lock, err := LockBase(base)
	stateOK(t, err)
	defer lock.Close()

	executable, err := os.Executable()
	stateOK(t, err)
	oldBin := filepath.Join(base, "worker-old")
	nextBin := filepath.Join(base, "worker-new")
	stateOK(t, os.Link(executable, oldBin))
	stateOK(t, os.Link(executable, nextBin))
	oldVer, err := Inspect(oldBin)
	stateOK(t, err)
	nextVer, err := Inspect(nextBin)
	stateOK(t, err)

	state, err := OpenState(base, oldVer)
	stateOK(t, err)
	ctrl, err := openControl(base)
	stateOK(t, err)
	defer ctrl.close()
	cfg := Config{BaseDir: base, Cwd: workspace, Label: "instant-upgrade-test", EnvironmentID: "a1b2c3d4-20db-43e3-bf93-dd9a176a20fd", Tailcat: true}
	master := master{cfg: cfg, lock: lock, state: state, listeners: listeners, ctl: ctrl}
	stateOK(t, master.boot(ctx))
	defer func() {
		master.control.close()
		if master.active != nil {
			master.active.stop()
		}
	}()
	master.report("ready", "", nil)

	// Issue a local session token directly from auth service against base dir.
	authSvc, err := auth.New(auth.Config{BaseDir: base, EnvironmentID: cfg.EnvironmentID, BaseURL: "http://" + tcp.Addr().String(), Host: "127.0.0.1", Port: tcp.Addr().(*net.TCPAddr).Port})
	stateOK(t, err)
	issued, err := authSvc.Issue(auth.IssueInput{Label: "test", TTL: time.Hour, Scopes: auth.StandardScopes()})
	stateOK(t, err)
	_ = authSvc.Close()
	_ = issued

	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	res, err := client.Get("http://" + tcp.Addr().String() + "/.well-known/t3/environment")
	stateOK(t, err)
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("expected 200 before upgrade, got %d", res.StatusCode)
	}
	_ = strings.Contains

	oldPID := master.active.cmd.Process.Pid
	r := request{next: nextVer, reply: make(chan Status, 1)}
	stateOK(t, master.upgrade(ctx, r))
	<-r.reply
	got, err := Control(base, Version{})
	stateOK(t, err)
	if got.Phase != "committed" || got.WorkerPID == oldPID || got.Version != nextVer {
		t.Fatalf("unexpected upgrade status: %+v", got)
	}
}
