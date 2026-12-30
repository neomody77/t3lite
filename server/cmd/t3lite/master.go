package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"

	"t3lite.local/server/internal/connview"
	"t3lite.local/server/internal/supervisor"
	"t3lite.local/server/internal/tailcat"
)

func controlMaster(command, base, binary, checksum string) error {
	var next supervisor.Version
	if command == "reload" {
		version, err := supervisor.Inspect(binary)
		if err != nil {
			return err
		}
		if version.SHA256 != checksum {
			return errors.New("reload requires matching --sha256")
		}
		next = version
	} else if binary != "" || checksum != "" {
		return errors.New("status does not take a candidate")
	}
	status, err := supervisor.Control(base, next)
	if err != nil {
		return err
	}
	if err = json.NewEncoder(os.Stdout).Encode(status); err != nil {
		return err
	}
	if command == "reload" && status.Error != "" {
		return errors.New(status.Error)
	}
	return nil
}

func serveMaster(ctx context.Context, cfg supervisor.Config, owner *os.File, tcp *net.TCPListener, tailPort int, jsonMode bool) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	version, err := supervisor.Inspect(exe)
	if err != nil {
		return err
	}
	stopView := connview.Start(cfg.BaseDir, connview.Master)
	defer stopView()
	var tail net.Listener
	if cfg.Tailcat {
		access, err := tailcat.Start(ctx, tailcat.Config{BaseDir: cfg.BaseDir, ServicePort: tailPort})
		if err != nil {
			return err
		}
		defer access.Close()
		tail = access.Listener()
		tailPort = access.ServicePort()
	}
	listeners, err := supervisor.NewListeners(ctx, cfg.BaseDir, tcp, tail)
	if err != nil {
		return err
	}
	defer listeners.Close()
	return supervisor.Run(ctx, cfg, owner, listeners, version, func(status supervisor.Status) error {
		if jsonMode {
			out := map[string]any{"event": "listening", "environmentId": cfg.EnvironmentID, "url": "http://" + tcp.Addr().String(), "baseDir": cfg.BaseDir, "pid": os.Getpid(), "controlPid": status.ControlPID, "controlVersion": status.ControlVersion, "workerPid": status.WorkerPID, "workerSha256": status.Version.SHA256}
			if cfg.PublicURL != "" {
				out["publicUrl"] = cfg.PublicURL
			}
			if cfg.Tailcat {
				out["tailcatEnabled"], out["tailcatPort"] = true, tailPort
			}
			return json.NewEncoder(os.Stdout).Encode(out)
		}
		fmt.Printf("t3lite master %d worker %d listening on %s\n", status.MasterPID, status.WorkerPID, tcp.Addr())
		return nil
	})
}
