package plugins

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultCallTimeout = 30 * time.Second
	maxRPCLineBytes    = 16 << 20
)

type rpcPending struct {
	ch chan rpcResponse
}

type rpcResponse struct {
	result any
	err    error
}

type tailBuffer struct {
	mu  sync.Mutex
	buf []byte
	max int
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.max <= 0 {
		return len(p), nil
	}
	if len(p) >= b.max {
		b.buf = append(b.buf[:0], p[len(p)-b.max:]...)
		return len(p), nil
	}
	b.buf = append(b.buf, p...)
	if len(b.buf) > b.max {
		drop := len(b.buf) - b.max
		b.buf = append(b.buf[:0], b.buf[drop:]...)
	}
	return len(p), nil
}

func (b *tailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.TrimSpace(string(b.buf))
}

type pluginProcess struct {
	pluginID string
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	stderr   *tailBuffer
	writeMu  sync.Mutex
	mu       sync.Mutex
	pending  map[int64]rpcPending
	nextID   atomic.Int64
	done     chan struct{}
	closed   bool
	lastErr  error
}

func resolveExecutable(command string) (string, error) {
	if strings.TrimSpace(command) == "" {
		return "", errors.New("empty command executable")
	}
	if filepath.IsAbs(command) {
		info, err := os.Stat(command)
		if err != nil {
			return "", fmt.Errorf("executable %q not found: %w", command, err)
		}
		if info.IsDir() || info.Mode()&0o111 == 0 {
			return "", fmt.Errorf("executable %q is not runnable", command)
		}
		return resolvePermanentPath(command), nil
	}
	if found, err := exec.LookPath(command); err == nil {
		return resolvePermanentPath(found), nil
	}
	if command == "node" {
		if candidate := findNodeBinary(); candidate != "" {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("executable %q not found in PATH", command)
}

func resolvePermanentPath(p string) string {
	// fnm creates ephemeral per-shell symlinks under fnm_multishells; resolve them so
	// spawned MCP servers keep working even after the shell exits.
	if strings.Contains(p, "fnm_multishells") {
		if resolved, err := filepath.EvalSymlinks(p); err == nil {
			return resolved
		}
	}
	return p
}

func findNodeBinary() string {
	home, _ := os.UserHomeDir()
	candidates := []string{}
	if home != "" {
		candidates = append(candidates,
			filepath.Join(home, ".local/share/fnm/aliases/default/bin/node"),
			filepath.Join(home, ".nvm/current/bin/node"),
		)
		if matches, err := filepath.Glob(filepath.Join(home, ".local/share/fnm/node-versions/*/installation/bin/node")); err == nil && len(matches) > 0 {
			sort.Sort(sort.Reverse(sort.StringSlice(matches)))
			candidates = append(candidates, matches...)
		}
	}
	candidates = append(candidates, "/opt/homebrew/bin/node", "/usr/local/bin/node")
	for _, candidate := range candidates {
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			if resolved, err := filepath.EvalSymlinks(candidate); err == nil {
				return resolved
			}
			return candidate
		}
	}
	return ""
}

func resolveCommand(pluginDir string, spec []string) (string, []string, error) {
	if len(spec) == 0 {
		return "", nil, errors.New("command must not be empty")
	}
	exe, err := resolveExecutable(spec[0])
	if err != nil {
		return "", nil, err
	}
	args := make([]string, 0, len(spec)-1)
	for _, raw := range spec[1:] {
		if raw != "" && !filepath.IsAbs(raw) && !strings.HasPrefix(raw, "-") {
			if resolved, ok := safeContainedFile(pluginDir, raw); ok {
				args = append(args, resolved)
				continue
			}
		}
		args = append(args, raw)
	}
	return exe, args, nil
}

func startPluginProcess(pluginID, pluginDir, baseDir, contextFile, hostEndpoint, hostToken string, spec []string, onExit func(*pluginProcess)) (*pluginProcess, error) {
	exe, args, err := resolveCommand(pluginDir, spec)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(exe, args...)
	cmd.Dir = pluginDir
	configureIsolatedProcess(cmd)
	env := append([]string{}, os.Environ()...)
	env = append(env,
		"T3LITE_PLUGIN_ID="+pluginID,
		"T3LITE_PLUGIN_DIR="+pluginDir,
		"T3LITE_BASE_DIR="+baseDir,
		"T3LITE_PLUGIN_CONTEXT_FILE="+contextFile,
	)
	if hostEndpoint != "" && hostToken != "" {
		env = append(env,
			"T3LITE_HOST_ENDPOINT="+hostEndpoint,
			"T3LITE_HOST_TOKEN="+hostToken,
		)
	}
	cmd.Env = env
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	stderr := &tailBuffer{max: 4096}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, err
	}
	p := &pluginProcess{
		pluginID: pluginID,
		cmd:      cmd,
		stdin:    stdin,
		stderr:   stderr,
		pending:  map[int64]rpcPending{},
		done:     make(chan struct{}),
	}
	go p.readLoop(stdout, onExit)
	return p, nil
}

