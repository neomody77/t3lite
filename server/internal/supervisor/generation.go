package supervisor

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"
)

const ControlFlag = "--internal-control-v1"

// The versioned controller drives the transition. Only the bootstrap owns
// worker pipes, listener descriptors and durable writes, so losing a controller
// cannot signal EOF to the serving worker or orphan a migration.
type feedback struct {
	Event                       string
	ActiveStorage, TrialStorage uint64
}

func RunControl() error {
	in := json.NewDecoder(os.Stdin)
	out := json.NewEncoder(os.Stdout)
	var lastCrash time.Time
	action := "control-v1"
	for {
		if err := out.Encode(action); err != nil {
			return err
		}
		var f feedback
		if err := in.Decode(&f); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		switch f.Event {
		case "boot":
			action = "boot"
		case "worker-exit":
			if time.Since(lastCrash) < 30*time.Second {
				action = "halt"
			} else {
				action = "boot"
			}
			lastCrash = time.Now()
		case "upgrade":
			action = "preflight"
		case "preflight", "retry":
			action = "drain"
		case "busy":
			action = "retry"
		case "drained":
			if f.ActiveStorage != 0 && f.ActiveStorage == f.TrialStorage {
				action = "begin-shared"
			} else {
				action = "begin-snapshot"
			}
		case "begun":
			action = "stop"
		case "stopped":
			if f.TrialStorage == 0 {
				action = "snapshot"
			} else {
				action = "prepare"
			}
		case "snapshot":
			action = "prepare"
		case "prepared":
			action = "commit"
		default:
			return fmt.Errorf("unknown bootstrap event %q", f.Event)
		}
	}
}

type generation struct {
	version Version
	*process
}

func startControl(v Version) (*generation, error) {
	if err := v.verify(); err != nil {
		return nil, err
	}
	child, err := startChild(v, ControlFlag, nil)
	if err != nil {
		return nil, err
	}
	g := &generation{v, child}
	hello, err := g.next(feedback{})
	if err != nil || hello != "control-v1" {
		g.close()
		if err == nil {
			err = errors.New("invalid control handshake")
		}
		return nil, fmt.Errorf("control preflight: %w", err)
	}
	return g, nil
}

func (g *generation) next(f feedback) (string, error) {
	deadline := time.Now().Add(5 * time.Second)
	if err := g.receive.SetReadDeadline(deadline); err != nil {
		return "", err
	}
	if f.Event != "" {
		if err := g.send.SetWriteDeadline(deadline); err != nil {
			return "", err
		}
		if err := json.NewEncoder(g.send).Encode(f); err != nil {
			return "", err
		}
	}
	line, err := g.reader.ReadSlice('\n')
	if err != nil {
		return "", err
	}
	var action string
	err = json.Unmarshal(line, &action)
	return action, err
}

func (g *generation) close() {
	if g == nil {
		return
	}
	g.stopWithin(2 * time.Second)
}
