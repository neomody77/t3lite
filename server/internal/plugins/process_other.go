//go:build !unix

package plugins

import (
	"os/exec"
	"time"
)

func configureIsolatedProcess(_ *exec.Cmd) {}

func terminateIsolatedProcess(cmd *exec.Cmd, done <-chan struct{}) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = cmd.Process.Kill()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
	}
}
