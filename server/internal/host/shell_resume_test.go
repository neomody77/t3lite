package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"t3lite.local/server/internal/auth"
	"t3lite.local/server/internal/compat"
	"t3lite.local/server/internal/orchestration"
	"t3lite.local/server/internal/store"
)

func shellResumeFixture(t *testing.T) (*Server, int64) {
	t.Helper()
	s, ctx := archiveFixture(t)
	s.Config.RPCScopes = compat.RPCScopes()
	s.Config.RPCStreams = map[string]bool{}
	for method, info := range compat.RPCMethods() {
		s.Config.RPCStreams[method] = info.Stream
	}
	if _, err := s.Engine.MutateProject(ctx, Object{"type": "project.create", "commandId": "shell-project", "projectId": "shell-project", "workspaceRoot": s.Config.Cwd, "title": "shell fixture"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Engine.Dispatch(ctx, Object{"type": "thread.create", "commandId": "shell-thread", "threadId": "shell-thread", "projectId": "shell-project", "title": "before", "modelSelection": Object{"instanceId": "fixture", "model": "offline"}}); err != nil {
		t.Fatal(err)
	}
	snapshot, err := s.Engine.Shell(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return s, snapshot["snapshotSequence"].(int64)
}

func seedShellEvents(t *testing.T, s *Server, count int) int64 {
	t.Helper()
	var last int64
	_, err := s.Store.Update(context.Background(), "", Object{}, func(tx *store.Tx) (any, error) {
		p, err := tx.Get("thread", "shell-thread")
		if err != nil {
			return nil, err
		}
		for i := 0; i < count; i++ {
			title := fmt.Sprintf("revision-%d", tx.Sequence()+1)
			orchestration.Obj(p["thread"])["title"] = title
			last, err = tx.Emit("shell-thread", "domain", Object{"id": fmt.Sprintf("event-%d", tx.Sequence()+1), "threadId": "shell-thread", "occurredAt": orchestration.Now(), "type": "thread.metadata-updated", "payload": Object{"title": title}})
			if err != nil {
				return nil, err
			}
		}
		return nil, tx.Put("thread", "shell-thread", p)
	})
	if err != nil {
		t.Fatal(err)
	}
	return last
}

func shellHTTP(t *testing.T, s *Server, after string) Object {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/orchestration/shell?resumeFrom="+url.QueryEscape(after), nil)
	response := httptest.NewRecorder()
	s.httpShell(response, req)
	if response.Code != 200 {
		t.Fatalf("shell HTTP status %d", response.Code)
	}
	var value Object
	if err := json.Unmarshal(response.Body.Bytes(), &value); err != nil {
		t.Fatal(err)
	}
	return value
}

func TestShellResumeHTTPBudget(t *testing.T) {
	for _, count := range []int{0, 64, 65} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			s, cursor := shellResumeFixture(t)
			seedShellEvents(t, s, count)
			before, err := s.Engine.Shell(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			answer := shellHTTP(t, s, fmt.Sprint(cursor))
			if count <= 64 {
				if answer["resumable"] != true {
					t.Fatal("small backlog did not resume")
				}
			} else {
				if answer["resumable"] == true {
					t.Fatal("65 ACK-bound events must return an authoritative snapshot, not resume")
				}
				if answer["snapshotSequence"] != float64(cursor+int64(count)) {
					t.Fatal("snapshot sequence differs from atomic snapshot")
				}
				if len(orchestration.Arr(answer["threads"])) != 1 {
					t.Fatal("fallback dropped held thread")
				}
			}
			for _, invalid := range []string{"-1", fmt.Sprint(cursor + int64(count) + 1), "invalid"} {
				if shellHTTP(t, s, invalid)["resumable"] == true {
					t.Fatalf("invalid cursor %s resumed", invalid)
				}
			}
			after, err := s.Engine.Shell(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			a, _ := json.Marshal(before)
			b, _ := json.Marshal(after)
			if string(a) != string(b) {
				t.Fatal("shell resume mutated state")
			}
		})
	}
}

func TestShellResumeStreamBudget(t *testing.T) {
	for _, count := range []int{0, 64, 65} {
		for _, fallback := range []bool{false, true} {
			t.Run(fmt.Sprintf("%d/http-%v", count, fallback), func(t *testing.T) {
				s, cursor := shellResumeFixture(t)
				seedShellEvents(t, s, count)
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				var kinds []string
				stop := errors.New("observed initial synchronization")
				err := s.orchestrationStream(ctx, "orchestration.subscribeShell", Object{"afterSequence": float64(cursor), "httpSnapshotFallback": fallback, "requestCompletionMarker": true}, func(value any) error {
					v := orchestration.Obj(value)
					kind := orchestration.Text(v["kind"])
					kinds = append(kinds, kind)
					if count > 64 && len(kinds) == 1 {
						expected := "snapshot"
						if fallback {
							expected = "snapshot-required"
						}
						if kind != expected {
							t.Errorf("large backlog first item=%s, want %s", kind, expected)
							return stop
						}
					}
					if kind == "snapshot-required" || kind == "synchronized" {
						return stop
					}
					return nil
				})
				if !errors.Is(err, stop) {
					t.Fatalf("stream failed: %v", err)
				}
				expected := count + 1
				if count > 64 {
					expected = 2
					if fallback {
						expected = 1
					}
				}
				if len(kinds) != expected {
					t.Fatalf("got %d items, want %d", len(kinds), expected)
				}
			})
		}
	}
}

func shellSocket(t *testing.T, s *Server) (*websocket.Conn, context.Context) {
	t.Helper()
	closed := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ws" {
			defer func() { closed <- struct{}{} }()
		}
		s.Handler().ServeHTTP(w, r)
	}))
	issued, err := s.Auth.Issue(auth.IssueInput{Subject: "owner", Label: "shell-resume-test", TTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/api/auth/websocket-ticket/rpc", nil)
	req.Header.Set("Authorization", "Bearer "+issued.Token)
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var ticket Object
	err = json.NewDecoder(response.Body).Decode(&ticket)
	response.Body.Close()
	if err != nil || response.StatusCode != 200 {
		t.Fatalf("ticket status=%d error=%v", response.StatusCode, err)
	}
	u := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws?orchestrationProtocol=2&wsTicket=" + url.QueryEscape(orchestration.Text(ticket["ticket"]))
	conn, _, err := websocket.Dial(ctx, u, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		conn.CloseNow()
		select {
		case <-closed:
		case <-time.After(2 * time.Second):
			t.Error("socket cleanup blocked on ACK")
		}
		cancel()
		server.Close()
	})
	return conn, ctx
}

