//go:build darwin || linux

package supervisor

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"syscall"
	"time"

	tc "github.com/t3tools/t3-tailcat/host"
	"golang.org/x/sys/unix"
	"t3lite.local/server/internal/connview"
)

const maxTailcatConnections = 256

// Listeners owns the master's sockets across worker replacements.
type Listeners struct {
	tcp           *net.TCPListener
	tailcat       net.Listener
	send, receive *net.UnixConn
	cancel        context.CancelFunc
	wg            sync.WaitGroup
	closeOnce     sync.Once
	closeErr      error
}

// NewListeners takes ownership on success. The private channel has no filesystem
// address, so even another process running as the same user cannot dial it.
func NewListeners(ctx context.Context, base string, tcp *net.TCPListener, tailcat net.Listener) (*Listeners, error) {
	if tcp == nil {
		return nil, errors.New("missing TCP listener")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	l := &Listeners{tcp: tcp, tailcat: tailcat}
	if tailcat != nil {
		send, receive, err := socketPair()
		if err != nil {
			return nil, err
		}
		l.send = send
		l.receive, err = unixConn(receive)
		if err != nil {
			send.Close()
			return nil, err
		}
	}
	ctx, l.cancel = context.WithCancel(ctx)
	if tailcat != nil {
		l.wg.Go(func() { l.forward(ctx) })
	}
	context.AfterFunc(ctx, func() { l.Close() })
	return l, nil
}

// Files returns fresh ExtraFiles in wire order. The caller closes each copy.
func (l *Listeners) Files() ([]*os.File, error) {
	direct, err := l.tcp.File()
	if err != nil {
		return nil, err
	}
	if l.receive == nil {
		return []*os.File{direct}, nil
	}
	tail, err := l.receive.File()
	if err != nil {
		direct.Close()
		return nil, err
	}
	return []*os.File{direct, tail}, nil
}

func (l *Listeners) Close() error {
	l.closeOnce.Do(func() {
		l.cancel()
		l.closeErr = l.tcp.Close()
		if l.tailcat != nil {
			l.closeErr = errors.Join(l.closeErr, l.send.Close(), l.receive.Close(), l.tailcat.Close())
		}
		l.wg.Wait()
	})
	return l.closeErr
}

// InheritListeners duplicates the supplied files. The caller retains ownership.
func InheritListeners(files []*os.File) (direct, tailcat net.Listener, err error) {
	if len(files) < 1 || len(files) > 2 || files[0] == nil || (len(files) == 2 && files[1] == nil) {
		return nil, nil, errors.New("expected TCP and optional Tailcat files")
	}
	direct, err = net.FileListener(files[0])
	if err != nil {
		return nil, nil, err
	}
	if _, ok := direct.(*net.TCPListener); !ok {
		direct.Close()
		return nil, nil, errors.New("expected TCP listener")
	}
	if len(files) == 1 {
		return direct, nil, nil
	}
	channel, err := net.FileConn(files[1])
	if err != nil {
		direct.Close()
		return nil, nil, err
	}
	conn, ok := channel.(*net.UnixConn)
	if !ok || conn.RemoteAddr() == nil || conn.LocalAddr().Network() != "unix" {
		channel.Close()
		direct.Close()
		return nil, nil, errors.New("expected connected Unix stream")
	}
	return direct, &tailcatListener{conn}, nil
}

type tailcatListener struct{ channel *net.UnixConn }

func (l *tailcatListener) Addr() net.Addr { return l.channel.LocalAddr() }
func (l *tailcatListener) Close() error   { return l.channel.Close() }

func (l *tailcatListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.receive()
		if err != nil {
			return nil, err
		}
		if _, err = conn.Write([]byte{1}); err == nil {
			return conn, nil
		}
		// An unclaimed handoff may have expired while no worker was running.
		conn.Close()
	}
}

// Old workers ignore the marker. Keep the original one-byte framing and ACK.
const (
	legacyMarker    byte = 1
	acceptUnknown   byte = 2
	acceptDirect    byte = 3
	acceptPeerRelay byte = 4
)

type forwardedConn struct {
	*net.UnixConn
	marker byte
}

type peerProbe func() (tc.PeerSample, bool)

func bindPeer(listener net.Listener, client net.Conn) peerProbe {
	binder, ok := listener.(interface {
		BindPeer(net.Conn) func() (tc.PeerSample, bool)
	})
	if !ok {
		return nil
	}
	return binder.BindPeer(client)
}

func (probe peerProbe) marker() byte {
	if probe != nil {
		if p, valid := probe(); valid && p.Direct != p.PeerRelay {
			if p.Direct {
				return acceptDirect
			}
			return acceptPeerRelay
		}
	}
	return acceptUnknown
}

