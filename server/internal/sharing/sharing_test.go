package sharing

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"t3lite.local/server/internal/assets"
	"t3lite.local/server/internal/auth"
	"t3lite.local/server/internal/orchestration"
	"t3lite.local/server/internal/store"
)

type setup struct {
	s     *Service
	st    *store.Store
	a     *auth.Service
	mux   *http.ServeMux
	owner context.Context
	root  string
}

func fixture(t *testing.T) *setup {
	t.Helper()
	root := t.TempDir()
	st, e := store.Open(root)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { st.Close() })
	engine := orchestration.New(st)
	ctx := context.Background()
	workspace := t.TempDir()
	if _, e = engine.MutateProject(ctx, Object{"type": "project.create", "commandId": "project", "projectId": "p", "title": "Project", "workspaceRoot": workspace}); e != nil {
		t.Fatal(e)
	}
	for _, id := range []string{"thread-one", "thread-two"} {
		if _, e = engine.Dispatch(ctx, Object{"type": "thread.create", "commandId": id, "threadId": id, "projectId": "p", "title": "Thread " + id, "modelSelection": Object{"instanceId": "codex", "model": "fixture"}}); e != nil {
			t.Fatal(e)
		}
	}
	s, e := New(Config{BaseDir: root, PublicURL: "https://guests.example.test", Engine: engine, Settings: func() Object { return Object{"guestSharingEnabled": true} }})
	if e != nil {
		t.Fatal(e)
	}
	a, e := auth.New(auth.Config{BaseDir: root, EnvironmentID: "fixture", BaseURL: "http://example.test", Host: "0.0.0.0", Guest: s})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { a.Close() })
	s.Auth = a
	s.Assets, e = assets.New(assets.Config{BaseDir: root, Engine: engine, Auth: a})
	if e != nil {
		t.Fatal(e)
	}
	issued, e := a.Issue(auth.IssueInput{Subject: "cli", Scopes: auth.StandardScopes()})
	if e != nil {
		t.Fatal(e)
	}
	r := httptest.NewRequest("GET", "http://example.test", nil)
	r.Header.Set("Authorization", "Bearer "+issued.Token)
	session, e := a.Authenticate(r)
	if e != nil {
		t.Fatal(e)
	}
	mux := http.NewServeMux()
	a.Register(mux)
	s.Assets.Register(mux)
	s.Register(mux)
	return &setup{s: s, st: st, a: a, mux: mux, owner: auth.WithSession(context.Background(), session), root: root}
}
func (f *setup) join(t *testing.T, threadID, name string) (Object, *http.Cookie) {
	t.Helper()
	result, e := f.s.Dispatch(f.owner, "guestShare.create", Object{"threadId": threadID})
	if e != nil {
		t.Fatal(e)
	}
	share := obj(result)
	token := strings.SplitN(text(share["url"]), "#", 2)[1]
	session, id, e := f.a.RedeemGuest(context.Background(), token, name)
	if e != nil {
		t.Fatal(e)
	}
	return share, &http.Cookie{Name: "t3_guest_" + id, Value: session}
}
func (f *setup) call(method, path, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://example.test"+path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if cookie != nil {
		r.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	f.mux.ServeHTTP(w, r)
	return w
}
func oracle(t *testing.T, fixtures []Object) {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	dir := filepath.Join(filepath.Dir(file), "../../../packages/contracts")
	data, e := json.Marshal(fixtures)
	if e != nil {
		t.Fatal(e)
	}
	script := `import * as C from './src/index.ts'; import * as S from 'effect/Schema'; for(const f of JSON.parse(process.argv[1])) { const schema=f.method?C.WsRpcGroup.requests.get(f.method).successSchema:C[f.schema]; if(!schema) throw Error('missing schema '+f.schema); S.decodeUnknownSync(S.toCodecJson(schema))(f.value); }`
	cmd := exec.Command("node", "--input-type=module", "-e", script, string(data))
	cmd.Dir = dir
	output, e := cmd.CombinedOutput()
	if e != nil {
		if len(output) > 4000 {
			output = output[:4000]
		}
		t.Fatalf("Effect contract decoding failed: %v\n%s", e, output)
	}
}
func parse(t *testing.T, w *httptest.ResponseRecorder) Object {
	t.Helper()
	var out Object
	if e := json.Unmarshal(w.Body.Bytes(), &out); e != nil {
		t.Fatalf("invalid JSON %d %q", w.Code, w.Body.String())
	}
	return out
}
func shareID(share Object) string { return text(obj(share["share"])["id"]) }
func (f *setup) projection(t *testing.T, threadID string) Object {
	t.Helper()
	snap, e := f.s.cfg.Engine.GetThread(context.Background(), threadID)
	if e != nil {
		t.Fatal(e)
	}
	return obj(snap["projection"])
}
func (f *setup) change(t *testing.T, threadID string, fn func(Object)) {
	t.Helper()
	_, e := f.st.Update(context.Background(), "", nil, func(tx *store.Tx) (any, error) {
		p, e := tx.Get("thread", threadID)
		if e != nil {
			return nil, e
		}
		fn(p)
		if e = tx.Put("thread", threadID, p); e != nil {
			return nil, e
		}
		return nil, emit(tx, threadID, "thread.guest-share-updated", obj(p["thread"]))
	})
	if e != nil {
		t.Fatal(e)
	}
}

