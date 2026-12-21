package host

import (
	"context"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/t3tools/t3-tailcat/internal/forward"
	"github.com/tailscale/tailcat"
	"tailscale.com/wgengine/filter"
)

type Server struct {
	server    *tailcat.Server
	forward   *forward.Listener
	closeOnce sync.Once
	closeErr  error
}

func Start(ctx context.Context, target string, port int, state *State) (*Server, error) {
	if err := ValidateTarget(target); err != nil {
		return nil, err
	}
	if port < 1 || port > 65535 {
		return nil, fmt.Errorf("invalid service port")
	}
	s := &tailcat.Server{Key: state.Key, PresharedKey: state.PresharedKey, Region: state.Region, Logf: func(string, ...any) {}, ServedTCPPorts: []filter.PortRange{}, ServedUDPPorts: []filter.PortRange{}}
	startCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	ln, err := s.Listen(startCtx, "tcp", fmt.Sprintf(":%d", port))
	if err != nil {
		s.Close()
		return nil, err
	}
	f := forward.New(ctx, ln, func(ctx context.Context) (net.Conn, error) {
		return (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext(ctx, "tcp", target)
	})
	return &Server{server: s, forward: f}, nil
}

func (s *Server) Address() string { return string(s.server.TailcatAddr()) }
func (s *Server) Close() error {
	s.closeOnce.Do(func() { s.forward.Close(); s.closeErr = s.server.Close() })
	return s.closeErr
}