func (probe peerProbe) path() string {
	switch probe.marker() {
	case acceptDirect:
		return "direct"
	case acceptPeerRelay:
		return "peer_relay"
	default:
		return "unknown"
	}
}

func (l *tailcatListener) receive() (net.Conn, error) {
	// Each byte carries exactly one endpoint. Competing worker generations
	// consume from the same queue, so only one can take a connection.
	var marker [1]byte
	control := make([]byte, unix.CmsgSpace(4))
	_, n, _, _, err := l.channel.ReadMsgUnix(marker[:], control)
	if err != nil {
		return nil, err
	}
	messages, err := unix.ParseSocketControlMessage(control[:n])
	if err != nil || len(messages) != 1 {
		return nil, errors.New("missing Tailcat descriptor")
	}
	fds, err := unix.ParseUnixRights(&messages[0])
	if err != nil {
		return nil, err
	}
	if len(fds) != 1 {
		for _, fd := range fds {
			unix.Close(fd)
		}
		return nil, errors.New("expected one Tailcat descriptor")
	}
	conn, err := unixConn(fds[0])
	if err != nil {
		return nil, err
	}
	if marker[0] == legacyMarker {
		return conn, nil
	}
	return &forwardedConn{conn, marker[0]}, nil
}

func unixConn(fd int) (*net.UnixConn, error) {
	file := os.NewFile(uintptr(fd), "tailcat")
	defer file.Close()
	conn, err := net.FileConn(file)
	if err != nil {
		return nil, err
	}
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		conn.Close()
		return nil, errors.New("expected Unix socket")
	}
	return uc, nil
}

func socketPair() (*net.UnixConn, int, error) {
	// Darwin lacks SOCK_CLOEXEC. Keep concurrent worker execs from inheriting either end.
	syscall.ForkLock.RLock()
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err == nil {
		unix.CloseOnExec(fds[0])
		unix.CloseOnExec(fds[1])
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return nil, -1, err
	}
	conn, err := unixConn(fds[0])
	if err != nil {
		unix.Close(fds[1])
		return nil, -1, err
	}
	return conn, fds[1], nil
}

func (l *Listeners) forward(ctx context.Context) {
	debug := os.Getenv("T3LITE_TRANSPORT_DEBUG") == "1"
	slots := make(chan struct{}, maxTailcatConnections)
	for {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return
		}
		client, err := l.tailcat.Accept()
		if err != nil {
			return
		}
		// Bind before handoff so a later query cannot resolve a reused address.
		probe := bindPeer(l.tailcat, client)
		marker := legacyMarker
		if debug {
			marker = probe.marker()
		}
		worker, err := l.handoff(ctx, marker)
		if err != nil {
			client.Close()
			<-slots
			continue
		}
		l.wg.Go(func() {
			defer func() { <-slots }()
			bridge(ctx, client, worker, probe)
		})
	}
}

func (l *Listeners) handoff(ctx context.Context, marker byte) (*net.UnixConn, error) {
	conn, fd, err := socketPair()
	if err != nil {
		return nil, err
	}
	defer unix.Close(fd)
	if err = l.send.SetWriteDeadline(time.Now().Add(5 * time.Second)); err == nil {
		_, _, err = l.send.WriteMsgUnix([]byte{marker}, unix.UnixRights(fd), nil)
	}
	if err != nil {
		conn.Close()
		return nil, err
	}
	// Retain the sending copy until the worker has installed the descriptor.
	// Closing it earlier caused premature EOF on sequential Darwin handoffs.
	// The worker acknowledges on its own stream before any application bytes.
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	if _, err = io.ReadFull(conn, make([]byte, 1)); err != nil {
		conn.Close()
		return nil, err
	}
	conn.SetReadDeadline(time.Time{})
	return conn, nil
}

type bridgeClient struct {
	io.ReadWriter
	entry *connview.Entry
}

func (c bridgeClient) Read(b []byte) (int, error) {
	n, err := c.ReadWriter.Read(b)
	c.entry.AddRead(n)
	return n, err
}

func (c bridgeClient) Write(b []byte) (int, error) {
	n, err := c.ReadWriter.Write(b)
	c.entry.AddWritten(n)
	return n, err
}

func bridge(ctx context.Context, client net.Conn, worker *net.UnixConn, probe peerProbe) {
	tracked := bridgeClient{client, connview.Track("tailcat_bridge", probe.path)}
	defer tracked.entry.Close()
	closeBoth := sync.OnceFunc(func() { worker.Close(); client.Close() })
	stop := context.AfterFunc(ctx, closeBoth)
	defer stop()
	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := io.Copy(worker, tracked); err != nil || worker.CloseWrite() != nil {
			closeBoth()
		}
	}()
	io.Copy(tracked, worker)
	closeBoth()
	<-done
}