func TestGuestCreationIsolationPendingAndOwnerSend(t *testing.T) {
	f := fixture(t)
	share, cookie := f.join(t, "thread-one", "Guest One")
	id := shareID(share)
	oracle(t, []Object{{"method": "guestShare.create", "value": share}})
	second, otherCookie := f.join(t, "thread-two", "Guest Two")
	otherID := shareID(second)
	for _, path := range []string{"/api/guest/session?share=" + otherID, "/api/guest/item?share=" + otherID + "&item=x"} {
		if w := f.call("GET", path, "", cookie); w.Code != 403 {
			t.Fatalf("cross share accepted %s %d", path, w.Code)
		}
	}
	stolen := *cookie
	stolen.Name = otherCookie.Name
	if w := f.call("GET", "/api/guest/session?share="+otherID, "", &stolen); w.Code != 409 && w.Code != 403 {
		t.Fatalf("renamed cookie accepted %d", w.Code)
	}
	if w := f.call("POST", "/api/guest/messages?share="+id, `{"shareId":"`+otherID+`","text":"wrong share"}`, cookie); w.Code != 409 {
		t.Fatalf("stale submission %d", w.Code)
	}
	for i := 0; i < 3; i++ {
		w := f.call("POST", "/api/guest/messages?share="+id, `{"shareId":"`+id+`","text":"/dangerous"}`, cookie)
		if w.Code != 204 || w.Body.Len() != 0 {
			t.Fatalf("submit %d %s", w.Code, w.Body.String())
		}
	}
	if w := f.call("POST", "/api/guest/messages?share="+id, `{"shareId":"`+id+`","text":"fourth"}`, cookie); w.Code != 409 {
		t.Fatalf("pending limit %d", w.Code)
	}
	if _, e := f.s.Create(context.Background(), "thread-one"); e == nil {
		t.Fatal("replaced share with pending messages")
	}
	p := f.projection(t, "thread-one")
	messages := arr(obj(obj(p["thread"])["guestShare"])["messages"])
	mid := text(obj(messages[0])["id"])
	cmd := Object{"type": "message.dispatch", "commandId": "send-guest", "threadId": "thread-one", "messageId": "owner-message", "guestMessageId": mid, "text": "tampered owner text", "attachments": []any{}, "dispatchMode": Object{"type": "start_immediately"}}
	result, e := f.s.DispatchCommand(f.owner, cmd)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.s.DispatchCommand(f.owner, cmd); e != nil {
		t.Fatalf("receipt replay failed %v", e)
	}
	cmd2 := Object{}
	for k, v := range cmd {
		cmd2[k] = v
	}
	cmd2["commandId"] = "send-twice"
	cmd2["messageId"] = "owner-message-2"
	if _, e = f.s.DispatchCommand(f.owner, cmd2); e == nil {
		t.Fatal("guest message sent twice")
	}
	p = f.projection(t, "thread-one")
	msgs := arr(p["messages"])
	if len(msgs) != 1 || !strings.HasPrefix(text(obj(msgs[0])["text"]), "Message from guest Guest One, sent by the owner:\n\n/dangerous") {
		t.Fatalf("incorrect attribution %v", msgs)
	}
	effects, e := f.st.Effects(context.Background())
	if e != nil || len(effects) != 1 {
		t.Fatalf("send effects %d %v", len(effects), e)
	}
	oracle(t, []Object{{"schema": "OrchestrationV2ThreadProjection", "value": p}, {"method": "orchestration.dispatchCommand", "value": result}})
	r := httptest.NewRequest("GET", "http://example.test/api/auth/session", nil)
	r.Header.Set("Authorization", "Bearer "+cookie.Value)
	if _, e = f.a.Authenticate(r); e == nil {
		t.Fatal("guest credential became environment principal")
	}
}
func TestGuestShareClosureExpiryArchiveAndPublicHost(t *testing.T) {
	for _, kind := range []string{"close", "expiry", "archive", "host", "disabled"} {
		t.Run(kind, func(t *testing.T) {
			f := fixture(t)
			share, cookie := f.join(t, "thread-one", "Guest")
			id := shareID(share)
			switch kind {
			case "close":
				closed, e := f.s.DispatchCommand(f.owner, Object{"type": "thread.guest-share.close", "commandId": "close", "threadId": "thread-one"})
				if e != nil {
					t.Fatal(e)
				}
				again, e := f.s.DispatchCommand(f.owner, Object{"type": "thread.guest-share.close", "commandId": "close-again", "threadId": "thread-one"})
				if e != nil || num(obj(again)["sequence"]) != num(obj(closed)["sequence"]) {
					t.Fatalf("closing absent share changed sequence: %v -> %v (%v)", closed, again, e)
				}
			case "expiry":
				f.change(t, "thread-one", func(p Object) {
					obj(obj(p["thread"])["guestShare"])["expiresAt"] = time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano)
				})
			case "archive":
				f.change(t, "thread-one", func(p Object) { obj(p["thread"])["archivedAt"] = now() })
			case "host":
				f.s.cfg.PublicURL = "https://replacement.example.test"
			case "disabled":
				f.s.cfg.Settings = func() Object { return Object{"guestSharingEnabled": false} }
			}
			if w := f.call("GET", "/api/guest/session?share="+id, "", cookie); w.Code != 403 {
				t.Fatalf("revoked %s still valid %d", kind, w.Code)
			}
			if w := f.call("POST", "/api/guest/messages?share="+id, `{"shareId":"`+id+`","text":"x"}`, cookie); w.Code != 403 {
				t.Fatalf("revoked submission %d", w.Code)
			}
		})
	}
}
func readEvent(t *testing.T, r *bufio.Reader) Object {
	t.Helper()
	for {
		line, e := r.ReadString('\n')
		if e != nil {
			t.Fatal(e)
		}
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var event Object
		if e = json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &event); e != nil {
			t.Fatal(e)
		}
		return event
	}
}
func TestGuestSSESnapshotFilteredUpdatesAndImmediateEnd(t *testing.T) {
	f := fixture(t)
	share, cookie := f.join(t, "thread-one", "Guest")
	id := shareID(share)
	server := httptest.NewServer(f.mux)
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r, _ := http.NewRequestWithContext(ctx, "GET", server.URL+"/api/guest/stream?share="+id, nil)
	r.AddCookie(cookie)
	resp, e := server.Client().Do(r)
	if e != nil {
		t.Fatal(e)
	}
	defer resp.Body.Close()
	reader := bufio.NewReader(resp.Body)
	view := readEvent(t, reader)
	snapshot := readEvent(t, reader)
	if view["type"] != "view" || obj(snapshot["item"])["kind"] != "snapshot" {
		t.Fatalf("incorrect opening %v %v", view, snapshot)
	}
	if _, e = f.s.cfg.Engine.Dispatch(context.Background(), Object{"type": "thread.metadata.update", "commandId": "other-thread", "threadId": "thread-two", "title": "Private other"}); e != nil {
		t.Fatal(e)
	}
	if w := f.call("POST", "/api/guest/messages?share="+id, `{"shareId":"`+id+`","text":"proposal"}`, cookie); w.Code != 204 {
		t.Fatal(w.Code)
	}
	update := readEvent(t, reader)
	if obj(obj(update["item"])["event"])["threadId"] != "thread-one" {
		t.Fatalf("other thread leaked %v", update)
	}
	updatedView := readEvent(t, reader)
	if updatedView["type"] != "view" {
		t.Fatal(updatedView)
	}
	if _, e = f.s.DispatchCommand(f.owner, Object{"type": "thread.guest-share.close", "commandId": "close", "threadId": "thread-one"}); e != nil {
		t.Fatal(e)
	}
	ended := readEvent(t, reader)
	if ended["type"] != "ended" {
		t.Fatalf("did not end %v", ended)
	}
	oracle(t, []Object{{"schema": "GuestStreamEvent", "value": view}, {"schema": "GuestStreamEvent", "value": snapshot}, {"schema": "GuestStreamEvent", "value": update}, {"schema": "GuestStreamEvent", "value": updatedView}, {"schema": "GuestStreamEvent", "value": ended}})
}
func item(index int, kind string) Object {
	stamp := now()
	return Object{"id": fmt.Sprintf("item-%d", index), "threadId": "thread-one", "runId": nil, "nodeId": nil, "providerThreadId": nil, "providerTurnId": nil, "nativeItemRef": nil, "parentItemId": nil, "ordinal": index, "status": "completed", "title": nil, "startedAt": stamp, "completedAt": stamp, "updatedAt": stamp, "type": kind, "messageId": fmt.Sprintf("message-%d", index), "text": "reply", "streaming": false}
}
func TestGuestLegacyMessageContext(t *testing.T) {
	f := fixture(t)
	_, cookie := f.join(t, "thread-one", "Guest")
	session, err := f.a.VerifyGuestSession(context.Background(), cookie.Value)
	if err != nil {
		t.Fatal(err)
	}
	f.change(t, "thread-one", func(p Object) {
		p["messages"] = []any{Object{"id": "m", "threadId": "thread-one", "role": "user", "context": Object{"version": 1, "records": []any{}}}}
		p["turnItems"] = []any{Object{"id": "item:m", "type": "user_message", "messageId": "m", "threadId": "thread-one"}}
	})
	p, seq, err := f.s.projection(context.Background(), session)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := f.s.openingSnapshot(p, seq, session)
	if findItem(obj(snapshot["projection"]), "item:m")["context"] == nil {
		t.Fatal("guest snapshot dropped message context")
	}
}

