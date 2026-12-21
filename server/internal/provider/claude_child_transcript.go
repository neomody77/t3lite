package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

// Only a completed, fresh Agent/Task invocation can authorize a reader. A
// SendMessage resume, progress alone, or a path from a model never can.
type claudeChildTranscripts struct {
	ctx                          context.Context
	cancel                       context.CancelFunc
	config, cwd, session, resume string
	launches                     map[string]time.Time
	seen                         map[string]string // task -> fresh launch ID, cleared once consumed
	batches                      chan claudeChildBatch
}

var claudeChildID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)
var claudeProjectSeparator = regexp.MustCompile(`[^a-zA-Z0-9]`)

func newClaudeChildTranscripts(ctx context.Context, env []string, cwd, resume string) *claudeChildTranscripts {
	ctx, cancel := context.WithCancel(ctx)
	t := &claudeChildTranscripts{
		ctx: ctx, cancel: cancel, cwd: cwd, resume: resume,
		launches: make(map[string]time.Time), seen: make(map[string]string),
		batches: make(chan claudeChildBatch),
	}
	var home string
	for _, v := range env {
		key, value, _ := strings.Cut(v, "=")
		switch key {
		case "CLAUDE_CONFIG_DIR":
			t.config = value
		case "HOME":
			home = value
		}
	}
	if t.config == "" && home != "" {
		t.config = filepath.Join(home, ".claude")
	}
	return t
}

func (t *claudeChildTranscripts) init(id string) {
	u, err := uuid.Parse(id)
	if err != nil || u.String() != id || u == uuid.Nil || t.resume != "" && t.resume != id || t.session != "" && t.session != id {
		t.cancel()
		return
	}
	t.session = id
}

func (t *claudeChildTranscripts) launch(block map[string]any) {
	id, input := str(block["id"]), obj(block["input"])
	if _, resume := input["resume"]; resume || input == nil || id == "" || len(id) > 256 || len(t.launches) >= 32 || t.session == "" {
		return
	}
	if _, ok := t.launches[id]; !ok {
		t.launches[id] = time.Now().Truncate(time.Millisecond)
	}
}

func (t *claudeChildTranscripts) task(a *claudeAgents, session string, msg map[string]any) {
	if session == "" || session != t.session || msg["session_id"] != session || t.ctx.Err() != nil {
		return
	}
	task, id := str(msg["task_id"]), str(msg["tool_use_id"])
	c := a.tasks[task]
	if c == nil || c.done || c.taskID != task || !claudeChildID.MatchString(task) ||
		str(msg["parent_task_id"]) != "" || str(msg["parent_tool_use_id"]) != "" {
		return
	}
	if msg["subtype"] == "task_started" {
		if _, seen := t.seen[task]; seen || len(t.seen) >= 8 {
			return
		}
		if _, fresh := t.launches[id]; fresh && msg["task_type"] == "local_agent" && id == c.id && c.taskRun == str(msg["run_id"]) {
			t.seen[task] = id
		}
		return
	}
	if msg["subtype"] != "task_progress" || t.seen[task] != c.id || id != "" && id != c.id || c.taskRun != str(msg["run_id"]) {
		return
	}
	// Native child frames take precedence. Start at most one reader on a gap.
	count, known := asInt(obj(msg["usage"])["tool_uses"])
	if known && count <= len(c.calls) || !known && (len(c.calls) != 0 || str(msg["last_tool_name"]) == "") {
		return
	}
	id = c.id
	start, ok := t.launches[id]
	if !ok {
		return
	}
	t.seen[task] = ""
	delete(t.launches, id)
	if !filepath.IsAbs(t.config) || filepath.Clean(t.config) != t.config || t.config == "/" || !filepath.IsAbs(t.cwd) || filepath.Clean(t.cwd) != t.cwd || len(t.cwd) > 255 {
		return
	}
	project := claudeProjectSeparator.ReplaceAllString(t.cwd, "-")
	path := filepath.Join(t.config, "projects", project, session, "subagents", "agent-"+task+".jsonl")
	ctx, stop := context.WithCancel(t.ctx)
	batch := claudeChildBatch{session: session, task: task, id: id, run: c.taskRun, stop: stop}
	go t.follow(ctx, path, batch, start)
}

type claudeChildBatch struct {
	session, task, id, run string
	frames                 []map[string]any
	stop                   context.CancelFunc
}

