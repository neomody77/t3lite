//go:build darwin || linux

package supervisor

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"testing"
	"time"

	tc "github.com/t3tools/t3-tailcat/host"
	"t3lite.local/server/internal/connview"
)

func loopbackListener(t *testing.T) *net.TCPListener {
	t.Helper()
	l, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l
}

func workerListeners(t *testing.T, l *Listeners) (net.Listener, net.Listener) {
	t.Helper()
	files, err := l.Files()
	if err != nil {
		t.Fatal(err)
	}
	direct, tail, err := InheritListeners(files)
	for _, f := range files {
		f.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		direct.Close()
		if tail != nil {
			tail.Close()
		}
	})
	return direct, tail
}

func listenerClient(t *testing.T, src net.Listener) *net.TCPConn {
	t.Helper()
	c, err := net.DialTimeout("tcp4", src.Addr().String(), 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	c.SetDeadline(time.Now().Add(5 * time.Second))
	return c.(*net.TCPConn)
}

func acceptWorker(t *testing.T, l net.Listener) net.Conn {
	t.Helper()
	timer := time.AfterFunc(5*time.Second, func() { l.Close() })
	defer timer.Stop()
	c, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	c.SetDeadline(time.Now().Add(5 * time.Second))
	return c
}

func TestListenersDirectSurvivesReplacement(t *testing.T) {
	tcp := loopbackListener(t)
	master, err := NewListeners(t.Context(), "", tcp, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	for range 2 {
		client := listenerClient(t, tcp)
		direct, tail := workerListeners(t, master)
		if tail != nil {
			t.Fatal("unexpected Tailcat listener")
		}
		conn := acceptWorker(t, direct)
		if conn.RemoteAddr().String() != client.LocalAddr().String() {
			t.Fatal("TCP peer changed")
		}
		direct.Close()
		conn.Close()
		client.Close()
	}
}

// Deliberately expose only the virtual listener interface.
type virtualListener struct{ net.Listener }

func TestListenersPrivateHandoff(t *testing.T) {
	tcp, src := loopbackListener(t), loopbackListener(t)
	master, err := NewListeners(t.Context(), t.TempDir(), tcp, virtualListener{src})
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	for generation := range 2 {
		clients := make(map[byte]*net.TCPConn)
		for i := byte(0); i < 8; i++ {
			c := listenerClient(t, src)
			clients[i] = c
			if _, err := c.Write([]byte{i}); err != nil {
				t.Fatal(err)
			}
		}
		direct, tail := workerListeners(t, master)
		if tail == nil || tail.Addr().Network() != "unix" {
			t.Fatal("missing private listener")
		}
		if name := tail.Addr().String(); name != "" && name != "@" {
			t.Fatalf("addressable listener %q", name)
		}
		var conns [8]net.Conn
		if generation == 0 {
			for i := range conns {
				conns[i] = acceptWorker(t, tail)
			}
		}
		for _, conn := range conns {
			if conn == nil {
				conn = acceptWorker(t, tail)
			}
			request := make([]byte, 1)
			_, err := io.ReadFull(conn, request)

			if err != nil || clients[request[0]] == nil {
				t.Fatalf("unexpected or repeated bytes %x: %v", request, err)
			}
			client := clients[request[0]]
			delete(clients, request[0])
			if err := client.CloseWrite(); err != nil {
				t.Fatal(err)
			}
			if _, err := conn.Read(make([]byte, 1)); err != io.EOF {
				t.Fatal(err)
			}
			if _, err := conn.Write([]byte("reply")); err != nil {
				t.Fatal(err)
			}
			conn.Close()
			reply, err := io.ReadAll(client)
			if err != nil || string(reply) != "reply" {
				t.Fatalf("response %q: %v", reply, err)
			}
			client.Close()
		}
		direct.Close()
		tail.Close()
	}
}

func TestListenersCancelActiveBridge(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	tcp, src := loopbackListener(t), loopbackListener(t)
	master, err := NewListeners(ctx, "", tcp, virtualListener{src})
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	_, tail := workerListeners(t, master)
	client := listenerClient(t, src)
	worker := acceptWorker(t, tail)
	cancel()
	for _, c := range []net.Conn{client, worker} {
		if _, err := c.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
			t.Fatalf("expected EOF on cancellation, got %v", err)
		}
	}
	if err := master.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := master.Files(); err == nil {
		t.Fatal("closed master returned files")
	}
}

func TestListenersRejectInvalidFiles(t *testing.T) {
	tcp := loopbackListener(t)
	f, err := tcp.File()
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, files := range [][]*os.File{nil, {nil}, {f, nil}, {f, f}, {f, f, f}} {
		if _, _, err := InheritListeners(files); err == nil {
			t.Fatal("invalid files accepted")
		}
	}
}

func TestListenersExtraFiles(t *testing.T) {
	if os.Getenv("TEST_LISTENER_WORKER") == "1" {
		files := []*os.File{os.NewFile(3, "direct"), os.NewFile(4, "tailcat")}
		direct, tail, err := InheritListeners(files)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			f.Close()
		}
		defer direct.Close()
		defer tail.Close()
		for range 8 {
			conn := acceptWorker(t, tail)
			if _, err := io.CopyN(conn, conn, 1); err != nil {
				t.Fatal(err)
			}
			conn.Close()
		}
		return
	}
	tcp, src := loopbackListener(t), loopbackListener(t)
	master, err := NewListeners(t.Context(), "", tcp, virtualListener{src})
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	for range 2 {
		var clients [8]*net.TCPConn
		for i := range clients {
			clients[i] = listenerClient(t, src)
			if _, err := clients[i].Write([]byte{byte(i)}); err != nil {
				t.Fatal(err)
			}
		}
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestListenersExtraFiles$")
		cmd.Env = append(os.Environ(), "TEST_LISTENER_WORKER=1")
		cmd.ExtraFiles, err = master.Files()
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		out, err := cmd.CombinedOutput()
		cancel()
		for _, f := range cmd.ExtraFiles {
			f.Close()
		}
		if err != nil {
			t.Fatalf("worker failed %v %s", err, out)
		}
		for i, c := range clients {
			data, err := io.ReadAll(c)
			if err != nil || len(data) != 1 || data[0] != byte(i) {
				t.Fatalf("client %d received %x, %v", i, data, err)
			}
			c.Close()
		}
	}
}

