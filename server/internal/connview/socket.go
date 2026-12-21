package connview

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

const (
	Master     = "master"
	Worker     = "worker"
	Standalone = "standalone"
	timeout    = 2 * time.Second
)

type Process struct {
	Role        string       `json:"role"`
	PID         int          `json:"pid"`
	SampledAt   time.Time    `json:"sampledAt"`
	Connections []Connection `json:"connections"`
}

type Report struct {
	QueriedAt   time.Time `json:"queriedAt"`
	Processes   []Process `json:"processes"`
	Unavailable []string  `json:"unavailable"`
}

// Use a short path even when the host directory exceeds Darwin's sun_path.
func prefix(base string, create bool) (string, error) {
	abs, err := filepath.Abs(base)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	dir := fmt.Sprintf("/tmp/t3lite-%d", os.Geteuid())
	if create {
		if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return "", err
		}
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return "", err
	}
	if !info.IsDir() || info.Mode().Perm() != 0700 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return "", errors.New("expected private socket directory owned by current user")
	}
	hash := sha256.Sum256([]byte(real))
	return filepath.Join(dir, fmt.Sprintf("cv-%x-", hash[:16])), nil
}

// Start is best effort. Diagnostics must never prevent serving or reloading.
// Each listener owns a unique name, including while two workers overlap.
func Start(base, role string) func() {
	noop := func() {}
	p, err := prefix(base, true)
	if err != nil {
		return noop
	}
	var nonce [8]byte
	rand.Read(nonce[:])
	path := fmt.Sprintf("%s%s-%x.sock", p, role, nonce)
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return noop
	}
	if os.Chmod(path, 0600) != nil {
		l.Close()
		return noop
	}
	go func() {
		for {
			c, err := l.AcceptUnix()
			if err != nil {
				return
			}
			if sameUser(c) {
				c.SetWriteDeadline(time.Now().Add(timeout))
				_ = json.NewEncoder(c).Encode(Process{role, os.Getpid(), time.Now().UTC(), snapshot()})
			}
			c.Close()
		}
	}()
	return func() { _ = l.Close() }
}

func sameUser(c *net.UnixConn) bool {
	raw, err := c.SyscallConn()
	if err != nil {
		return false
	}
	ok := false
	err = raw.Control(func(fd uintptr) { ok = peerMatches(int(fd), uint32(os.Geteuid())) })
	return err == nil && ok
}

func readProcess(path string) (Process, error) {
	var proc Process
	info, err := os.Lstat(path)
	if err != nil {
		return proc, err
	}
	if info.Mode()&os.ModeSocket == 0 || info.Mode().Perm() != 0600 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return proc, errors.New("unexpected connection socket permissions")
	}
	c, err := net.DialTimeout("unix", path, timeout)
	if err != nil {
		return proc, err
	}
	defer c.Close()
	if !sameUser(c.(*net.UnixConn)) {
		return proc, errors.New("unexpected connection socket peer")
	}
	c.SetReadDeadline(time.Now().Add(timeout))
	err = json.NewDecoder(io.LimitReader(c, 16<<20)).Decode(&proc)
	return proc, err
}

// Query probes only the requested host. Unavailable layers include older
// binaries that predate this endpoint. Never treat them as zero connections.
func Query(base string) (Report, error) {
	r := Report{QueriedAt: time.Now().UTC(), Processes: []Process{}, Unavailable: []string{}}
	p, err := prefix(base, false)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return r, err
	}
	found := map[string]bool{}
	if err == nil {
		paths, _ := filepath.Glob(p + "*.sock")
		for _, path := range paths {
			proc, err := readProcess(path)
			if err != nil {
				continue
			}
			found[proc.Role] = true
			r.Processes = append(r.Processes, proc)
		}
	}
	if !found[Standalone] || found[Master] || found[Worker] {
		for _, role := range []string{Master, Worker} {
			if !found[role] {
				r.Unavailable = append(r.Unavailable, role)
			}
		}
		if len(r.Processes) == 0 {
			r.Unavailable = append(r.Unavailable, Standalone)
		}
	}
	return r, nil
}
