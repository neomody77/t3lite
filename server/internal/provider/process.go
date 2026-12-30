package provider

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
	"syscall"
	"time"
	"unicode"
)

type instanceConfig struct {
	driver, binary, home string
	args, env            []string
	enabled              bool
	raw                  map[string]any
}

func expandHome(v string) string {
	if v == "~" || strings.HasPrefix(v, "~/") {
		home, _ := os.UserHomeDir()
		if v == "~" {
			return home
		}
		return filepath.Join(home, strings.TrimPrefix(v, "~/"))
	}
	return v
}
func (m *Manager) resolve(id string, instance map[string]any) (instanceConfig, error) {
	driver := str(instance["driver"])
	if driver == "" {
		driver = id
	}
	raw := cloneMap(obj(instance["config"]))
	enabled := true
	if v, ok := instance["enabled"].(bool); ok {
		enabled = v
	}
	if v, ok := raw["enabled"].(bool); ok && !v {
		enabled = false
	}
	binary := str(raw["binaryPath"])
	if binary == "" {
		switch driver {
		case "codex":
			binary = "codex"
		case "antigravity":
			binary = antigravityDefaultBinary(m.config.BaseDir)
		case "pi":
			binary = "pi"
		case "grok":
			binary = "grok"
		case "kiro":
			binary = "kiro-cli"
		case "fx":
			binary = "fx"
		case "acpRegistry":
			binary = str(raw["commandPath"])
		case "opencode":
			binary = "opencode"
		case "muse":
			binary = "muse"
		case "cursor":
			binary = cursorDefaultBinary()
		default:
			binary = "claude"
		}
	}
	if strings.ContainsAny(binary, "/\\") || strings.HasPrefix(binary, "~") {
		binary = m.path(binary)
	}
	var args []string
	switch v := raw["launchArgs"].(type) {
	case string:
		var err error
		args, err = splitArgs(v)
		if err != nil {
			return instanceConfig{}, err
		}
	case []any:
		for _, arg := range v {
			s, ok := arg.(string)
			if !ok {
				return instanceConfig{}, errors.New("launchArgs must contain only strings")
			}
			args = append(args, s)
		}
	case []string:
		args = append(args, v...)
	case nil:
	default:
		return instanceConfig{}, errors.New("launchArgs must be a string or string array")
	}
	env := map[string]string{}
	for _, entry := range os.Environ() {
		k, v, _ := strings.Cut(entry, "=")
		if !ambientSecret(k) {
			env[k] = v
		}
	}
	// An adapter process must not inherit the session identity of the agent hosting it.
	for _, k := range []string{"CLAUDECODE", "CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_HOST_SESSION_ID", "CLAUDE_CODE_CHILD_SESSION", "CLAUDE_CODE_SESSION_ATTENDED", "CLAUDE_CODE_MESSAGING_SOCKET", "CLAUDE_CODE_MESSAGING_TOKEN", "CLAUDE_CODE_EXECPATH", "CLAUDE_CODE_DESKTOP_APP_VERSION", "CLAUDE_EFFORT", "CLAUDE_PID", "CLAUDE_AGENT_SDK_VERSION", "ELECTRON_RUN_AS_NODE"} {
		delete(env, k)
	}
	if driver == "claudeAgent" {
		env["CLAUDE_CODE_ENTRYPOINT"] = "t3-code"
	}
	if driver == "grok" && env["GROK_OAUTH2_REFERRER"] == "" {
		env["GROK_OAUTH2_REFERRER"] = "t3code"
	}
	if driver == "muse" {
		delete(env, "META_API_KEY")
		if env["MUSE_NO_AUTO_UPDATE"] == "" {
			env["MUSE_NO_AUTO_UPDATE"] = "1"
		}
	}
	apply := func(k string, v any) error {
		s, ok := v.(string)
		if !ok {
			return fmt.Errorf("provider environment %s contains an unresolved secret or non-string value", k)
		}
		if k == "" || strings.ContainsAny(k, "=\x00") || strings.ContainsRune(s, 0) {
			return errors.New("invalid provider environment")
		}
		env[k] = s
		return nil
	}
	switch entries := instance["environment"].(type) {
	case []any:
		for _, v := range entries {
			entry := obj(v)
			if entry["secret"] != nil || entry["valueRedacted"] == true {
				return instanceConfig{}, fmt.Errorf("provider environment %s needs secret resolution", str(entry["name"]))
			}
			if err := apply(str(entry["name"]), entry["value"]); err != nil {
				return instanceConfig{}, err
			}
		}
	case map[string]any:
		for k, v := range entries {
			if err := apply(k, v); err != nil {
				return instanceConfig{}, err
			}
		}
	case nil:
	default:
		return instanceConfig{}, errors.New("invalid provider environment shape")
	}
	home := str(raw["homePath"])
	if home != "" {
		home = m.path(home)
		switch driver {
		case "codex":
			env["CODEX_HOME"] = home
		case "antigravity":
			env["GEMINI_HOME"] = home
		case "pi":
			env["PI_CODING_AGENT_DIR"] = home
		case "grok":
			env["GROK_HOME"] = home
		case "kiro":
			env["KIRO_HOME"] = home
		case "fx":
			env["FX_HOME"] = home
		case "opencode":
			env["OPENCODE_CONFIG_DIR"] = home
		case "muse":
			env["MUSE_HOME"] = home
		case "cursor":
			env["CURSOR_CONFIG_DIR"] = home
		default:
			env["CLAUDE_CONFIG_DIR"] = home
		}
	}
	if driver == "codex" {
		if override := strings.TrimSpace(env["T3CODE_CODEX_LAUNCH_ARGS"]); override != "" {
			var err error
			args, err = splitArgs(override)
			if err != nil {
				return instanceConfig{}, err
			}
		}
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	environ := make([]string, 0, len(keys))
	for _, k := range keys {
		environ = append(environ, k+"="+env[k])
	}
	return instanceConfig{driver: driver, binary: binary, home: home, args: args, env: environ, enabled: enabled, raw: raw}, nil
}
func mergeEnv(base []string, extra map[string]string) []string {
	merged := make(map[string]string, len(base)+len(extra))
	for _, entry := range base {
		k, v, ok := strings.Cut(entry, "=")
		if ok && k != "" {
			merged[k] = v
		}
	}
	for k, v := range extra {
		if k == "" || strings.ContainsAny(k, "=\x00") || strings.ContainsRune(v, 0) {
			continue
		}
		merged[k] = v
	}
	keys := make([]string, 0, len(merged))
	for k := range merged {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+merged[k])
	}
	return out
}

