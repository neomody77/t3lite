package supervisor

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

const WorkerFlag = "--internal-worker-v1"

// The master sends commands on stdin and receives replies on fd 3. Fd 4
// keeps the base lock alive if the master exits before the worker does.
type Config struct {
	BaseDir       string
	EnvironmentID string
	Label         string
	Cwd           string
	WebRoot       string
	PublicURL     string
	GuestURL      string
	Tailcat       bool
}

// Old masters send a plain Config and require the exact worker-v1 reply.
type preflight struct {
	Config
	ReportStorage bool
}

const storagePrefix = "worker-v1 storage="

type process struct {
	storage       uint64
	cmd           *exec.Cmd
	send, receive *os.File
	reader        *bufio.Reader
	done          chan struct{}
	err           error
}

func spawn(v Version, lock *os.File, listeners *Listeners) (*process, error) {
	if err := v.verify(); err != nil {
		return nil, err
	}
	files, err := listeners.Files()
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		defer f.Close()
	}
	return startChild(v, WorkerFlag, append([]*os.File{lock}, files...))
}

func startChild(v Version, flag string, files []*os.File) (*process, error) {
	in, send, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer in.Close()
	receive, out, err := os.Pipe()
	if err != nil {
		send.Close()
		return nil, err
	}
	defer out.Close()
	cmd := exec.Command(v.Path, flag)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = in, os.Stderr, os.Stderr
	if flag == ControlFlag {
		cmd.Stdout = out
	} else {
		cmd.ExtraFiles = append([]*os.File{out}, files...)
	}
	if err = cmd.Start(); err != nil {
		send.Close()
		receive.Close()
		return nil, err
	}
	p := &process{cmd: cmd, send: send, receive: receive, reader: bufio.NewReader(receive), done: make(chan struct{})}
	go func() { p.err = cmd.Wait(); close(p.done) }()
	return p, nil
}

func (p *process) exchange(ctx context.Context, command any, want string, timeout time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	deadline := time.Now().Add(timeout)
	if err := p.send.SetWriteDeadline(deadline); err != nil {
		return err
	}
	if err := p.receive.SetReadDeadline(deadline); err != nil {
		return err
	}
	if err := json.NewEncoder(p.send).Encode(command); err != nil {
		return err
	}
	line, err := p.reader.ReadSlice('\n')
	if err != nil {
		return fmt.Errorf("await %s: %w", want, err)
	}
	if string(line) == "busy\n" && want == "drained" {
		return errBusy
	}
	if _, hello := command.(preflight); hello {
		if token, ok := strings.CutPrefix(string(line[:len(line)-1]), storagePrefix); ok {
			epoch, err := strconv.ParseUint(token, 10, 64)
			if err != nil || epoch == 0 || strconv.FormatUint(epoch, 10) != token {
				return errors.New("invalid worker storage contract")
			}
			p.storage = epoch
			return ctx.Err()
		}
	}
	if string(line) != want+"\n" {
		return fmt.Errorf("worker protocol mismatch: expected %s", want)
	}
	return ctx.Err()
}

var errBusy = errors.New("worker is busy")

// Closing the private pipe tells this exact child to shut down. Never touch
// the database snapshot until Wait confirms the process has really exited.
func (p *process) stop() error { return p.stopWithin(12 * time.Second) }

func (p *process) stopWithin(timeout time.Duration) error {
	p.send.Close()
	p.receive.Close()
	select {
	case <-p.done:
		return p.err
	case <-time.After(timeout):
		// Even a failed signal must not let recovery overwrite a live writer.
		err := p.cmd.Process.Kill()
		<-p.done
		if err != nil && !errors.Is(err, os.ErrProcessDone) {
			return err
		}
		return errors.New("worker did not shut down gracefully")
	}
}

func (p *process) prepare(ctx context.Context) error {
	return p.exchange(ctx, "prepare", "prepared", 45*time.Second)
}
func (p *process) activate(ctx context.Context) error {
	return p.exchange(ctx, "committed", "ready", 30*time.Second)
}

func startCandidate(ctx context.Context, v Version, cfg Config, lock *os.File, listeners *Listeners) (*process, error) {
	p, err := spawn(v, lock, listeners)
	if err != nil {
		return nil, err
	}
	if err = p.exchange(ctx, preflight{Config: cfg, ReportStorage: true}, "worker-v1", 10*time.Second); err != nil {
		p.stop()
		return nil, fmt.Errorf("preflight: %w", err)
	}
	return p, nil
}

func receiveCommands(ctx context.Context, cancel context.CancelFunc, stream *json.Decoder) <-chan string {
	commands := make(chan string)
	go func() {
		defer cancel()
		defer close(commands)
		for {
			var command string
			if err := stream.Decode(&command); err != nil {
				if !errors.Is(err, io.EOF) {
					fmt.Fprintln(os.Stderr, "worker control pipe closed:", err)
				}
				return
			}
			select {
			case commands <- command:
			case <-ctx.Done():
				return
			}
		}
	}()
	return commands
}