func TestGuestHistoryItemScrubbingAndCursorBinding(t *testing.T) {
	f := fixture(t)
	share, cookie := f.join(t, "thread-one", "Guest")
	id := shareID(share)
	other, otherCookie := f.join(t, "thread-two", "Other")
	otherID := shareID(other)
	f.change(t, "thread-one", func(p Object) {
		items := []any{}
		for i := 0; i < 130; i++ {
			items = append(items, item(i, "assistant_message"))
		}
		change := item(130, "file_change")
		change["fileName"] = "private.txt"
		change["diffStr"] = "PRIVATE"
		change["oldStr"] = "PRIVATE"
		change["newStr"] = "PRIVATE"
		items = append(items, change)
		p["turnItems"] = items
		p["visibleTurnItems"] = []any{}
	})
	session, e := f.a.VerifyGuestSession(context.Background(), cookie.Value)
	if e != nil {
		t.Fatal(e)
	}
	p := f.projection(t, "thread-one")
	snapshot := f.s.openingSnapshot(p, 10, session)
	cursor := text(snapshot["historyCursor"])
	if cursor == "" || snapshot["hasMoreHistory"] != true {
		t.Fatal("no bounded snapshot cursor")
	}
	w := f.call("GET", "/api/guest/history?share="+id+"&cursor="+url.QueryEscape(cursor), "", cookie)
	if w.Code != 200 {
		t.Fatalf("history %d %s", w.Code, w.Body.String())
	}
	page := parse(t, w)
	if len(arr(page["items"])) != 31 || page["hasMoreHistory"] != false {
		t.Fatalf("history page %v", page)
	}
	for _, path := range []string{"/api/guest/history?share=" + otherID + "&cursor=" + url.QueryEscape(cursor), "/api/guest/history?share=" + id + "&cursor=tampered"} {
		c := cookie
		if strings.Contains(path, otherID) {
			c = otherCookie
		}
		if w = f.call("GET", path, "", c); w.Code != 403 {
			t.Fatalf("cross/tampered cursor %d", w.Code)
		}
	}
	w = f.call("GET", "/api/guest/item?share="+id+"&item=item-130", "", cookie)
	if w.Code != 200 || strings.Contains(w.Body.String(), "PRIVATE") {
		t.Fatalf("file text leaked %d %s", w.Code, w.Body.String())
	}
	detail := parse(t, w)
	if w = f.call("GET", "/api/guest/item?share="+otherID+"&item=item-130", "", otherCookie); w.Code != 403 {
		t.Fatalf("cross thread item accepted %d", w.Code)
	}
	oracle(t, []Object{{"schema": "OrchestrationV2ThreadStreamItem", "value": snapshot}, {"schema": "OrchestrationV2ThreadHistoryPage", "value": page}, {"schema": "OrchestrationV2GetTurnItemResult", "value": detail}})
}
func (f *setup) submitAttachment(t *testing.T, id string, cookie *http.Cookie) Object {
	t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	if e := form.WriteField("shareId", id); e != nil {
		t.Fatal(e)
	}
	if e := form.WriteField("text", ""); e != nil {
		t.Fatal(e)
	}
	part, e := form.CreateFormFile("file", "note.txt")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = io.WriteString(part, "guest note"); e != nil {
		t.Fatal(e)
	}
	form.Close()
	r := httptest.NewRequest("POST", "http://example.test/api/guest/messages?share="+id, &body)
	r.Header.Set("Content-Type", form.FormDataContentType())
	r.AddCookie(cookie)
	w := httptest.NewRecorder()
	f.mux.ServeHTTP(w, r)
	if w.Code != 204 {
		t.Fatalf("multipart %d %s", w.Code, w.Body.String())
	}
	p := f.projection(t, "thread-one")
	messages := arr(obj(obj(p["thread"])["guestShare"])["messages"])
	return obj(messages[len(messages)-1])
}

