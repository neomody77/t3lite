package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/t3tools/t3-tailcat/internal/host"
)

type request struct {
	Type        string `json:"type"`
	Target      string `json:"target"`
	StateDir    string `json:"stateDir"`
	ServicePort int    `json:"servicePort"`
}

func run(ctx context.Context, in io.Reader, out io.Writer) int {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	enc := json.NewEncoder(out)
	fail := func(code string) {
		enc.Encode(map[string]any{"type": "error", "code": code, "message": "Tailcat helper failed: " + code})
	}
	lines := make(chan []byte)
	scanErr := make(chan error, 1)
	go func() {
		scanner := bufio.NewScanner(in)
		scanner.Buffer(make([]byte, 4096), 65536)
		defer close(lines)
		for scanner.Scan() {
			line := append([]byte(nil), scanner.Bytes()...)
			select {
			case lines <- line:
			case <-ctx.Done():
				return
			}
		}
		scanErr <- scanner.Err()
	}()
	var first []byte
	select {
	case <-ctx.Done():
		return 0
	case first = <-lines:
	}
	var req request
	if json.Unmarshal(first, &req) != nil || req.Type != "serve" {
		fail("invalid_start")
		return 1
	}
	if req.ServicePort == 0 {
		req.ServicePort = 3773
	}
	if host.ValidateTarget(req.Target) != nil || req.ServicePort < 1 || req.ServicePort > 65535 {
		fail("invalid_target_or_port")
		return 1
	}
	state, err := host.LoadState(req.StateDir)
	if err != nil {
		fail("identity_unavailable")
		return 1
	}
	server, err := host.Start(ctx, req.Target, req.ServicePort, state)
	if err != nil {
		fail("start_failed")
		return 1
	}
	defer server.Close()
	if enc.Encode(map[string]any{"type": "ready", "address": server.Address(), "servicePort": req.ServicePort}) != nil {
		return 1
	}
	for {
		select {
		case <-ctx.Done():
			return 0
		case line, ok := <-lines:
			if !ok {
				if <-scanErr != nil {
					fail("invalid_input")
					return 1
				}
				return 0
			}
			var command request
			if json.Unmarshal(line, &command) != nil {
				fail("invalid_command")
				continue
			}
			switch command.Type {
			case "close":
				enc.Encode(map[string]any{"type": "closed"})
				return 0
			case "status":
				if enc.Encode(map[string]any{"type": "status", "state": "ready", "servicePort": req.ServicePort}) != nil {
					return 1
				}
			default:
				fail("invalid_command")
			}
		}
	}
}

func main() {
	log.SetOutput(io.Discard)
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	code := run(ctx, os.Stdin, os.Stdout)
	cancel()
	os.Exit(code)
}
