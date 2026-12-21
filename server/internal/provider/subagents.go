package provider

import "maps"

// Owned by one adapter read loop. Keep terminal IDs until the attempt ends:
// both providers replay item snapshots after delivering live notifications.
type subagents struct {
	driver string
	emit   eventSink
	byID   map[string]*subagent
}

type subagent struct {
	id         string
	done       bool
	calls      map[string]childCall
	updates    map[string]bool
	background bool
	taskID     string
	taskRun    string
	metadata   map[string]bool
	turnID     string
	answer     string
}

func newSubagents(driver string, emit eventSink) *subagents {
	return &subagents{driver: driver, emit: emit, byID: make(map[string]*subagent)}
}

func (a *subagents) send(c *subagent, kind string, data map[string]any) {
	data["id"], data["driver"] = c.id, a.driver
	a.emit("subagent."+kind, data)
}

func (a *subagents) start(id string, fields map[string]any) *subagent {
	c := a.byID[id]
	kind := "progress"
	if c == nil {
		c = &subagent{id: id, metadata: map[string]bool{}}
		a.byID[id] = c
		kind = "started"
	}
	if c.done {
		return c
	}
	// A streaming block can precede the prompt, model and execution mode.
	data := map[string]any{}
	for key, value := range fields {
		if key == "background" {
			bg, ok := value.(bool)
			if !ok || c.metadata[key] && (!bg || c.background) {
				continue
			}
			c.background = bg
		} else if c.metadata[key] || str(value) == "" {
			continue
		}
		data[key] = value
		c.metadata[key] = true
	}
	if kind == "started" || len(data) > 0 {
		a.send(c, kind, data)
	}
	return c
}

// Bound replay state per child. Progress snapshots have a separate budget so
// even a noisy tool cannot crowd out the terminal event of an admitted call.
const maxChildCalls = 512
const maxChildUpdates = 128

type childCall struct {
	ordinal int
	label   string
	done    bool
	preview map[string]any
	blocked bool
	delta   string
}

func (a *subagents) detail(c *subagent, kind, label, status string, ordinal int, preview map[string]any) {
	step := map[string]any{"kind": kind, "label": label, "status": status}
	if ordinal > 0 {
		// Local to this child, not a provider handle. Parallel calls can share a label.
		step["callOrdinal"] = ordinal
		if len(preview) > 0 {
			step["detail"] = maps.Clone(preview)
		}
	}
	a.send(c, "progress", map[string]any{"progress": label, "step": step})
}

func (a *subagents) update(c *subagent, key, label string) {
	if c.done || c.updates[key] || len(c.updates) >= maxChildUpdates {
		return
	}
	if c.updates == nil {
		c.updates = make(map[string]bool)
	}
	c.updates[key] = true
	a.detail(c, "progress", label, "info", 0, nil)
}

func (a *subagents) childTool(c *subagent, id, label, status string, fields map[string]any) {
	if c.done || len(id) > 256 {
		return
	}
	if id == "" {
		// Without an ID we cannot correlate snapshots or infer a lifecycle.
		if label != "" {
			a.update(c, "anonymous:"+label, label)
		}
		return
	}
	call, seen := c.calls[id]
	if seen {
		if call.done || label != "" && label != call.label {
			return
		}
		label = call.label
	} else if len(c.calls) >= maxChildCalls {
		return
	}
	if label == "" {
		label = "Tool"
	}
	if c.calls == nil {
		c.calls = make(map[string]childCall)
	}
	if !seen {
		call.ordinal = len(c.calls) + 1
	}
	previous := call.preview
	call.mergePreview(fields)
	if status != "running" {
		call.delta = ""
	}
	call.label, call.done = label, status != "running"
	c.calls[id] = call
	if seen && !call.done && maps.Equal(previous, call.preview) {
		return
	}
	a.detail(c, "tool", label, status, call.ordinal, call.preview)
}

func (a *subagents) finish(c *subagent, status, result string) {
	if c.done {
		return
	}
	c.calls, c.updates = nil, nil
	c.done = true
	c.taskID, c.answer = "", ""
	data := map[string]any{"status": status}
	if status == "completed" && result != "" {
		data["result"] = result
	}
	a.send(c, "completed", data)
}

func (a *subagents) settle() {
	for _, c := range a.byID {
		a.finish(c, "interrupted", "")
	}
}