func TestGuestAttributionRequiresOwnerApproval(t *testing.T) {
	f := fixture(t)
	share, cookie := f.join(t, "thread-one", "Guest")
	id := shareID(share)
	message := f.submitAttachment(t, id, cookie)
	guest := Object{"guestMessageId": message["id"], "shareId": id, "name": "Guest", "text": ""}
	if _, err := f.s.cfg.Engine.Dispatch(f.owner, Object{
		"type": "message.dispatch", "commandId": "forge", "threadId": "thread-one", "messageId": "forged", "text": "hello",
		"context": Object{"version": 1, "records": []any{}, "guest": guest},
	}); err == nil {
		t.Fatal("ordinary dispatch accepted guest attribution")
	}
}

func TestGuestQueuedCancellation(t *testing.T) {
	for _, tc := range []struct{ name, want string }{
		{"approved", "dismissed"},
		{"replaced", "sent"},
		{"pending", "pending"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := fixture(t)
			share, cookie := f.join(t, "thread-one", "Guest")
			id := shareID(share)
			message := f.submitAttachment(t, id, cookie)
			engine := f.s.cfg.Engine
			if _, err := f.s.DispatchCommand(f.owner, Object{"type": "message.dispatch", "commandId": "send", "threadId": "thread-one", "messageId": "owner", "guestMessageId": message["id"]}); err != nil {
				t.Fatal(err)
			}
			p := f.projection(t, "thread-one")
			run := obj(arr(p["runs"])[0])
			switch tc.name {
			case "replaced":
				// Even a matching proposal ID on a different share is not this send.
				f.change(t, "thread-one", func(p Object) { obj(obj(p["thread"])["guestShare"])["id"] = "replacement" })
			case "pending":
				f.change(t, "thread-one", func(p Object) {
					proposal := obj(arr(obj(obj(p["thread"])["guestShare"])["messages"])[0])
					proposal["status"] = "pending"
					delete(proposal, "attachments")
				})
			}
			if _, err := engine.Dispatch(f.owner, Object{"type": "queued-run.cancel", "commandId": "cancel", "threadId": "thread-one", "runId": run["id"]}); err != nil {
				t.Fatal(err)
			}
			p = f.projection(t, "thread-one")
			proposal := obj(arr(obj(obj(p["thread"])["guestShare"])["messages"])[0])
			if proposal["status"] != tc.want {
				t.Fatalf("guest status %v, want %s", proposal["status"], tc.want)
			}
			if _, err := f.s.DispatchCommand(f.owner, Object{"type": "thread.guest-share.close", "commandId": "close", "threadId": "thread-one"}); err != nil {
				t.Fatal(err)
			}
			if _, err := f.s.Assets.AttachmentPath(text(obj(arr(message["attachments"])[0])["id"])); err != nil {
				t.Fatalf("lost attachment retained by owner history: %v", err)
			}
		})
	}
}