func (p *pluginProcess) readLoop(stdout io.ReadCloser, onExit func(*pluginProcess)) {
	defer close(p.done)
	defer stdout.Close()
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, 64<<10), maxRPCLineBytes)
	var readErr error
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var msg struct {
			ID     json.RawMessage `json:"id"`
			Result any             `json:"result"`
			Error  *struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			continue
		}
		var id int64
		if len(msg.ID) == 0 || json.Unmarshal(msg.ID, &id) != nil {
			continue
		}
		p.mu.Lock()
		waiter, ok := p.pending[id]
		if ok {
			delete(p.pending, id)
		}
		p.mu.Unlock()
		if !ok {
			continue
		}
		if msg.Error != nil {
			errMsg := strings.TrimSpace(msg.Error.Message)
			if errMsg == "" {
				errMsg = fmt.Sprintf("plugin RPC error (%d)", msg.Error.Code)
			}
			waiter.ch <- rpcResponse{err: pluginError(p.pluginID, errMsg)}
		} else {
			waiter.ch <- rpcResponse{result: msg.Result}
		}
	}
	if err := scanner.Err(); err != nil {
		readErr = err
	}
	waitErr := p.cmd.Wait()
	if readErr == nil {
		readErr = waitErr
	}
	if readErr == nil {
		readErr = errors.New("plugin process exited")
	}
	if p.stderr != nil {
		if tail := truncateString(p.stderr.String(), 512); tail != "" {
			readErr = fmt.Errorf("%s: %s", readErr.Error(), tail)
		}
	}
	p.mu.Lock()
	p.closed = true
	p.lastErr = readErr
	pending := p.pending
	p.pending = map[int64]rpcPending{}
	p.mu.Unlock()
	for _, waiter := range pending {
		waiter.ch <- rpcResponse{err: pluginError(p.pluginID, readErr.Error())}
	}
	if onExit != nil {
		onExit(p)
	}
}

func (p *pluginProcess) exitErrorText() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.lastErr == nil {
		return "plugin process exited"
	}
	return p.lastErr.Error()
}

func (p *pluginProcess) isAlive() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return !p.closed
}

func (p *pluginProcess) call(ctx context.Context, method string, params any) (any, error) {
	id := p.nextID.Add(1)
	waiter := rpcPending{ch: make(chan rpcResponse, 1)}
	p.mu.Lock()
	if p.closed {
		err := p.lastErr
		p.mu.Unlock()
		if err == nil {
			err = errors.New("plugin process is closed")
		}
		return nil, pluginError(p.pluginID, err.Error())
	}
	p.pending[id] = waiter
	p.mu.Unlock()

	cleanup := func() {
		p.mu.Lock()
		delete(p.pending, id)
		p.mu.Unlock()
	}
	req := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
	}
	if params != nil {
		req["params"] = params
	}
	data, err := json.Marshal(req)
	if err != nil {
		cleanup()
		return nil, err
	}
	data = append(data, '\n')

	p.writeMu.Lock()
	_, err = p.stdin.Write(data)
	p.writeMu.Unlock()
	if err != nil {
		cleanup()
		return nil, pluginError(p.pluginID, "failed to write to plugin process: "+err.Error())
	}

	callCtx, cancel := context.WithTimeout(ctx, defaultCallTimeout)
	defer cancel()
	select {
	case resp := <-waiter.ch:
		return resp.result, resp.err
	case <-callCtx.Done():
		cleanup()
		if errors.Is(callCtx.Err(), context.DeadlineExceeded) {
			return nil, pluginError(p.pluginID, fmt.Sprintf("plugin call %q timed out", method))
		}
		return nil, callCtx.Err()
	}
}

func (p *pluginProcess) close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.mu.Unlock()
	_ = p.stdin.Close()
	select {
	case <-p.done:
		return
	case <-time.After(500 * time.Millisecond):
	}
	terminateIsolatedProcess(p.cmd, p.done)
}
