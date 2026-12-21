package supervisor

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == WorkerFlag {
		if filepath.Base(os.Args[0]) == "broken-trial" {
			var c Config
			in := json.NewDecoder(os.Stdin)
			out := os.NewFile(3, "replies")
			if in.Decode(&c) != nil {
				os.Exit(2)
			}
			fmt.Fprintln(out, "worker-v1")
			var command string
			if in.Decode(&command) == nil && command == "prepare" {
				// Simulate a migration modifying only the test fixture before a failed prepare.
				if c.Label == "isolated-supervisor-test" && c.BaseDir == os.Getenv("T3LITE_SUPERVISOR_TEST_BASE") {
					if err := os.WriteFile(filepath.Join(c.BaseDir, "userdata", "go-state.sqlite"), []byte("broken"), 0600); err != nil {
						os.Exit(3)
					}
					os.WriteFile(filepath.Join(c.BaseDir, "injected"), []byte("yes"), 0600)
				}
			}
			os.Exit(4)
		}
		if err := Worker(context.Background()); err != nil {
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
	for _, name := range []string{"next", "broken-trial"} {
		path := filepath.Join(base, name)
		stateOK(t, os.Link(executable, path))
		v, err := Inspect(path)
		stateOK(t, err)
		old := master.active.cmd.Process.Pid
		r := request{next: v, reply: make(chan Status, 1)}
		stateOK(t, master.upgrade(ctx, r))
		pending := <-r.reply
		got, err := Control(base, Version{})
		stateOK(t, err)
		if pending.Phase != "waiting-idle" || pending.UpdateID != got.UpdateID || got.WorkerPID == old || got.MasterPID != os.Getpid() {
			t.Fatalf("unexpected transition: %+v -> %+v", pending, got)
		}
		if name == "next" {
			active = v
			if got.Phase != "committed" {
				t.Fatalf("unexpected upgrade: %+v", got)
			}
		} else {
			if got.Phase != "rolled-back" {
				t.Fatalf("unexpected rollback: %+v", got)
			}
			if _, err := os.Stat(filepath.Join(base, "injected")); err != nil {
				t.Fatal("failure did not reach trial")
			}
		}
		if got.Version != active {
			t.Fatal("active version mismatch")
		}
		verify()
	}
}