func shellWrite(t *testing.T, ctx context.Context, conn *websocket.Conn, value any) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err = conn.Write(ctx, websocket.MessageText, raw); err != nil {
		t.Fatal(err)
	}
}
func shellRead(t *testing.T, ctx context.Context, conn *websocket.Conn) Object {
	t.Helper()
	_, raw, err := conn.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var frame Object
	if err = json.Unmarshal(raw, &frame); err != nil {
		t.Fatal(err)
	}
	return frame
}
func shellChunk(t *testing.T, frame Object) Object {
	t.Helper()
	if frame["_tag"] != "Chunk" {
		t.Fatalf("wanted Chunk, got %v", frame["_tag"])
	}
	values := orchestration.Arr(frame["values"])
	if len(values) != 1 {
		t.Fatal("expected single-item ACK chunk")
	}
	return orchestration.Obj(values[0])
}

func TestShellResumeTicketedACKFallbackAndCancellation(t *testing.T) {
	for _, fallback := range []bool{true, false} {
		t.Run(fmt.Sprint(fallback), func(t *testing.T) {
			s, cursor := shellResumeFixture(t)
			seedShellEvents(t, s, 65)
			conn, ctx := shellSocket(t, s)
			payload := Object{"afterSequence": cursor, "requestCompletionMarker": true}
			if fallback {
				payload["httpSnapshotFallback"] = true
			}
			shellWrite(t, ctx, conn, Object{"_tag": "Request", "id": "resume", "tag": "orchestration.subscribeShell", "payload": payload, "headers": []any{}})
			item := shellChunk(t, shellRead(t, ctx, conn))
			expected := "snapshot"
			if fallback {
				expected = "snapshot-required"
			}
			if item["kind"] != expected {
				t.Fatalf("first item=%v want %s", item["kind"], expected)
			}
			if !fallback {
				// A concurrent write after the authoritative snapshot but before its ACK must replay.
				latest := seedShellEvents(t, s, 1)
				shellWrite(t, ctx, conn, Object{"_tag": "Ack", "requestId": "resume"})
				delta := shellChunk(t, shellRead(t, ctx, conn))
				if delta["kind"] != "thread.updated" || delta["sequence"] != float64(latest) {
					t.Fatal("lost write between snapshot and ACK")
				}
				shellWrite(t, ctx, conn, Object{"_tag": "Ack", "requestId": "resume"})
				marker := shellChunk(t, shellRead(t, ctx, conn))
				if marker["kind"] != "synchronized" {
					t.Fatal("no synchronized marker after latest write")
				}
			}
			// Interrupt must finish even while the sender is blocked waiting for the current ACK.
			shellWrite(t, ctx, conn, Object{"_tag": "Interrupt", "requestId": "resume"})
			exit := shellRead(t, ctx, conn)
			if exit["_tag"] != "Exit" || orchestration.Obj(exit["exit"])["_tag"] != "Success" {
				t.Fatal("cancellation did not finish normally")
			}
		})
	}
}