func TestGuestArchiveDeleteCleanup(t *testing.T) {
	for _, kind := range []string{"thread.archive", "thread.delete"} {
		t.Run(kind, func(t *testing.T) {
			f := fixture(t)
			share, cookie := f.join(t, "thread-one", "Guest")
			id := shareID(share)
			message := f.submitAttachment(t, id, cookie)
			aid := text(obj(arr(message["attachments"])[0])["id"])
			if _, err := f.s.cfg.Engine.Dispatch(f.owner, Object{"type": kind, "commandId": kind, "threadId": "thread-one"}); err != nil {
				t.Fatal(err)
			}
			if obj(f.projection(t, "thread-one")["thread"])["guestShare"] != nil {
				t.Fatal("share survived")
			}
			if _, err := f.s.Assets.AttachmentPath(aid); !os.IsNotExist(err) {
				t.Fatalf("pending attachment survived: %v", err)
			}
			if kind == "thread.archive" {
				if _, err := f.s.cfg.Engine.Dispatch(f.owner, Object{"type": "thread.unarchive", "commandId": "restore", "threadId": "thread-one"}); err != nil {
					t.Fatal(err)
				}
			}
			if w := f.call("GET", "/api/guest/session?share="+id, "", cookie); w.Code != 403 {
				t.Fatalf("revoked guest session returned %d", w.Code)
			}
		})
	}
}

