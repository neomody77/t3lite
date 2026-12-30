//go:build darwin || linux

package supervisor

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Keep the outgoing process alive after worker has closed its HTTP servers and
// inherited listeners. The master waits for process exit before preparing the trial.
func TestHandoffGapOutgoingWorker(t *testing.T) {
	if len(os.Args) != 4 || os.Args[2] != "--" || os.Args[3] != WorkerFlag {
		t.Skip("worker subprocess only")
	}
	stateOK(t, worker(context.Background(), ""))
	gate, err := net.DialTimeout("tcp", os.Getenv("T3LITE_TEST_GAP_GATE"), 3*time.Second)
	stateOK(t, err)
	defer gate.Close()
	stateOK(t, gate.SetReadDeadline(time.Now().Add(8*time.Second)))
	var release [1]byte
	_, err = io.ReadFull(gate, release[:])
	stateOK(t, err)
}

func TestMasterQueuesRequestInHandoffGap(t *testing.T) {
	base := t.TempDir()
	t.Setenv("HOME", base)
	gate := loopbackListener(t)
	defer gate.Close()
	t.Setenv("T3LITE_TEST_GAP_GATE", gate.Addr().String())
	exe, err := os.Executable()
	stateOK(t, err)
	t.Setenv("T3LITE_TEST_GAP_EXE", exe)
	path := filepath.Join(base, "outgoing")
	stateOK(t, os.WriteFile(path, []byte("#!/bin/sh\nexec \"$T3LITE_TEST_GAP_EXE\" -test.run=^TestHandoffGapOutgoingWorker$ -- \"$@\"\n"), 0700))
	initial, err := Inspect(path)
	stateOK(t, err)
	next, err := Inspect(exe)
	stateOK(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	tcp := loopbackListener(t)
	listeners, err := NewListeners(ctx, base, tcp, nil)
	stateOK(t, err)
	defer listeners.Close()
	lock, err := LockBase(base)
	stateOK(t, err)
	defer lock.Close()
	state, err := OpenState(base, initial)
	stateOK(t, err)
	ctl, err := openControl(base)
	stateOK(t, err)
	defer ctl.close()
	cfg := Config{BaseDir: base, Cwd: base, Label: "isolated-supervisor-test", EnvironmentID: "d8b65c19-20db-43e3-bf93-dd9a176a20fd"}
	m := master{launcher: next, cfg: cfg, lock: lock, state: state, listeners: listeners, ctl: ctl}
	stateOK(t, m.boot(ctx))
	old := m.report("ready", "", nil)
	done := make(chan struct{})
	var upgradeErr error
	go func() {
		defer close(done)
		upgradeErr = m.upgrade(ctx, request{next: next, reply: make(chan Status, 1)})
	}()
	defer func() {
		cancel()
		<-done
		m.control.close()
		if m.active != nil {
			m.active.stop()
		}
	}()
	stateOK(t, gate.SetDeadline(time.Now().Add(15*time.Second)))
	outgoing, err := gate.Accept()
	stateOK(t, err)
	defer outgoing.Close()
	if status := ctl.get(); status.Phase != "draining" || status.WorkerPID != old.WorkerPID {
		t.Fatalf("unexpected gap status: %+v", status)
	}

	// Write the complete request before releasing the process. A raw socket
	// prevents connection reuse, redirects, or automatic transport retries.
	addr := tcp.Addr().String()
	conn, err := net.DialTimeout("tcp", addr, 3*time.Second)
	stateOK(t, err)
	defer conn.Close()
	stateOK(t, conn.SetDeadline(time.Now().Add(20*time.Second)))
	_, err = fmt.Fprintf(conn, "GET /.well-known/t3/environment HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n\r\n", addr)
	stateOK(t, err)
	_, err = outgoing.Write([]byte{1})
	stateOK(t, err)
	<-done
	stateOK(t, upgradeErr)
	if status := ctl.get(); status.Phase != "committed" || status.Version != next || status.WorkerPID == old.WorkerPID || status.WorkerPID == 0 {
		t.Fatalf("unexpected replacement: %+v", status)
	}
	reader := bufio.NewReader(conn)
	res, err := http.ReadResponse(reader, nil)
	stateOK(t, err)
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	stateOK(t, err)
	var descriptor struct {
		EnvironmentID string `json:"environmentId"`
	}
	stateOK(t, json.Unmarshal(body, &descriptor))
	if res.StatusCode != http.StatusOK || descriptor.EnvironmentID != cfg.EnvironmentID {
		t.Fatalf("unexpected response: %s, environment %q", res.Status, descriptor.EnvironmentID)
	}
	if b, err := reader.ReadByte(); err != io.EOF {
		t.Fatalf("expected EOF after one response, got byte %x, err %v", b, err)
	}
}