func TestShellResumeSocketCloseWhileWaitingForACK(t *testing.T) {
	s, cursor := shellResumeFixture(t)
	seedShellEvents(t, s, 65)
	conn, ctx := shellSocket(t, s)
	shellWrite(t, ctx, conn, Object{"_tag": "Request", "id": "close", "tag": "orchestration.subscribeShell", "payload": Object{"afterSequence": cursor, "httpSnapshotFallback": true, "requestCompletionMarker": true}, "headers": []any{}})
	if item := shellChunk(t, shellRead(t, ctx, conn)); item["kind"] != "snapshot-required" {
		t.Fatal("expected fallback before blocked ACK")
	}
	// shellSocket's cleanup closes without an ACK/Interrupt and bounds handler exit.
}

func TestShellResumeFutureCursorUsesExistingFallbackContract(t *testing.T) {
	for _, fallback := range []bool{false, true} {
		t.Run(fmt.Sprint(fallback), func(t *testing.T) {
			s, cursor := shellResumeFixture(t)
			stop := errors.New("observed fallback")
			err := s.orchestrationStream(context.Background(), "orchestration.subscribeShell", Object{"afterSequence": float64(cursor + 1), "httpSnapshotFallback": fallback}, func(value any) error {
				expected := "snapshot"
				if fallback {
					expected = "snapshot-required"
				}
				if orchestration.Obj(value)["kind"] != expected {
					t.Error("future cursor did not use capability-compatible fallback")
				}
				return stop
			})
			if !errors.Is(err, stop) {
				t.Fatal(err)
			}
		})
	}
}

func TestLiveSideChatNotBlockedBehindRepeatedParentUpdates(t *testing.T) {
	s, _ := shellResumeFixture(t)
	var parentSeq, childSeq int64
	var updates []Object
	stop := errors.New("observed live sync")
	err := s.orchestrationStream(t.Context(), "orchestration.subscribeShell", Object{"requestCompletionMarker": true}, func(v any) error {
		item := orchestration.Obj(v)
		switch item["kind"] {
		case "synchronized":
			if parentSeq != 0 {
				return stop
			}
			// Simulate a busy parent while the phone owes its initial synchronization ACK.
			parentSeq = seedShellEvents(t, s, 64)
			result, err := s.Engine.Dispatch(t.Context(), Object{"type": "thread.fork", "commandId": "side-fork", "sourceThreadId": "shell-thread", "targetThreadId": "side", "sourcePoint": Object{"type": "latest_stable"}, "sideChat": true, "createdBy": "user", "creationSource": "mobile"})
			if err != nil {
				return err
			}
			childSeq = orchestration.Obj(result)["sequence"].(int64)
		case "thread.updated":
			updates = append(updates, item)
		}
		return nil
	})
	if !errors.Is(err, stop) {
		t.Fatal(err)
	}
	if len(updates) != 2 {
		t.Fatalf("got %d ACK-bound updates for two changed threads", len(updates))
	}
	for i, want := range []int64{parentSeq, childSeq} {
		if updates[i]["sequence"] != want || orchestration.Obj(updates[i]["thread"])["id"] != []string{"shell-thread", "side"}[i] {
			t.Fatalf("wrong shell update at %d", i)
		}
	}
}

