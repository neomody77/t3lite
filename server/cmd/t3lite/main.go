package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"t3lite.local/server/internal/auth"
	"t3lite.local/server/internal/compat"
	"t3lite.local/server/internal/connview"
	"t3lite.local/server/internal/host"
	"t3lite.local/server/internal/mcpbridge"
	"t3lite.local/server/internal/migrate"
	"t3lite.local/server/internal/orchestration"
	"t3lite.local/server/internal/plugins"
	"t3lite.local/server/internal/store"
	"t3lite.local/server/internal/supervisor"
	"t3lite.local/server/internal/tailcat"
	"t3lite.local/server/internal/terminal"
	"t3lite.local/server/internal/turnrunner"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run() error {
	args := os.Args[1:]
	if len(args) == 1 && args[0] == supervisor.ControlFlag {
		return supervisor.RunControl()
	}
	if len(args) == 1 && args[0] == supervisor.WorkerFlag {
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer cancel()
		return supervisor.Worker(ctx)
	}
	if len(args) >= 1 && args[0] == terminal.InternalPTYRunnerFlag {
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer cancel()
		return terminal.RunPTYRunner(ctx, args[1:])
	}
	if len(args) >= 1 && args[0] == turnrunner.InternalTurnRunnerFlag {
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer cancel()
		return turnrunner.RunTurnRunner(ctx, args[1:])
	}
	if len(args) == 1 && args[0] == mcpbridge.InternalMCPFlag {
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer cancel()
		return mcpbridge.ServeStdio(ctx, os.Stdin, os.Stdout)
	}
	if len(args) >= 1 && args[0] == plugins.InternalMCPProxyFlag {
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer cancel()
		return plugins.RunMCPProxy(ctx, args[1:], os.Stdin, os.Stdout, os.Stderr)
	}
	command := "server"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		command = args[0]
		args = args[1:]
	}
	if command == "client-logs" {
		return runClientLogs(args)
	}
	if command == "task" {
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer cancel()
		return mcpbridge.RunTaskCLI(ctx, args, os.Stdout)
	}
	if command == "thread" {
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer cancel()
		return mcpbridge.RunThreadCLI(ctx, args, os.Stdout)
	}
	if command == "board" {
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer cancel()
		return mcpbridge.RunBoardCLI(ctx, args, os.Stdout)
	}
	if command == "panel" {
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer cancel()
		return mcpbridge.RunPanelCLI(ctx, args, os.Stdout)
	}
	action, subaction, target := "", "", ""
	if command == "auth" {
		if len(args) < 2 {
			return errors.New("usage: t3lite-go auth <pairing|session> <create|issue|list|revoke> [id] --base-dir <dir>")
		}
		action, subaction = args[0], args[1]
		args = args[2:]
		if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
			target = args[0]
			args = args[1:]
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	flags := flag.NewFlagSet("t3lite-go", flag.ContinueOnError)
	base := flags.String("base-dir", filepath.Join(home, ".local", "share", "t3lite-go", "host"), "isolated Go host data directory")
	bind := flags.String("host", "127.0.0.1", "TCP bind address")
	port := flags.Int("port", 0, "TCP port; 0 chooses an available port")
	label := flags.String("label", "t3lite", "environment or client label")
	cwd := flags.String("cwd", "", "workspace working directory")
	web := flags.String("web-root", "", "existing t3lite web build directory")
	guestURL := flags.String("guest-public-url", os.Getenv("T3CODE_GUEST_PUBLIC_URL"), "configured public guest-share URL")
	publicURL := flags.String("public-url", "", "explicit client-facing HTTP(S) origin for DPoP and browser cookies; defaults to the TCP listener URL")
	nodeDB := flags.String("from-node-db", "", "explicit offline Node statev2.sqlite copy to import or prove timeline origin")
	nodeSourceSHA := flags.String("node-source-sha256", "", "pinned SHA-256 of the original consistent Node migration backup")
	jsonMode := flags.Bool("json", false, "emit structured local output")
	repairThread := flags.String("thread-id", "", "specific imported thread for offline timeline ordinal repair")
	applyRepair := flags.Bool("apply", false, "apply an explicit offline repair; otherwise report only")
	ttl := flags.Duration("ttl", 5*time.Minute, "pairing or access lifetime")
	useTailcat := flags.Bool("tailcat", false, "serve the same handler directly over in-process Tailcat")
	tailcatPort := flags.Int("tailcat-port", tailcat.DefaultServicePort, "Tailcat service port")
	pairingFile := flags.String("tailcat-pairing-file", "", "write a fresh mobile pairing link to a new private file at Tailcat server startup")
	workerBinary := flags.String("worker-binary", "", "immutable worker executable path for reload")
	workerHash := flags.String("sha256", "", "expected SHA-256 of the reload executable")
	if err = flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	if *pairingFile != "" && ((command != "server" && command != "serve") || !*useTailcat || *ttl <= 0) {
		return errors.New("--tailcat-pairing-file requires server --tailcat and a positive --ttl")
	}
	if *publicURL != "" {
		*publicURL, err = auth.CanonicalOrigin(*publicURL)
		if err != nil {
			return errors.New("--public-url must be a pure HTTP(S) origin without userinfo, path, query or fragment")
		}
	}
	absolute, err := filepath.Abs(*base)
	if err != nil {
		return err
	}
	*base = absolute
	if command == "connections" {
		return showConnections(os.Stdout, absolute, *jsonMode)
	}
	if command == "reload" || command == "status" {
		return controlMaster(command, absolute, *workerBinary, *workerHash)
	}
	if *workerBinary != "" || *workerHash != "" {
		return errors.New("--worker-binary and --sha256 require reload")
	}
	var owner *os.File
	switch command {
	case "master":
		owner, err = supervisor.LockBase(absolute)
	case "server", "serve", "migrate":
		owner, err = supervisor.LockStandalone(absolute)
	case "auth":
		owner, err = supervisor.LockAdmin(absolute)
	case "repair-timeline-ordinals":
	default:
		return errors.New("expected server, master, reload, status, migrate, repair-timeline-ordinals or auth")
	}
	if err != nil {
		return err
	}
	if owner != nil {
		defer owner.Close()
	}
	if command == "repair-timeline-ordinals" {
		if *repairThread == "" {
			return errors.New("repair-timeline-ordinals requires --thread-id and an offline --base-dir; --apply commits the repair")
		}
		info, err := os.Stat(filepath.Join(*base, "userdata", "go-state.sqlite"))
		if err != nil || !info.Mode().IsRegular() {
			return errors.New("timeline repair requires an existing offline Go store")
		}
		owner, err = supervisor.LockStandalone(absolute)
		if err != nil {
			return err
		}
		defer owner.Close()
		destination, err := store.Open(*base)
		if err != nil {
			return err
		}
		defer destination.Close()
		var provenance *store.TimelineImportProvenance
		if *nodeDB != "" || *nodeSourceSHA != "" {
			provenance, err = migrate.ReadTimelineImportProvenance(context.Background(), *nodeDB, *nodeSourceSHA, *repairThread)
			if err != nil {
				return err
			}
		}
		report, err := destination.RepairTimelineOrdinals(context.Background(), *repairThread, *applyRepair, provenance)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(report)
	}
	if err = os.MkdirAll(filepath.Join(*base, "userdata"), 0700); err != nil {
		return err
	}
	environmentID, err := identity(filepath.Join(*base, "userdata", "environment-id"))
	if err != nil {
		return err
	}
	if command == "migrate" {
		if *nodeDB == "" {
			return errors.New("migrate requires --from-node-db pointing to an offline database copy")
		}
		destination, err := store.Open(*base)
		if err != nil {
			return err
		}
		defer destination.Close()
		report, err := migrate.Import(context.Background(), *nodeDB, destination)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(report)
	}
	if command == "auth" {
		baseURL := *publicURL
		if baseURL == "" {
			baseURL = "http://127.0.0.1:" + strconv.Itoa(*port)
		}
		service, err := auth.New(auth.Config{BaseDir: *base, EnvironmentID: environmentID, BaseURL: baseURL, Host: "127.0.0.1", Port: *port})
		if err != nil {
			return err
		}
		defer service.Close()
		var result any
		switch action + "." + subaction {
		case "pairing.create":
			result, err = service.CreatePairing(auth.PairingInput{Label: *label, TTL: *ttl})
		case "pairing.list":
			result, err = service.ListPairings()
		case "pairing.revoke":
			var revoked bool
			revoked, err = service.RevokePairing(target)
			result = map[string]any{"revoked": revoked}
		case "session.issue":
			result, err = service.Issue(auth.IssueInput{Label: *label, TTL: *ttl, Scopes: auth.StandardScopes()})
		case "session.list":
			result, err = service.List()
		case "session.revoke":
			var revoked bool
			revoked, err = service.Revoke(target)
			result = map[string]any{"revoked": revoked}
		default:
			return errors.New("unsupported auth command")
		}
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(result)
	}
	listener, err := net.Listen("tcp", net.JoinHostPort(*bind, strconv.Itoa(*port)))
	if err != nil {
		return err
	}
	defer listener.Close()
	actualPort := listener.Addr().(*net.TCPAddr).Port
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if command == "master" {
		cfg := supervisor.Config{BaseDir: absolute, EnvironmentID: environmentID, Label: *label, Cwd: *cwd, WebRoot: *web, PublicURL: *publicURL, GuestURL: *guestURL, Tailcat: *useTailcat}
		return serveMaster(ctx, cfg, owner, listener.(*net.TCPListener), *tailcatPort, *jsonMode)
	}
	streams := map[string]bool{}
	for method, info := range compat.RPCMethods() {
		streams[method] = info.Stream
	}
	baseURL := *publicURL
	if baseURL == "" {
		baseURL = "http://" + listener.Addr().String()
	}
	directHTTPOrigin := ""
	if address, ok := listener.Addr().(*net.TCPAddr); ok && !address.IP.IsUnspecified() {
		directHTTPOrigin = "http://" + listener.Addr().String()
	}
	app, err := host.New(ctx, host.Config{BaseDir: *base, EnvironmentID: environmentID, Label: *label, Cwd: *cwd, WebRoot: *web, GuestPublicURL: *guestURL, Port: actualPort, BaseURL: baseURL, DirectHTTPOrigin: directHTTPOrigin, RPCScopes: compat.RPCScopes(), RPCStreams: streams})
	if err != nil {
		return err
	}
	defer app.Close()
	stopView := connview.Start(*base, connview.Standalone)
	defer stopView()
	httpServer := &http.Server{Handler: app.Handler(), ReadHeaderTimeout: 15 * time.Second, IdleTimeout: 90 * time.Second}
	errorsCh := make(chan error, 2)
	go func() { errorsCh <- httpServer.Serve(listener) }()
	output := map[string]any{"event": "listening", "environmentId": environmentID, "url": "http://" + listener.Addr().String(), "baseDir": *base, "pid": os.Getpid()}
	if *publicURL != "" {
		output["publicUrl"] = *publicURL
	}
	var tailcatHTTP *http.Server
	if *useTailcat {
		access, err := tailcat.Start(ctx, tailcat.Config{BaseDir: *base, ServicePort: *tailcatPort})
		if err != nil {
			stop()
			_ = httpServer.Close()
			return err
		}
		defer access.Close()
		if *pairingFile != "" {
			input := auth.PairingInput{Label: *label, TTL: *ttl}
			if err := writeTailcatPairing(*pairingFile, app.Auth, input, environmentID, access.PairingLink); err != nil {
				stop()
				_ = httpServer.Close()
				return err
			}
		}
		tailcatHTTP = &http.Server{Handler: app.TailcatHandler(), ReadHeaderTimeout: 15 * time.Second, IdleTimeout: 90 * time.Second}
		tailcatHTTP.ConnContext = access.ConnContext
		go func() { errorsCh <- tailcatHTTP.Serve(access.Listener()) }()
		output["tailcatEnabled"] = true
		output["tailcatPort"] = access.ServicePort()
	}
	if *jsonMode {
		_ = json.NewEncoder(os.Stdout).Encode(output)
	} else {
		fmt.Printf("t3lite Go listening on %s\n", output["url"])
		if *publicURL != "" {
			fmt.Printf("Client-facing origin: %s\n", *publicURL)
		}
	}
	select {
	case <-ctx.Done():
	case err = <-errorsCh:
		if !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
			stop()
			_ = httpServer.Close()
			if tailcatHTTP != nil {
				_ = tailcatHTTP.Close()
			}
			return err
		}
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = httpServer.Shutdown(shutdown)
	if tailcatHTTP != nil {
		_ = tailcatHTTP.Shutdown(shutdown)
	}
	return nil
}
func identity(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err == nil {
		if id := strings.TrimSpace(string(b)); id != "" {
			return id, nil
		}
		return "", errors.New("empty environment identity")
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	id := orchestration.ID()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if errors.Is(err, os.ErrExist) {
		return identity(path)
	}
	if err != nil {
		return "", err
	}
	if _, err = f.WriteString(id + "\n"); err != nil {
		f.Close()
		return "", err
	}
	return id, f.Close()
}
