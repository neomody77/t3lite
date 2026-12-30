package supervisor

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

func lockFile(base, name string, exclusive bool) (*os.File, error) {
	root := filepath.Join(base, "supervisor")
	if err := os.MkdirAll(root, 0700); err != nil {
		return nil, err
	}
	if err := checkDirectory(root); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(root, name), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	op := syscall.LOCK_SH
	if exclusive {
		op = syscall.LOCK_EX
	}
	if err = syscall.Flock(int(f.Fd()), op|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("base directory busy (%s): %w", name, err)
	}
	return f, nil
}

// The standalone server and offline repair tools must not race a supervised writer.
func LockBase(base string) (*os.File, error)       { return lockFile(base, "master.lock", true) }
func LockAdmin(base string) (*os.File, error)      { return lockRecovered(base, "admin.lock", false) }
func LockStandalone(base string) (*os.File, error) { return lockRecovered(base, "master.lock", true) }

// A crashed trial may have left migrated databases that master will restore.
// Don't allow other commands to acknowledge writes that recovery would erase.
func lockRecovered(base, name string, exclusive bool) (*os.File, error) {
	lock, err := lockFile(base, name, exclusive)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(filepath.Join(base, "supervisor", "state.json"))
	if errors.Is(err, os.ErrNotExist) {
		return lock, nil
	}
	var record versionRecord
	if err == nil && json.Unmarshal(data, &record) == nil && record.Pending == nil && record.Snapshot == nil && record.Active.Path != "" {
		return lock, nil
	}
	lock.Close()
	return nil, errors.New("supervisor state requires recovery; start master before writing")
}

// Keep the socket below Darwin's Unix address limit even for long base paths.
func controlPath(base string) (string, error) {
	real, err := filepath.EvalSymlinks(base)
	if err != nil {
		return "", err
	}
	dir := fmt.Sprintf("/tmp/t3lite-%d", os.Getuid())
	if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return "", err
	}
	if !info.IsDir() || info.Mode().Perm() != 0700 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) {
		return "", errors.New("expected private control directory owned by current user")
	}
	return filepath.Join(dir, fmt.Sprintf("%x.sock", sha256.Sum256([]byte(real)))), nil
}

type Status struct {
	ControlPID     int     `json:"controlPid"`
	ControlVersion Version `json:"controlVersion"`
	MasterPID      int     `json:"masterPid"`
	WorkerPID      int     `json:"workerPid"`
	Version        Version `json:"active"`
	Phase          string  `json:"phase"`
	UpdateID       string  `json:"updateId,omitempty"`
	Error          string  `json:"error,omitempty"`
}
type reloadRequest struct {
	Next Version `json:"next"`
}

func Control(base string, next Version) (Status, error) {
	name, err := controlPath(base)
	if err != nil {
		return Status{}, err
	}
	conn, err := net.DialTimeout("unix", name, 3*time.Second)
	if err != nil {
		return Status{}, err
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(20 * time.Second))
	if err = json.NewEncoder(conn).Encode(reloadRequest{Next: next}); err != nil {
		return Status{}, err
	}
	var status Status
	err = json.NewDecoder(io.LimitReader(conn, 16384)).Decode(&status)
	return status, err
}

type request struct {
	next  Version
	reply chan Status
}
type controller struct {
	listener *net.UnixListener
	requests chan request
	closed   chan struct{}
	wg       sync.WaitGroup
	mu       sync.Mutex
	status   Status
}

func (c *controller) set(status Status) { c.mu.Lock(); c.status = status; c.mu.Unlock() }
func (c *controller) get() Status       { c.mu.Lock(); defer c.mu.Unlock(); return c.status }
func (c *controller) close()            { close(c.closed); c.listener.Close(); c.wg.Wait() }
func openControl(base string) (*controller, error) {
	name, err := controlPath(base)
	if err != nil {
		return nil, err
	}
	if fi, statErr := os.Lstat(name); statErr == nil {
		if fi.Mode()&os.ModeSocket == 0 || fi.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) {
			return nil, errors.New("unexpected control socket owner or type")
		}
		if err = os.Remove(name); err != nil {
			return nil, err
		}
	} else if !os.IsNotExist(statErr) {
		return nil, statErr
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: name, Net: "unix"})
	if err != nil {
		return nil, err
	}
	if err = os.Chmod(name, 0600); err != nil {
		listener.Close()
		return nil, err
	}
	c := &controller{listener: listener, requests: make(chan request), closed: make(chan struct{})}
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		for {
			conn, err := listener.AcceptUnix()
			if err != nil {
				return
			}
			c.handle(conn)
		}
	}()
	return c, nil
}
func (c *controller) handle(conn *net.UnixConn) {
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	var incoming reloadRequest
	if json.NewDecoder(io.LimitReader(conn, 8192)).Decode(&incoming) != nil {
		return
	}
	status := c.get()
	if incoming.Next != (Version{}) {
		r := request{next: incoming.Next, reply: make(chan Status, 1)}
		select {
		case c.requests <- r:
			select {
			case status = <-r.reply:
			case <-c.closed:
				return
			}
		default:
			status.Error = "master busy"
		}
	}
	conn.SetWriteDeadline(time.Now().Add(3 * time.Second))
	_ = json.NewEncoder(conn).Encode(status)
}