func ambientSecret(k string) bool {
	for _, prefix := range []string{"ANTHROPIC_", "OPENAI_", "AZURE_OPENAI_", "CODEX_API_", "CLAUDE_CODE_OAUTH_TOKEN", "DEEPSEEK_API_", "QWEN_API_", "GEMINI_API_", "GOOGLE_API_KEY", "AWS_ACCESS_KEY", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_BEARER_TOKEN", "XAI_API_KEY", "KIRO_API_KEY", "CURSOR_API_KEY", "META_API_KEY"} {
		if strings.HasPrefix(k, prefix) {
			return true
		}
	}
	return false
}

// Parse argv without invoking a shell or expanding $, backticks or substitutions.
func splitArgs(s string) ([]string, error) {
	var out []string
	var word strings.Builder
	quote := rune(0)
	escaped, started := false, false
	for _, r := range s {
		if escaped {
			word.WriteRune(r)
			escaped = false
			started = true
			continue
		}
		if r == '\\' && quote != '\'' {
			escaped = true
			started = true
			continue
		}
		if quote != 0 {
			if r == quote {
				quote = 0
			} else {
				word.WriteRune(r)
			}
			started = true
			continue
		}
		if r == '\'' || r == '"' {
			quote = r
			started = true
			continue
		}
		if unicode.IsSpace(r) {
			if started {
				out = append(out, word.String())
				word.Reset()
				started = false
			}
			continue
		}
		word.WriteRune(r)
		started = true
	}
	if escaped || quote != 0 {
		return nil, errors.New("unterminated quote or escape in launchArgs")
	}
	if started {
		out = append(out, word.String())
	}
	return out, nil
}

type processFrame struct {
	data map[string]any
	err  error
}
type cliProcess struct {
	cmd              *exec.Cmd
	stdin            io.WriteCloser
	stdout, stderr   *os.File
	frames           chan processFrame
	done             chan struct{}
	stopped          chan struct{}
	stopOnce         sync.Once
	cancelOnce       sync.Once
	interruptMu      sync.Mutex
	interruptMessage any
	writeMu          sync.Mutex
	errMu            sync.Mutex
	tail             []byte
	waitErr          error
	stderrDone       chan struct{}
}

