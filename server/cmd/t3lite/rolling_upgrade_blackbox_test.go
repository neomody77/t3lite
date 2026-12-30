package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"t3lite.local/server/internal/runtimeipc"
	"t3lite.local/server/internal/supervisor"
)

// Run the actual CLI entry point under two immutable release paths. Record
// process ancestry at exec, independently of what the status command reports.
func TestMain(m *testing.M) {
	switch filepath.Base(os.Args[0]) {
	case "rolling-old", "rolling-next":
		exe, err := os.Executable()
		if err != nil {
			panic(err)
		}
		record := filepath.Join(filepath.Dir(exe), fmt.Sprintf("exec-%d", os.Getpid()))
		if err := os.WriteFile(record, []byte(fmt.Sprintf("%s %d", exe, os.Getppid())), 0600); err != nil {
			panic(err)
		}
		main()
		// Hold the outgoing process after it has closed its databases and
		// listeners but before the master can observe its exit.
		if filepath.Base(exe) == "rolling-old" && len(os.Args) == 2 && os.Args[1] == supervisor.WorkerFlag {
			if gate, err := net.DialTimeout("tcp", os.Getenv("ROLLING_GATE"), time.Second); err == nil {
				gate.SetReadDeadline(time.Now().Add(8 * time.Second))
				gate.Read(make([]byte, 1))
				gate.Close()
			}
		}
		os.Exit(0)
	case "rolling-codex":
		if len(os.Args) > 1 && os.Args[1] == "app-server" {
			rollingCodex()
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

type rollingObject = map[string]any

// No timer releases the turn: only a steer delivered to this process can
// produce the final marker, which includes both provider and runner PIDs.
func rollingCodex() {
	in, out := json.NewDecoder(os.Stdin), json.NewEncoder(os.Stdout)
	identity := fmt.Sprintf("%d/%d", os.Getppid(), os.Getpid())
	notify := func(method string, p rollingObject) {
		p["threadId"], p["turnId"] = "thread-"+identity, "turn"
		out.Encode(rollingObject{"method": method, "params": p})
	}
	for {
		var req struct {
			ID     any
			Method string
			Params json.RawMessage
		}
		if in.Decode(&req) != nil {
			return
		}
		reply := func(result rollingObject) { out.Encode(rollingObject{"id": req.ID, "result": result}) }
		switch req.Method {
		case "initialized":
		case "thread/start":
			reply(rollingObject{"thread": rollingObject{"id": "thread-" + identity}})
		case "turn/start":
			turn := rollingObject{"id": "turn"}
			reply(rollingObject{"turn": turn})
			notify("turn/started", rollingObject{"turn": turn})
			notify("item/agentMessage/delta", rollingObject{"itemId": "output", "delta": "started-" + identity + ";"})
		case "turn/steer":
			if !strings.Contains(string(req.Params), "release-"+identity) {
				return
			}
			reply(rollingObject{"turnId": "turn"})
			notify("item/agentMessage/delta", rollingObject{"itemId": "output", "delta": "finished-" + identity + ";"})
			notify("turn/completed", rollingObject{"turn": rollingObject{"id": "turn", "status": "completed"}})
			return
		default:
			reply(rollingObject{})
		}
	}
}

type rollingStatus struct {
	MasterPID, WorkerPID, ControlPID int
	Active, ControlVersion           supervisor.Version
	Phase, UpdateID, Error           string
}

func TestRollingUpgradeBlackBox(t *testing.T) {
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	check(err)
	workspace := t.TempDir()
	base := filepath.Join(dir, "host")
	check(os.MkdirAll(filepath.Join(base, "userdata"), 0700))
	self, err := os.Executable()
	check(err)
	link := func(name string) string { p := filepath.Join(dir, "rolling-"+name); check(os.Link(self, p)); return p }
	old, err := supervisor.Inspect(link("old"))
	check(err)
	next, err := supervisor.Inspect(link("next"))
	check(err)
	settings, err := json.Marshal(rollingObject{"providerInstances": rollingObject{
		"codex":       rollingObject{"driver": "codex", "enabled": false, "config": rollingObject{}},
		"claudeAgent": rollingObject{"driver": "claudeAgent", "enabled": false, "config": rollingObject{}},
		"fixture":     rollingObject{"driver": "codex", "enabled": true, "config": rollingObject{"binaryPath": link("codex")}},
	}})
	check(err)
	check(os.WriteFile(filepath.Join(base, "userdata", "settings.json"), settings, 0600))
	command := func(args ...string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, old.Path, append(args, "--base-dir", base)...)
		cmd.Dir = workspace
		cmd.Env = []string{"HOME=" + dir, "PATH=/usr/bin:/bin", "GORACE=atexit_sleep_ms=0"}
		cmd.Stderr = os.Stderr
		return cmd
	}
	serve := func() *exec.Cmd {
		return command("master", "--host", "127.0.0.1", "--port", "0", "--cwd", workspace, "--json")
	}
	gate, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	check(err)
	defer gate.Close()
	master := serve()
	master.Env = append(master.Env, "ROLLING_GATE="+gate.Addr().String())
	pipe, err := master.StdoutPipe()
	check(err)
	check(master.Start())
	defer func() {
		master.Process.Signal(syscall.SIGTERM)
		if err := master.Wait(); err != nil {
			t.Error(err)
		}
	}()
	var ready struct{ URL, EnvironmentID string }
	check(json.NewDecoder(pipe).Decode(&ready))
	cli := func(dst any, args ...string) {
		t.Helper()
		raw, err := command(args...).Output()
		check(err)
		check(json.Unmarshal(raw, dst))
	}
	var before, update, after rollingStatus
	cli(&before, "status")
	var auth struct{ Token string }
	cli(&auth, "auth", "session", "issue", "--json")
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	connect := func() *websocket.Conn {
		req, err := http.NewRequestWithContext(ctx, "POST", ready.URL+"/api/auth/websocket-ticket/rpc", nil)
		check(err)
		req.Header.Set("Authorization", "Bearer "+auth.Token)
		res, err := client.Do(req)
		check(err)
		defer res.Body.Close()
		var ticket struct{ Ticket string }
		check(json.NewDecoder(res.Body).Decode(&ticket))
		if ticket.Ticket == "" {
			t.Fatal(res.Status)
		}
		conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(ready.URL, "http")+"/ws?orchestrationProtocol=2&wsTicket="+url.QueryEscape(ticket.Ticket), nil)
		check(err)
		t.Cleanup(func() { conn.CloseNow() })
		return conn
	}
	conn := connect()
	seq := 0
	rpc := func(method string, p rollingObject, dst any) {
		t.Helper()
		seq++
		id := fmt.Sprint(seq)
		check(wsjson.Write(ctx, conn, rollingObject{"_tag": "Request", "id": id, "tag": method, "payload": p, "headers": []any{}}))
		for {
			var frame struct {
				RequestID string
				Exit      struct {
					Tag          string `json:"_tag"`
					Value, Cause json.RawMessage
				}
			}
			check(wsjson.Read(ctx, conn, &frame))
			if frame.RequestID != id {
				continue
			}
			if frame.Exit.Tag != "Success" {
				t.Fatalf("%s: %s", method, frame.Exit.Cause)
			}
			if dst != nil {
				check(json.Unmarshal(frame.Exit.Value, dst))
			}
			return
		}
	}
	dispatch := func(p rollingObject) {
		t.Helper()
		p["createdBy"], p["creationSource"] = "user", "web"
		rpc("orchestration.dispatchCommand", p, nil)
	}
	rpc("projects.mutate", rollingObject{"type": "project.create", "projectId": "project", "commandId": "create-project", "title": "Project", "workspaceRoot": workspace}, nil)
	send := func(thread, text string, mode rollingObject) {
		t.Helper()
		dispatch(rollingObject{"type": "message.dispatch", "commandId": "send-" + text, "threadId": thread, "messageId": "msg-" + text, "text": text, "attachments": []any{}, "dispatchMode": mode})
	}
	type turn struct {
		thread, id, identity string
		pid                  int
	}
	project := func(thread string, done bool) (string, string) {
		t.Helper()
		var v struct {
			Runs     []struct{ ID, Status string }
			Messages []struct{ Role, Text string }
		}
		deadline := time.Now().Add(10 * time.Second)
		for {
			rpc("orchestration.getThreadProjection", rollingObject{"threadId": thread}, &v)
			text := ""
			for _, msg := range v.Messages {
				if msg.Role == "assistant" {
					text += msg.Text
				}
			}
			if len(v.Runs) == 1 && ((done && v.Runs[0].Status == "completed") || (!done && strings.Contains(text, "started-"))) {
				return v.Runs[0].ID, text
			}
			if len(v.Runs) > 1 || time.Now().After(deadline) {
				t.Fatalf("%s: %+v", thread, v)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	verifyExec := func(pid, parent int, version supervisor.Version) {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(dir, fmt.Sprintf("exec-%d", pid)))
		check(err)
		if string(raw) != fmt.Sprintf("%s %d", version.Path, parent) {
			t.Fatalf("pid %d: unexpected exec %s, expected %s from %d", pid, raw, version.Path, parent)
		}
	}
	probe := func(thread string) turn {
		t.Helper()
		id, text := project(thread, false)
		path, err := runtimeipc.RunSocket(base, id)
		check(err)
		c, err := net.DialTimeout("unix", path, time.Second)
		check(err)
		defer c.Close()
		check(c.SetDeadline(time.Now().Add(2 * time.Second)))
		check(json.NewEncoder(c).Encode(rollingObject{"type": "ping"}))
		var pong struct {
			Type, RunID string
			RunnerPID   int
			OK, Done    bool
		}
		check(json.NewDecoder(c).Decode(&pong))
		if pong.Type != "pong" || pong.RunID != id || !pong.OK || pong.Done || pong.RunnerPID <= 0 || !strings.HasPrefix(text, fmt.Sprintf("started-%d/", pong.RunnerPID)) {
			t.Fatalf("%s: %+v, %q", id, pong, text)
		}
		return turn{thread, id, strings.TrimSuffix(strings.TrimPrefix(text, "started-"), ";"), pong.RunnerPID}
	}
	start := func(thread string, status rollingStatus) turn {
		t.Helper()
		dispatch(rollingObject{"type": "thread.create", "commandId": "create-" + thread, "threadId": thread, "projectId": "project", "title": thread, "modelSelection": rollingObject{"instanceId": "fixture", "model": "fixture"}, "runtimeMode": "full-access", "interactionMode": "default", "branch": nil, "worktreePath": nil})
		send(thread, thread, rollingObject{"type": "queue_after_active"})
		tr := probe(thread)
		verifyExec(tr.pid, status.WorkerPID, status.Active)
		return tr
	}
	first := start("old", before)
	conn.CloseNow()
	cli(&update, "reload", "--worker-binary", next.Path, "--sha256", next.SHA256)
	check(gate.SetDeadline(time.Now().Add(10 * time.Second)))
	exiting, err := gate.Accept()
	check(err)
	defer exiting.Close()
	check(gate.Close())
	req, err := http.NewRequest("GET", ready.URL+"/.well-known/t3/environment", nil)
	check(err)
	pending, err := net.DialTimeout("tcp", req.Host, time.Second)
	check(err)
	defer pending.Close()
	check(pending.SetDeadline(time.Now().Add(10 * time.Second)))
	check(req.Write(pending))
	duplicate := serve()
	duplicate.Stderr = nil
	if raw, err := duplicate.CombinedOutput(); err == nil || !strings.Contains(string(raw), "base directory busy (master.lock)") {
		t.Fatalf("second writer in handoff gap: %v %s", err, raw)
	}
	check(exiting.Close())
	res, err := http.ReadResponse(bufio.NewReader(pending), req)
	check(err)
	defer res.Body.Close()
	var descriptor struct{ EnvironmentID string }
	check(json.NewDecoder(res.Body).Decode(&descriptor))
	if res.StatusCode != 200 || descriptor.EnvironmentID == "" || descriptor.EnvironmentID != ready.EnvironmentID {
		t.Fatalf("request sent in handoff gap: %s %+v", res.Status, descriptor)
	}
	for {
		after = rollingStatus{}
		cli(&after, "status")
		if after.Error != "" || update.UpdateID == "" || after.UpdateID != update.UpdateID {
			t.Fatalf("upgrade: %+v -> %+v", update, after)
		}
		if after.Phase == "committed" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if before.MasterPID != master.Process.Pid || after.MasterPID != before.MasterPID || before.WorkerPID == after.WorkerPID || before.Active != old || after.Active != next {
		t.Fatalf("master/worker: %+v -> %+v", before, after)
	}
	verifyExec(before.WorkerPID, before.MasterPID, old)
	verifyExec(after.WorkerPID, after.MasterPID, next)
	conn = connect()
	second := start("new", after)
	if first.pid == second.pid || first.id == second.id || probe("old") != first {
		t.Fatal("runner replaced or reused")
	}
	for _, tr := range []turn{first, second} {
		send(tr.thread, "release-"+tr.identity, rollingObject{"type": "steer_active", "targetRunId": tr.id})
		id, text := project(tr.thread, true)
		if id != tr.id || text != "started-"+tr.identity+";finished-"+tr.identity+";" {
			t.Fatalf("%+v: %s %q", tr, id, text)
		}
	}
	if before.ControlPID <= 0 || after.ControlPID <= 0 || before.ControlPID == after.ControlPID || after.ControlPID == after.WorkerPID || before.ControlVersion != old || after.ControlVersion != next {
		t.Fatalf("worker reload without control handoff: %+v -> %+v", before, after)
	}
	verifyExec(before.ControlPID, before.MasterPID, old)
	verifyExec(after.ControlPID, after.MasterPID, next)
	check(syscall.Kill(after.ControlPID, 0))
	if syscall.Kill(before.ControlPID, 0) != syscall.ESRCH || syscall.Kill(before.WorkerPID, 0) != syscall.ESRCH {
		t.Fatal("previous controller or worker still alive after both turns completed")
	}
}