func TestListenersCancelUnclaimedHandoff(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	tcp, src := loopbackListener(t), loopbackListener(t)
	master, err := NewListeners(ctx, "", tcp, virtualListener{src})
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	_, tail := workerListeners(t, master)
	client := listenerClient(t, src)
	private := tail.(*tailcatListener)
	private.channel.SetReadDeadline(time.Now().Add(5 * time.Second))
	pending, err := private.receive()
	if err != nil {
		t.Fatal(err)
	}
	defer pending.Close()
	cancel()
	if _, err := client.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("pending client remained open: %v", err)
	}
}

type sampledListener struct {
	net.Listener
	sample tc.PeerSample
	valid  bool
	bound  chan net.Addr
}

func (l sampledListener) BindPeer(c net.Conn) func() (tc.PeerSample, bool) {
	l.bound <- c.RemoteAddr()
	return func() (tc.PeerSample, bool) { return l.sample, l.valid }
}

func TestListenersAcceptSnapshot(t *testing.T) {
	for _, tt := range []struct {
		name, debug string
		sample      tc.PeerSample
		valid       bool
		want        byte
	}{
		{"disabled", "", tc.PeerSample{Direct: true}, true, legacyMarker},
		{"direct", "1", tc.PeerSample{Direct: true, RelayAvailable: true}, true, acceptDirect},
		{"peer relay", "1", tc.PeerSample{PeerRelay: true}, true, acceptPeerRelay},
		{"ambiguous", "1", tc.PeerSample{Direct: true, PeerRelay: true}, true, acceptUnknown},
		{"relay only", "1", tc.PeerSample{RelayAvailable: true}, true, acceptUnknown},
		{"invalid", "1", tc.PeerSample{Direct: true}, false, acceptUnknown},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("T3LITE_TRANSPORT_DEBUG", tt.debug)
			src := loopbackListener(t)
			listener := sampledListener{src, tt.sample, tt.valid, make(chan net.Addr, 1)}
			master, err := NewListeners(t.Context(), "", loopbackListener(t), listener)
			if err != nil {
				t.Fatal(err)
			}
			defer master.Close()
			_, tail := workerListeners(t, master)
			client := listenerClient(t, src)
			if _, err := client.Write([]byte{acceptDirect}); err != nil {
				t.Fatal(err)
			}
			conn := acceptWorker(t, tail)
			defer conn.Close()
			got := legacyMarker
			if c, ok := conn.(*forwardedConn); ok {
				got = c.marker
			}
			if got != tt.want {
				t.Fatalf("marker %d want %d", got, tt.want)
			}
			select {
			case addr := <-listener.bound:
				if addr.String() != client.LocalAddr().String() {
					t.Fatal("unexpected peer binding")
				}
			default:
				t.Fatal("missing peer binding")
			}
			var data [1]byte
			if _, err := io.ReadFull(conn, data[:]); err != nil || data[0] != acceptDirect {
				t.Fatal("application stream changed", err)
			}
		})
	}
}

func TestBridgeLiveView(t *testing.T) {
	t.Setenv("T3LITE_TRANSPORT_DEBUG", "")
	base := t.TempDir()
	defer connview.Start(base, connview.Master)()
	src := loopbackListener(t)
	listener := sampledListener{src, tc.PeerSample{Direct: true, RelayAvailable: true}, true, make(chan net.Addr, 1)}
	master, err := NewListeners(t.Context(), "", loopbackListener(t), listener)
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	_, tail := workerListeners(t, master)
	client := listenerClient(t, src)
	worker := acceptWorker(t, tail)
	defer worker.Close()
	for _, transfer := range []struct {
		src, dst net.Conn
		data     string
	}{{client, worker, "abc"}, {worker, client, "de"}} {
		if _, err := io.WriteString(transfer.src, transfer.data); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, len(transfer.data))
		if _, err := io.ReadFull(transfer.dst, buf); err != nil || string(buf) != transfer.data {
			t.Fatal(err, string(buf))
		}
	}
	check := func(active bool) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for {
			report, err := connview.Query(base)
			if err != nil || len(report.Processes) != 1 {
				t.Fatal(report, err)
			}
			rows := report.Processes[0].Connections
			if !active && len(rows) == 0 {
				return
			}
			if active && len(rows) == 1 && rows[0].Transport == "tailcat_bridge" && rows[0].Path == "direct" && rows[0].ReadBytes == 3 && rows[0].WrittenBytes == 2 {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("active=%v rows=%+v", active, rows)
			}
			time.Sleep(time.Millisecond)
		}
	}
	check(true)
	worker.Close()
	check(false)
}