func TestShellResumeFreshSnapshotDoesNotLoopAfterAnotherBurst(t *testing.T) {
	s, cursor := shellResumeFixture(t)
	seedShellEvents(t, s, 65)
	fresh := shellHTTP(t, s, fmt.Sprint(cursor))
	if fresh["resumable"] == true {
		t.Fatal("first oversized resume did not reload")
	}
	seedShellEvents(t, s, 65)
	// The actual client omits httpSnapshotFallback after a newly loaded HTTP snapshot.
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	stop := errors.New("fresh socket snapshot")
	err := s.orchestrationStream(ctx, "orchestration.subscribeShell", Object{"afterSequence": fresh["snapshotSequence"], "requestCompletionMarker": true}, func(v any) error {
		if orchestration.Obj(v)["kind"] != "snapshot" {
			t.Error("fresh HTTP cursor re-entered HTTP fallback loop")
		}
		return stop
	})
	if !errors.Is(err, stop) {
		t.Fatal(err)
	}
}

func TestShellResumeOriginalCodecAndReducer(t *testing.T) {
	s, cursor := shellResumeFixture(t)
	seedShellEvents(t, s, 65)
	httpSnapshot := shellHTTP(t, s, fmt.Sprint(cursor))
	if httpSnapshot["resumable"] == true {
		t.Fatal("expected authoritative HTTP snapshot")
	}
	latest := seedShellEvents(t, s, 65)
	var items []any
	stop := errors.New("caught up")
	err := s.orchestrationStream(context.Background(), "orchestration.subscribeShell", Object{"afterSequence": httpSnapshot["snapshotSequence"], "requestCompletionMarker": true}, func(item any) error {
		items = append(items, item)
		if orchestration.Obj(item)["kind"] == "synchronized" {
			return stop
		}
		return nil
	})
	if !errors.Is(err, stop) {
		t.Fatal(err)
	}
	fixture := Object{"httpSnapshot": httpSnapshot, "items": items, "latest": latest, "title": fmt.Sprintf("revision-%d", latest)}
	raw, err := json.Marshal(fixture)
	if err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(t.TempDir(), "shell-resume.json")
	if err = os.WriteFile(name, raw, 0600); err != nil {
		t.Fatal(err)
	}
	_, file, _, _ := runtime.Caller(0)
	cmd := exec.Command("node", filepath.Join(filepath.Dir(file), "testdata", "shell-resume-oracle.mjs"), name)
	cmd.Dir = filepath.Clean(filepath.Join(filepath.Dir(file), "../../../clients/web"))
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("original shell codec/reducer: %v\n%.3000s", err, output)
	}
}

func TestThreadResumeIsNotLimitedByShellBudget(t *testing.T) {
	s, cursor := shellResumeFixture(t)
	seedShellEvents(t, s, 65)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	count := 0
	stop := errors.New("thread caught up")
	err := s.orchestrationStream(ctx, "orchestration.subscribeThread", Object{"threadId": "shell-thread", "afterSequence": float64(cursor), "httpSnapshotFallback": true, "requestCompletionMarker": true}, func(v any) error {
		item := orchestration.Obj(v)
		if item["kind"] == "synchronized" {
			return stop
		}
		if item["kind"] != "event" {
			t.Fatal("shell policy changed thread event stream")
		}
		count++
		return nil
	})
	if !errors.Is(err, stop) || count != 65 {
		t.Fatalf("thread events=%d err=%v", count, err)
	}
}
