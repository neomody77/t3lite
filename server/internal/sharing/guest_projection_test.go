package sharing

import (
	"strings"
	"testing"
)

func TestGuestPendingShellAndApprovedContext(t *testing.T) {
	f := fixture(t)
	share, firstCookie := f.join(t, "thread-one", "Alex")
	id := shareID(share)
	token := strings.SplitN(text(share["url"]), "#", 2)[1]
	asInt := func(v any) (int, bool) {
		switch n := v.(type) {
		case int:
			return n, true
		case float64:
			return int(n), float64(int(n)) == n
		default:
			return 0, false
		}
	}
	checkCount := func(want int) {
		t.Helper()
		live, err := f.s.cfg.Engine.ThreadShell(f.owner, "thread-one")
		if got, ok := asInt(live["pendingGuestMessageCount"]); err != nil || !ok || got != want {
			t.Errorf("live count = %v (%T), want %d, err %v", live["pendingGuestMessageCount"], live["pendingGuestMessageCount"], want, err)
		}
		shell, err := f.s.cfg.Engine.Shell(f.owner)
		if err != nil {
			t.Fatal(err)
		}
		threads := shell["threads"].([]Object)
		if len(threads) != 2 {
			t.Fatalf("got %d threads", len(threads))
		}
		for _, thread := range threads {
			expected := 0
			if thread["id"] == "thread-one" {
				expected = want
			}
			if got, ok := asInt(thread["pendingGuestMessageCount"]); !ok || got != expected {
				t.Errorf("snapshot %v count = %v (%T), want %d", thread["id"], thread["pendingGuestMessageCount"], thread["pendingGuestMessageCount"], expected)
			}
		}
	}
	checkCount(0)
	names := []string{"Alex", "Blair", "Alex"}
	for _, name := range names {
		cookie, _, err := f.a.RedeemGuest(f.owner, token, name)
		if err != nil {
			t.Fatal(err)
		}
		session, err := f.a.VerifyGuestSession(f.owner, cookie)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.s.submit(f.owner, session, id, "same words", nil); err != nil {
			t.Fatal(err)
		}
	}
	checkCount(3)
	pending := arr(obj(obj(f.projection(t, "thread-one")["thread"])["guestShare"])["messages"])
	for i, m := range pending {
		mid := text(obj(m)["id"])
		cmd := Object{"type": "message.dispatch", "threadId": "thread-one", "commandId": "approve-" + mid, "messageId": "owner-" + mid, "guestMessageId": mid}
		if _, err := f.s.DispatchCommand(f.owner, cmd); err != nil {
			t.Fatal(err)
		}
		checkCount(2 - i)
	}
	w := f.call("POST", "/api/guest/messages?share="+id, `{"shareId":"`+id+`","text":"dismiss me"}`, firstCookie)
	if w.Code != 204 {
		t.Fatalf("submit returned %d", w.Code)
	}
	checkCount(1)
	messages := arr(obj(obj(f.projection(t, "thread-one")["thread"])["guestShare"])["messages"])
	if _, err := f.s.DispatchCommand(f.owner, Object{"type": "thread.guest-message.dismiss", "commandId": "dismiss", "threadId": "thread-one", "guestMessageId": obj(messages[len(messages)-1])["id"]}); err != nil {
		t.Fatal(err)
	}
	checkCount(0)
	p := f.projection(t, "thread-one")
	session, err := f.a.VerifyGuestSession(f.owner, firstCookie.Value)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := f.s.openingSnapshot(p, 0, session)
	transcripts := map[string][]any{
		"messages":       arr(p["messages"]),
		"turnItems":      arr(p["turnItems"]),
		"guest snapshot": snapshotItems(obj(snapshot["projection"])),
	}
	for key, rows := range transcripts {
		if len(rows) != len(names) {
			t.Fatalf("%s has %d rows", key, len(rows))
		}
		for i, row := range rows {
			ctx := obj(obj(row)["context"])
			guest := obj(ctx["guest"])
			if ctx["version"] != float64(1) || ctx["records"] == nil || guest["guestMessageId"] != obj(pending[i])["id"] || guest["shareId"] != id || guest["name"] != names[i] || guest["text"] != "same words" {
				t.Errorf("%s row %d context = %v", key, i, ctx)
			}
		}
	}
}
