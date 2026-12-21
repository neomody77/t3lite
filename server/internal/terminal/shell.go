package terminal

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// A service manager may omit SHELL or supply its own /bin/sh. Query the
// effective account by UID rather than trusting USER or a terminal payload.
func accountShell() string {
	uid := strconv.Itoa(os.Geteuid())
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.CommandContext(ctx, "/usr/bin/dscacheutil", "-q", "user", "-a", "uid", uid)
	case "linux":
		cmd = exec.CommandContext(ctx, "/usr/bin/getent", "passwd", uid)
	default:
		return ""
	}
	cmd.Env = []string{"LC_ALL=C", "PATH=/usr/bin:/bin"}
	data, err := cmd.Output()
	if err != nil {
		return ""
	}
	return parseAccountShell(runtime.GOOS, uid, string(data))
}

func parseAccountShell(platform, uid, output string) string {
	for line := range strings.SplitSeq(output, "\n") {
		switch platform {
		case "darwin":
			if shell, ok := strings.CutPrefix(line, "shell:"); ok {
				return strings.TrimSpace(shell)
			}
		case "linux":
			if fields := strings.Split(line, ":"); len(fields) == 7 && fields[2] == uid {
				return fields[6]
			}
		}
	}
	return ""
}

func defaultShell(lookup func() string) string {
	if override := os.Getenv("T3CODE_TERMINAL_SHELL"); override != "" {
		return override
	}
	for _, path := range []string{lookup(), os.Getenv("SHELL"), "/bin/zsh", "/bin/bash"} {
		if filepath.IsAbs(path) {
			if _, err := exec.LookPath(path); err == nil {
				return path
			}
		}
	}
	return "/bin/sh"
}
