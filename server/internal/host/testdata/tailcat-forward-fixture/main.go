// Offline fixture for mobile's real byte-splicing forwarder. The transport dial
// uses an owned local TCP server instead of contacting a Tailcat peer or DERP.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/signal"
	"syscall"

	"github.com/t3tools/t3-tailcat/internal/forward"
)

func main() {
	if len(os.Args) != 2 {
		panic("one owned loopback upstream required")
	}
	u, err := url.Parse(os.Args[1])
	if err != nil || u.Scheme != "http" || net.ParseIP(u.Hostname()) == nil || !net.ParseIP(u.Hostname()).IsLoopback() {
		panic("owned HTTP loopback upstream required")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		panic("offline forward listener failed")
	}
	f := forward.New(ctx, listener, func(ctx context.Context) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", u.Host)
	})
	defer f.Close()
	if err = json.NewEncoder(os.Stdout).Encode(map[string]any{"url": "http://" + listener.Addr().String(), "pid": os.Getpid()}); err != nil {
		panic(fmt.Errorf("offline forward startup failed"))
	}
	<-ctx.Done()
}