func startProcess(ctx context.Context, cfg instanceConfig, cwd string, args []string) (*cliProcess, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cmd := exec.Command(cfg.binary, args...)
	cmd.Dir = cwd
	cmd.Env = cfg.env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, stdoutW, err := os.Pipe()
	if err != nil {
		stdin.Close()
		return nil, err
	}
	stderr, stderrW, err := os.Pipe()
	if err != nil {
		stdin.Close()
		stdout.Close()
		stdoutW.Close()
		return nil, err
	}
	cmd.Stdout = stdoutW
	cmd.Stderr = stderrW
	if err = cmd.Start(); err != nil {
		stdin.Close()
		stdout.Close()
		stdoutW.Close()
		stderr.Close()
		stderrW.Close()
		return nil, err
	}
	stdoutW.Close()
	stderrW.Close()
	p := &cliProcess{cmd: cmd, stdin: stdin, stdout: stdout, stderr: stderr, frames: make(chan processFrame, 64), done: make(chan struct{}), stopped: make(chan struct{}), stderrDone: make(chan struct{})}
	go func() {
		defer close(p.stderrDone)
		buf := make([]byte, 8192)
		for {
			n, err := stderr.Read(buf)
			if n > 0 {
				p.errMu.Lock()
				p.tail = append(p.tail, buf[:n]...)
				if len(p.tail) > 16384 {
					p.tail = append([]byte(nil), p.tail[len(p.tail)-16384:]...)
				}
				p.errMu.Unlock()
			}
			if err != nil {
				return
			}
		}
	}()
	go func() {
		defer close(p.frames)
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 65536), 16<<20)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" {
				continue
			}
			var data map[string]any
			err := json.Unmarshal([]byte(line), &data)
			if err == nil && data == nil {
				err = errors.New("expected a JSON object")
			}
			frame := processFrame{data: data, err: err}
			select {
			case p.frames <- frame:
			case <-p.stopped:
				return
			}
			if err != nil {
				return
			}
		}
		if err := scanner.Err(); err != nil {
			select {
			case p.frames <- processFrame{err: err}:
			case <-p.stopped:
			}
		}
	}()
	go func() {
		err := cmd.Wait()
		p.errMu.Lock()
		p.waitErr = err
		p.errMu.Unlock()
		close(p.done)
		// Descendants can retain stdout after their parent exits; bound that drain.
		timer := time.NewTimer(time.Second)
		defer timer.Stop()
		select {
		case <-timer.C:
			_ = stdout.Close()
		case <-p.stopped:
		}
	}()
	go func() {
		select {
		case <-ctx.Done():
			p.cancelProcess()
		case <-p.stopped:
		}
	}()
	return p, nil
}
func (p *cliProcess) write(v any) error {
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	return json.NewEncoder(p.stdin).Encode(v)
}
func (p *cliProcess) stop() {
	p.stopOnce.Do(func() {
		close(p.stopped)
		_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
		_ = p.stdin.Close()
		_ = p.stdout.Close()
		_ = p.stderr.Close()
	})
}
func (p *cliProcess) setInterrupt(v any) {
	p.interruptMu.Lock()
	p.interruptMessage = v
	p.interruptMu.Unlock()
}
func (p *cliProcess) cancelProcess() {
	p.cancelOnce.Do(func() {
		p.interruptMu.Lock()
		message := p.interruptMessage
		p.interruptMu.Unlock()
		if message != nil {
			written := make(chan struct{})
			go func() { _ = p.write(message); close(written) }()
			timer := time.NewTimer(100 * time.Millisecond)
			select {
			case <-written:
			case <-timer.C:
			}
			timer.Stop()
			timer = time.NewTimer(100 * time.Millisecond)
			select {
			case <-p.done:
			case <-timer.C:
			}
			timer.Stop()
		}
		p.stop()
	})
}
func (p *cliProcess) close() { p.stop(); <-p.done; <-p.stderrDone }
func (p *cliProcess) exitError(ctx context.Context) error {
	timer := time.NewTimer(100 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-p.done:
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return errors.New("provider closed its output before a terminal result")
	}
	p.errMu.Lock()
	defer p.errMu.Unlock()
	if p.waitErr != nil {
		return fmt.Errorf("provider process exited: %w: %s", p.waitErr, strings.TrimSpace(string(p.tail)))
	}
	return errors.New("provider process exited before a terminal result")
}

// collect runs a passive command with bounded output and a process group owned here.
func collect(ctx context.Context, cfg instanceConfig, cwd string, args []string) (string, error) {
	cmd := exec.CommandContext(ctx, cfg.binary, args...)
	cmd.Dir = cwd
	cmd.Env = cfg.env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}
	cmd.WaitDelay = time.Second
	output := &boundedOutput{}
	cmd.Stdout = output
	cmd.Stderr = output
	err := cmd.Run()
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	if ctx.Err() != nil {
		return output.String(), ctx.Err()
	}
	return output.String(), err
}

type boundedOutput struct {
	mu    sync.Mutex
	bytes []byte
}

func (b *boundedOutput) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(p)
	if len(b.bytes) < 65536 {
		left := 65536 - len(b.bytes)
		if len(p) > left {
			p = p[:left]
		}
		b.bytes = append(b.bytes, p...)
	}
	return n, nil
}
func (b *boundedOutput) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.TrimSpace(string(b.bytes))
}
