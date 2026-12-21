package clientlogs

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

type command struct{ Action, Code string }
type Reply struct {
	Status  string   `json:"status"`
	Grants  []string `json:"grants,omitempty"`
	Reports []string `json:"reports,omitempty"`
	Code    string   `json:"code,omitempty"`
	Events  []Event  `json:"events,omitempty"`
}

func (h *Hub) local(q command) Reply {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.now()
	h.prune(now)
	switch q.Action {
	case "list":
		out := Reply{Status: "ok"}
		for c, g := range h.clients {
			if g.pending == "" && c.valid() {
				out.Grants = append(out.Grants, g.code)
			}
		}
		for id, r := range h.reports {
			if r.owner.valid() {
				out.Reports = append(out.Reports, id)
			}
		}
		return out
	case "pull":
		for c, g := range h.clients {
			if g.code == q.Code && g.pending == "" && c.valid() && g.wait.Err() == nil && c.ctx.Err() == nil && h.now().Before(g.expires) {
				g.pending = code()
				g.expires = now.Add(responseWindow)
				close(g.requested)
				return Reply{Status: "requested", Code: g.pending}
			}
		}
	case "show":
		if r, ok := h.reports[q.Code]; ok && r.owner.valid() && r.owner.ctx.Err() == nil && h.now().Before(r.expires) {
			return Reply{Status: "stored", Code: q.Code, Events: r.events}
		}
	}
	return Reply{Status: "unavailable"}
}

func prefix(base, environment string, create bool) (string, error) {
	real, err := filepath.Abs(base)
	if err != nil {
		return "", err
	}
	real, err = filepath.EvalSymlinks(real)
	if err != nil {
		return "", err
	}
	dir := fmt.Sprintf("/tmp/t3lite-%d", os.Geteuid())
	if create {
		if err = os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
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
	sum := sha256.Sum256([]byte(real + "\x00" + environment))
	return filepath.Join(dir, fmt.Sprintf("logs-%x-", sum[:16])), nil
}

func sameUser(c *net.UnixConn) bool {
	raw, err := c.SyscallConn()
	if err != nil {
		return false
	}
	ok := false
	return raw.Control(func(fd uintptr) { ok = peerMatches(int(fd), uint32(os.Geteuid())) }) == nil && ok
}

// Start is optional. A worker without a private endpoint must refuse uploads.
func Start(base, environment string) *Hub {
	p, err := prefix(base, environment, true)
	if err != nil {
		return nil
	}
	path := p + code() + ".sock"
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil
	}
	if os.Chmod(path, 0600) != nil {
		l.Close()
		return nil
	}
	h := newHub()

	var wg sync.WaitGroup
	h.stop = sync.OnceFunc(func() {
		close(h.done)
		l.Close()
		h.mu.Lock()
		h.clients = nil
		for _, r := range h.reports {
			r.timer.Stop()
		}
		h.reports = nil
		h.mu.Unlock()
		wg.Wait()
	})
	wg.Add(2)
	go func() {
		defer wg.Done()
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-h.done:
				return
			case <-tick.C:
				h.mu.Lock()
				h.prune(h.now())
				h.mu.Unlock()
			}
		}
	}()
	go func() {
		defer wg.Done()
		for {
			c, err := l.AcceptUnix()
			if err != nil {
				return
			}
			c.SetDeadline(time.Now().Add(time.Second))
			var q command
			if sameUser(c) && json.NewDecoder(io.LimitReader(c, 256)).Decode(&q) == nil {
				_ = json.NewEncoder(c).Encode(h.local(q))
			}
			c.Close()
		}
	}()
	return h
}
func (h *Hub) Close() {
	if h != nil {
		h.stop()
	}
}

func query(path string, q command) (Reply, error) {
	conn, err := net.DialTimeout("unix", path, time.Second)
	if err != nil {
		return Reply{}, err
	}
	defer conn.Close()
	if !sameUser(conn.(*net.UnixConn)) {
		return Reply{}, errors.New("unexpected server user")
	}
	conn.SetDeadline(time.Now().Add(2 * time.Second))
	if err = json.NewEncoder(conn).Encode(q); err != nil {
		return Reply{}, err
	}
	var r Reply
	err = json.NewDecoder(io.LimitReader(conn, 32768)).Decode(&r)
	return r, err
}

// During supervisor handover multiple workers may coexist. Each code belongs
// to a single worker. Never create a new environment identity from the CLI.
func Query(base, action, id string) (Reply, error) {
	env, err := os.ReadFile(filepath.Join(base, "userdata", "environment-id"))
	if err != nil {
		return Reply{}, err
	}
	p, err := prefix(base, strings.TrimSpace(string(env)), false)
	if err != nil {
		return Reply{}, err
	}
	paths, err := filepath.Glob(p + "*.sock")
	if err != nil {
		return Reply{}, err
	}
	var out Reply
	for _, path := range paths {
		r, err := query(path, command{action, id})
		if err != nil {
			continue
		}
		if action != "list" {
			if r.Status != "unavailable" {
				return r, nil
			}
			continue
		}
		out.Status = "ok"
		out.Grants = append(out.Grants, r.Grants...)
		out.Reports = append(out.Reports, r.Reports...)
	}
	if out.Status == "" {
		return Reply{}, errors.New("client diagnostics unavailable or code expired")
	}
	sort.Strings(out.Grants)
	sort.Strings(out.Reports)
	return out, nil
}
