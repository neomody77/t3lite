package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"t3lite.local/server/internal/compat"
	"t3lite.local/server/internal/connview"
	"t3lite.local/server/internal/host"
)

func tailcatConnContext(ctx context.Context, conn net.Conn) context.Context {
	path := "unknown"
	if c, ok := conn.(*forwardedConn); ok {
		switch c.marker {
		case acceptDirect:
			path = "direct"
		case acceptPeerRelay:
			path = "peer_relay"
		}
	}
	return host.WithMasterAcceptPath(ctx, path)
}

func Worker(parent context.Context) (result error) {
	return worker(parent, "")
}

func worker(parent context.Context, runnerBin string) (result error) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	stream := json.NewDecoder(os.Stdin)
	var cfg preflight
	if err := stream.Decode(&cfg); err != nil {
		return err
	}
	if !filepath.IsAbs(cfg.BaseDir) || cfg.EnvironmentID == "" {
		return errors.New("missing inherited host identity")
	}
	for _, path := range []string{cfg.WebRoot, cfg.Cwd} {
		if path != "" {
			info, err := os.Stat(path)
			if err != nil || !info.IsDir() {
				return fmt.Errorf("invalid worker directory: %s", path)
			}
		}
	}
	if cfg.WebRoot != "" {
		if info, err := os.Stat(filepath.Join(cfg.WebRoot, "index.html")); err != nil || !info.Mode().IsRegular() {
			return errors.New("web index missing")
		}
	}
	for fd := 3; fd <= 5; fd++ {
		syscall.CloseOnExec(fd)
	}
	out := os.NewFile(3, "worker-replies")
	defer out.Close()
	lock := os.NewFile(4, "master-lock")
	defer lock.Close()
	expected, err := os.Stat(filepath.Join(cfg.BaseDir, "supervisor", "master.lock"))
	if err != nil {
		return err
	}
	if actual, err := lock.Stat(); err != nil || !os.SameFile(actual, expected) {
		return errors.New("invalid inherited master lock")
	}
	files := []*os.File{os.NewFile(5, "direct")}
	if cfg.Tailcat {
		syscall.CloseOnExec(6)
		files = append(files, os.NewFile(6, "tailcat"))
	}
	direct, tail, err := InheritListeners(files)
	for _, file := range files {
		file.Close()
	}
	if err != nil {
		return err
	}
	defer direct.Close()
	if tail != nil {
		defer tail.Close()
	}
	commands := receiveCommands(ctx, cancel, stream)
	reply := func(value string) error { _, err := fmt.Fprintln(out, value); return err }
	handshake := func(response, expected string) error {
		if err := reply(response); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case cmd := <-commands:
			if cmd != expected {
				return fmt.Errorf("expected %s", expected)
			}
			return nil
		}
	}
	// Protocol preflight does not open any live database or accept connections.
	// Bump for any migration or change to pre-commit writes in either SQLite
	// store. Equal epochs promise that preparation on an already initialized
	// store is restart-safe for both workers, even after a partial prepare.
	const storageEpoch = 1
	hello := "worker-v1"
	if cfg.ReportStorage {
		hello = fmt.Sprintf("%s%d", storagePrefix, storageEpoch)
	}
	if err = handshake(hello, "prepare"); err != nil {
		return err
	}
	addr := direct.Addr().(*net.TCPAddr)
	baseURL := cfg.PublicURL
	if baseURL == "" {
		baseURL = "http://" + addr.String()
	}
	directOrigin := ""
	if !addr.IP.IsUnspecified() {
		directOrigin = "http://" + addr.String()
	}
	streams := map[string]bool{}
	for method, info := range compat.RPCMethods() {
		streams[method] = info.Stream
	}
	app, err := host.New(ctx, host.Config{BaseDir: cfg.BaseDir, EnvironmentID: cfg.EnvironmentID, Label: cfg.Label, Cwd: cfg.Cwd, WebRoot: cfg.WebRoot, BaseURL: baseURL, GuestPublicURL: cfg.GuestURL, Port: addr.Port, DirectHTTPOrigin: directOrigin, RPCScopes: compat.RPCScopes(), RPCStreams: streams, RunnerBinary: runnerBin, BeforeActivate: func() error { return handshake("prepared", "committed") }})
	if err != nil {
		return err
	}
	var resume func()
	defer func() {
		if resume != nil {
			result = errors.Join(result, app.CloseForUpgrade())
		} else {
			result = errors.Join(result, app.Close())
		}
	}()
	stopView := connview.Start(cfg.BaseDir, connview.Worker)
	defer stopView()
	servers := []*http.Server{}
	failures := make(chan error, 2)
	serve := func(listener net.Listener, handler http.Handler) {
		srv := &http.Server{Handler: handler, ReadHeaderTimeout: 15 * time.Second}
		if listener == tail && os.Getenv("T3LITE_TRANSPORT_DEBUG") == "1" {
			srv.ConnContext = tailcatConnContext
		}
		servers = append(servers, srv)
		go func() { failures <- srv.Serve(listener) }()
	}
	serve(direct, app.Handler())
	if tail != nil {
		serve(tail, app.TailcatHandler())
	}
	defer func() {
		shutdown, stop := context.WithTimeout(context.Background(), 8*time.Second)
		defer stop()
		for _, server := range servers {
			if server.Shutdown(shutdown) != nil {
				server.Close()
			}
		}
	}()
	if err = reply("ready"); err != nil {
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-failures:
			return err
		case cmd, ok := <-commands:
			if !ok {
				return nil
			}
			switch cmd {
			case "drain":
				if resume != nil {
					return errors.New("already draining")
				}
				release, drainErr := app.TryDrain()
				if drainErr != nil {
					err = reply("busy")
				} else {
					resume = release
					err = reply("drained")
				}
			case "resume":
				if resume == nil {
					return errors.New("not draining")
				}
				resume()
				resume = nil
				err = reply("ready")
			default:
				return errors.New("unknown worker command")
			}
			if err != nil {
				return err
			}
		}
	}
}