// Only the stream loop touches agents. Empty batches let a reader retire even
// when a child exits without ever writing a transcript.
func (b claudeChildBatch) apply(a *claudeAgents, session string) {
	c := a.tasks[b.task]
	if b.session != session || c == nil || c.done || c.id != b.id || c.taskRun != b.run || a.byID[b.id] != c {
		b.stop()
		return
	}
	for _, block := range b.frames {
		kind := "assistant"
		if block["type"] == "tool_result" {
			kind = "user"
			if _, ok := c.calls[str(block["tool_use_id"])]; !ok {
				continue
			}
		}
		a.child(b.id, map[string]any{"type": kind, "agent_id": b.task, "message": map[string]any{"content": []any{block}}})
	}
}

func (t *claudeChildTranscripts) follow(ctx context.Context, path string, batch claudeChildBatch, start time.Time) {
	defer batch.stop()
	ticker := time.NewTicker(350 * time.Millisecond)
	defer ticker.Stop()
	var cursor claudeChildCursor
	for tick := range 600 {
		if tick > 0 {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
		frames, ok := cursor.read(path, t.cwd, batch.session, batch.task, start)
		if !ok {
			return
		}
		batch.frames = frames
		select {
		case <-ctx.Done():
			return
		case t.batches <- batch:
		}
	}
}

// Pin each directory while opening its child. Never follow a symlink, even
// during a rename race. O_NONBLOCK also prevents a FIFO from hanging the reader.
func openClaudeChildFile(path string) (*os.File, error) {
	const flags = unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK
	fd, err := unix.Open("/", flags|unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, err
	}
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	for i, part := range parts {
		mode := flags
		if i < len(parts)-1 {
			mode |= unix.O_DIRECTORY
		} else {
			var stat unix.Stat_t
			if err := unix.Fstatat(fd, part, &stat, unix.AT_SYMLINK_NOFOLLOW); err != nil {
				unix.Close(fd)
				return nil, err
			}
			if stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Nlink != 1 {
				unix.Close(fd)
				return nil, os.ErrInvalid
			}
		}
		next, err := unix.Openat(fd, part, mode, 0)
		unix.Close(fd)
		if err != nil {
			return nil, err
		}
		fd = next
	}
	return os.NewFile(uintptr(fd), path), nil
}

type claudeChildCursor struct {
	info    os.FileInfo
	offset  int64
	partial []byte
}

func (c *claudeChildCursor) read(path, cwd, session, task string, start time.Time) ([]map[string]any, bool) {
	f, err := openClaudeChildFile(path)
	if err != nil {
		return nil, c.info == nil && errors.Is(err, os.ErrNotExist)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > 4<<20 || info.ModTime().Before(start) || c.info != nil && (!os.SameFile(c.info, info) || info.Size() < c.info.Size()) {
		return nil, false
	}
	c.info = info
	if info.Size() == c.offset {
		return nil, true
	}
	buf := make([]byte, min(info.Size()-c.offset, 64<<10))
	n, err := f.ReadAt(buf, c.offset)
	if err != nil && err != io.EOF || n != len(buf) {
		return nil, false
	}
	c.offset += int64(n)
	data := append(c.partial, buf...)
	var frames []map[string]any
	for {
		line, rest, found := bytes.Cut(data, []byte{'\n'})
		if !found {
			c.partial = data
			return frames, len(data) <= 128<<10
		}
		data = rest
		var row struct {
			SessionID, AgentID, Cwd, Type string
			IsSidechain                   bool
			Timestamp                     time.Time
			Message                       struct{ Content json.RawMessage }
		}
		if len(line) > 128<<10 || json.Unmarshal(line, &row) != nil || row.SessionID != session || row.AgentID != task || row.Cwd != cwd || !row.IsSidechain || row.Timestamp.Before(start) || row.Timestamp.After(time.Now()) {
			return nil, false
		}
		var blocks []map[string]any
		if row.Type != "assistant" && row.Type != "user" || json.Unmarshal(row.Message.Content, &blocks) != nil {
			continue
		}
		for _, block := range blocks {
			label := claudeToolLabel(str(block["name"]))
			use := row.Type == "assistant" && block["type"] == "tool_use" && str(block["id"]) != "" && label != "" && label != "Tool"
			result := row.Type == "user" && block["type"] == "tool_result" && str(block["tool_use_id"]) != ""
			if !use && !result {
				continue
			}
			if len(frames) >= 32 {
				return nil, false
			}
			frames = append(frames, block)
		}
	}
}