func TestGuestMultipartAttachmentAndDismissCleanup(t *testing.T) {
	f := fixture(t)
	share, cookie := f.join(t, "thread-one", "Guest")
	id := shareID(share)
	message := f.submitAttachment(t, id, cookie)
	attachment := obj(arr(message["attachments"])[0])
	aid := text(attachment["id"])
	w := f.call("GET", "/api/guest/attachment?share="+id+"&id="+aid, "", cookie)
	if w.Code != 200 || w.Body.String() != "guest note" || !strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("attachment %d %v %s", w.Code, w.Header(), w.Body.String())
	}
	if _, e := f.s.DispatchCommand(f.owner, Object{"type": "thread.guest-message.dismiss", "commandId": "dismiss", "threadId": "thread-one", "guestMessageId": message["id"]}); e != nil {
		t.Fatal(e)
	}
	if _, e := f.s.Assets.AttachmentPath(aid); !os.IsNotExist(e) {
		t.Fatalf("dismiss left bytes %v", e)
	}
	if w = f.call("GET", "/api/guest/attachment?share="+id+"&id="+aid, "", cookie); w.Code != 403 {
		t.Fatalf("dismissed file visible %d", w.Code)
	}
}
func TestConcurrentGuestSendOnlyOnce(t *testing.T) {
	f := fixture(t)
	share, cookie := f.join(t, "thread-one", "Guest")
	id := shareID(share)
	if w := f.call("POST", "/api/guest/messages?share="+id, `{"shareId":"`+id+`","text":"once"}`, cookie); w.Code != 204 {
		t.Fatal(w.Code)
	}
	p := f.projection(t, "thread-one")
	mid := obj(arr(obj(obj(p["thread"])["guestShare"])["messages"])[0])["id"]
	var wg sync.WaitGroup
	results := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, e := f.s.DispatchCommand(f.owner, Object{"type": "message.dispatch", "commandId": fmt.Sprintf("send-%d", i), "messageId": fmt.Sprintf("m-%d", i), "threadId": "thread-one", "guestMessageId": mid, "text": "", "attachments": []any{}})
			results <- e
		}(i)
	}
	wg.Wait()
	close(results)
	success := 0
	for e := range results {
		if e == nil {
			success++
		}
	}
	if success != 1 {
		t.Fatalf("concurrent sends succeeded %d times", success)
	}
}
