package orchestration

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"t3lite.local/server/internal/store"
)

func seedFastSyncThread(t *testing.T, eng *Engine, id, title string, extra Object) {
	t.Helper()
	ctx := context.Background()
	thread := Object{
		"id":                 id,
		"title":              title,
		"projectId":          "proj-1",
		"providerInstanceId": "inst-1",
		"modelSelection":     Object{"instanceId": "inst-1", "model": "gpt-5"},
		"createdAt":          "2026-01-01T00:00:00Z",
		"updatedAt":          "2026-01-01T00:00:00Z",
	}
	for k, v := range extra {
		thread[k] = v
	}
	proj := Object{
		"thread": thread,
		"runs":   []any{},
		"messages": []any{
			Object{
				"id":        "msg-" + id,
				"threadId":  id,
				"role":      "user",
				"text":      "hello " + title,
				"createdAt": "2026-01-01T00:00:00Z",
			},
		},
		"turnItems": []any{
			Object{
				"id":          "item-1-" + id,
				"threadId":    id,
				"type":        "user_message",
				"inputIntent": "turn_start",
				"createdBy":   "user",
				"messageId":   "msg-" + id,
				"text":        "turn 1 " + title,
				"createdAt":   "2026-01-01T00:00:00Z",
			},
			Object{
				"id":          "item-2-" + id,
				"threadId":    id,
				"type":        "user_message",
				"inputIntent": "turn_start",
				"createdBy":   "user",
				"messageId":   "msg-2-" + id,
				"text":        "turn 2 " + title,
				"createdAt":   "2026-01-01T00:01:00Z",
			},
		},
	}
	RebuildVisibleTurnItems(proj)
	if _, err := eng.Store.Update(ctx, "", nil, func(tx *store.Tx) (any, error) {
		if err := tx.Put("thread", id, proj); err != nil {
			return nil, err
		}
		_, err := tx.Emit(id, "domain", Object{"type": "thread.updated", "threadId": id})
		return nil, err
	}); err != nil {
		t.Fatalf("seed thread %s: %v", id, err)
	}
}

func TestFastSyncPrefetchBudget(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	eng := New(st)
	for _, large := range []bool{false, true, false} {
		extra := Object{}
		if large {
			extra["fixturePadding"] = strings.Repeat("x", maxPrefetchProjectionBytes)
		}
		seedFastSyncThread(t, eng, "growing", "Growing", extra)
		row, err := eng.ThreadShell(t.Context(), "growing")
		if err != nil || row["allowDetailPrefetch"] != !large {
			t.Fatalf("large=%v, prefetch=%v, err=%v", large, row["allowDetailPrefetch"], err)
		}
	}
}

func TestFastSyncThreadShellAndTitles(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	eng := New(st)
	ctx := context.Background()

	seedFastSyncThread(t, eng, "t1", "First", nil)
	seedFastSyncThread(t, eng, "t2", "Second", Object{"archivedAt": "2026-01-02T00:00:00Z"})

	sh1, err := eng.ThreadShell(ctx, "t1")
	if err != nil {
		t.Fatalf("ThreadShell t1: %v", err)
	}
	if Text(sh1["title"]) != "First" || sh1["archivedAt"] != nil || sh1["deletedAt"] != nil {
		t.Fatalf("unexpected shell t1: %#v", sh1)
	}

	sh2, err := eng.ThreadShell(ctx, "t2")
	if err != nil {
		t.Fatalf("ThreadShell t2: %v", err)
	}
	if Text(sh2["archivedAt"]) != "2026-01-02T00:00:00Z" {
		t.Fatalf("expected archivedAt on t2, got %#v", sh2)
	}

	titles, err := eng.ThreadTitles(ctx, []any{"t1", "t2", "missing"})
	if err != nil {
		t.Fatalf("ThreadTitles: %v", err)
	}
	if Text(titles["t1"]) != "First" || Text(titles["t2"]) != "Second" || titles["missing"] != nil {
		t.Fatalf("unexpected titles: %#v", titles)
	}

	exists, err := eng.ThreadExists(ctx, "t1")
	if err != nil || !exists {
		t.Fatalf("expected t1 to exist, got exists=%v err=%v", exists, err)
	}
	exists, err = eng.ThreadExists(ctx, "missing")
	if err != nil || exists {
		t.Fatalf("expected missing not to exist, got exists=%v err=%v", exists, err)
	}

	// Update title and verify thread_shell reflects it immediately.
	seedFastSyncThread(t, eng, "t1", "First Updated", nil)
	sh1, err = eng.ThreadShell(ctx, "t1")
	if err != nil || Text(sh1["title"]) != "First Updated" {
		t.Fatalf("expected updated shell title, got %#v err=%v", sh1, err)
	}
	titles, err = eng.ThreadTitles(ctx, []any{"t1"})
	if err != nil || Text(titles["t1"]) != "First Updated" {
		t.Fatalf("expected updated title, got %#v err=%v", titles, err)
	}
}

func TestFastSyncBoundedCacheSequenceInvalidationAndDelete(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	eng := New(st)
	ctx := context.Background()

	seedFastSyncThread(t, eng, "t1", "Alpha", nil)
	opts := BoundedThreadOptions{MaxUserTurns: 1, MaxEncodedBytes: 262144, DeferWork: true}

	first, err := eng.GetBoundedThread(ctx, "t1", opts)
	if err != nil {
		t.Fatalf("first GetBoundedThread: %v", err)
	}
	seq1 := int64(integer(first["snapshotSequence"]))
	cur1 := Text(first["historyCursor"])
	if cur1 == "" {
		t.Fatal("expected non-empty historyCursor")
	}

	// Mutate another thread to advance global event sequence without touching t1.
	seedFastSyncThread(t, eng, "t2", "Beta", nil)

	streamItem, seq2, err := eng.GetThreadStreamSnapshot(ctx, "t1", true, opts)
	if err != nil {
		t.Fatalf("GetThreadStreamSnapshot cached: %v", err)
	}
	if seq2 <= seq1 {
		t.Fatalf("expected sequence to advance from %d, got %d", seq1, seq2)
	}
	if Text(streamItem["kind"]) != "snapshot" || int64(integer(streamItem["snapshotSequence"])) != seq2 {
		t.Fatalf("unexpected cached stream envelope: kind=%v seq=%v want=%d", streamItem["kind"], streamItem["snapshotSequence"], seq2)
	}
	cur2 := Text(streamItem["historyCursor"])
	decoded2, err := DecodeHistoryCursor(cur2)
	if err != nil {
		t.Fatalf("decode reencoded cursor: %v", err)
	}
	if decoded2.Seq != seq2 {
		t.Fatalf("expected cursor seq %d, got %d", seq2, decoded2.Seq)
	}

	// Mutating t1 must invalidate its cached entry immediately.
	seedFastSyncThread(t, eng, "t1", "Alpha v2", nil)
	updated, err := eng.GetBoundedThread(ctx, "t1", opts)
	if err != nil {
		t.Fatalf("GetBoundedThread after update: %v", err)
	}
	if _, hasKind := updated["kind"]; hasKind {
		t.Fatal("GetBoundedThread should not carry stream kind field")
	}
	if got := Text(Obj(Obj(updated["projection"])["thread"])["title"]); got != "Alpha v2" {
		t.Fatalf("expected invalidated title 'Alpha v2', got %q", got)
	}

	// Soft delete must return store.ErrNotFound even though revision cache existed.
	seedFastSyncThread(t, eng, "t1", "Alpha v2", Object{"deletedAt": "2026-01-03T00:00:00Z"})
	if _, err := eng.GetBoundedThread(ctx, "t1", opts); err != store.ErrNotFound {
		t.Fatalf("expected ErrNotFound after soft delete, got %v", err)
	}

	// Hard delete must also return store.ErrNotFound.
	seedFastSyncThread(t, eng, "t3", "Gamma", nil)
	if _, err := eng.GetBoundedThread(ctx, "t3", opts); err != nil {
		t.Fatalf("warm t3 cache: %v", err)
	}
	if _, err := st.Update(ctx, "", nil, func(tx *store.Tx) (any, error) {
		return nil, tx.Delete("thread", "t3")
	}); err != nil {
		t.Fatalf("hard delete t3: %v", err)
	}
	if _, err := eng.GetBoundedThread(ctx, "t3", opts); err != store.ErrNotFound {
		t.Fatalf("expected ErrNotFound after hard delete, got %v", err)
	}
}

func TestFastSyncSideChatIDsWithAndWithoutShell(t *testing.T) {
	ctx := context.Background()

	// Case 1: With thread_shell maintained by Engine.
	st1, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st1.Close()
	eng1 := New(st1)
	seedFastSyncThread(t, eng1, "parent", "Parent", nil)
	seedFastSyncThread(t, eng1, "child-1", "Child 1", Object{
		"lineage": Object{"sideChat": true, "parentThreadId": "parent"},
	})
	seedFastSyncThread(t, eng1, "child-deleted", "Child Deleted", Object{
		"lineage":   Object{"sideChat": true, "parentThreadId": "parent"},
		"deletedAt": "2026-01-02T00:00:00Z",
	})
	var ids1 []string
	if err := st1.View(ctx, func(tx *store.Tx) error {
		var e error
		ids1, e = tx.SideChatIDs("parent")
		return e
	}); err != nil {
		t.Fatal(err)
	}
	if len(ids1) != 1 || ids1[0] != "child-1" {
		t.Fatalf("expected [child-1] with thread_shell, got %#v", ids1)
	}

	// Case 2: Raw store without thread_shell writer (fallback path).
	st2, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	if _, err := st2.Update(ctx, "", nil, func(tx *store.Tx) (any, error) {
		return nil, tx.Put("thread", "child-raw", Object{
			"thread": Object{
				"id":      "child-raw",
				"lineage": Object{"sideChat": true, "parentThreadId": "parent"},
			},
		})
	}); err != nil {
		t.Fatal(err)
	}
	var ids2 []string
	if err := st2.View(ctx, func(tx *store.Tx) error {
		var e error
		ids2, e = tx.SideChatIDs("parent")
		return e
	}); err != nil {
		t.Fatal(err)
	}
	if len(ids2) != 1 || ids2[0] != "child-raw" {
		t.Fatalf("expected [child-raw] without thread_shell, got %#v", ids2)
	}
}

func TestBoundedOverlappingQueueHistory(t *testing.T) {
	start := make(chan struct{})
	e, ctx := fixtureEngine(t, func(ctx context.Context, r RunRequest, emit func(RunEvent) error) error {
		if r.Prompt == "old" {
			select {
			case <-start:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		if err := emit(RunEvent{Type: "text.delta", Data: Object{"delta": r.Prompt + " reply"}}); err != nil {
			return err
		}
		if r.Prompt == "live" {
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	})
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	wake, stop := e.Store.Subscribe()
	defer stop()
	for _, prompt := range []string{"old", "recent", "live"} {
		coreSend(t, e, ctx, prompt, prompt, false)
	}
	close(start)
	waitProjection(t, ctx, e, wake, func(p Object) bool {
		for _, v := range Arr(p["turnItems"]) {
			if Obj(v)["text"] == "live reply" {
				return true
			}
		}
		return false
	})
	for _, prompt := range []string{"next", "later"} {
		coreSend(t, e, ctx, prompt, prompt, false)
	}
	opts := BoundedThreadOptions{MaxUserTurns: 1, MaxEncodedBytes: 65536, DeferWork: true}
	for _, engine := range []*Engine{e, e, New(e.Store)} {
		item, _, err := engine.GetThreadStreamSnapshot(ctx, "thread", true, opts)
		if err != nil {
			t.Fatal(err)
		}
		seen := map[string]bool{}
		texts := func(rows []any) string {
			var words []string
			for _, v := range rows {
				row := Obj(v)
				id := Text(row["sourceItemId"])
				if seen[id] {
					t.Fatalf("duplicate %s", id)
				}
				seen[id] = true
				words = append(words, Text(Obj(row["item"])["text"]))
			}
			return strings.Join(words, "|")
		}
		if got := texts(Arr(Obj(item["projection"])["visibleTurnItems"])); got != "recent|recent reply|live|live reply|next|later" {
			t.Fatalf("unexpected window %q", got)
		}
		page, err := engine.GetThreadHistoryPage(ctx, "thread", ThreadHistoryOptions{Cursor: Text(item["historyCursor"]), View: "conversation", DeferWork: true})
		if err != nil {
			t.Fatal(err)
		}
		if got := texts(Arr(page["items"])); got != "old|old reply" || page["hasMoreHistory"] != false {
			t.Fatalf("unexpected history %q", got)
		}
	}
}

func TestBoundedActiveReplySurvivesQueueBudget(t *testing.T) {
	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	e := New(s)
	seedFastSyncThread(t, e, "busy", "busy", nil)
	const count = MaxRawTurns + 25
	answerID := strings.Repeat("a", 3200)
	_, err = s.Update(t.Context(), "", nil, func(tx *store.Tx) (any, error) {
		p, err := tx.Get("thread", "busy")
		if err != nil {
			return nil, err
		}
		runs := []any{Object{"id": "active", "status": "running", "ordinal": 1}}
		messages := []any{}
		items := []any{Object{"id": "prompt", "runId": "active", "type": "user_message", "threadId": "busy", "createdBy": "user", "inputIntent": "turn_start", "ordinal": 1}, Object{"id": answerID, "runId": "active", "type": "assistant_message", "threadId": "busy", "streaming": true, "status": "running", "text": "latest", "ordinal": 2}}
		for i := 0; i < count; i++ {
			id := fmt.Sprintf("q-%d", i)
			runs = append(runs, Object{"id": id, "status": "queued", "ordinal": i + 2, "queuePosition": count - i, "userMessageId": id})
			messages = append(messages, Object{"id": id, "runId": id, "threadId": "busy", "role": "user", "text": strings.Repeat("q", 512)})
			items = append(items, Object{"id": id, "runId": id, "type": "user_message", "threadId": "busy", "createdBy": "user", "inputIntent": "queued_turn", "messageId": id, "text": strings.Repeat("q", 512), "ordinal": i + 3})
		}
		p["runs"], p["turnItems"], p["messages"] = runs, items, messages
		RebuildVisibleTurnItems(p)
		return nil, tx.Put("thread", "busy", p)
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, budget := range []int{32768, 65536, MaxEncodedBytes} {
		got, err := e.GetBoundedThread(t.Context(), "busy", BoundedThreadOptions{MaxUserTurns: 1, MaxEncodedBytes: budget})
		if err != nil {
			t.Fatal(err)
		}
		if size := jsonByteLength(got); size > budget {
			t.Fatalf("queue snapshot %d exceeds %d", size, budget)
		}
		seen := map[string]bool{}
		collect := func(rows []any) {
			for _, r := range rows {
				id := Text(Obj(r)["sourceItemId"])
				if seen[id] {
					t.Fatalf("duplicate %s", id)
				}
				seen[id] = true
			}
		}
		collect(Arr(Obj(got["projection"])["visibleTurnItems"]))
		if !seen[answerID] || len(seen) > MaxRawTurns+1 || got["hasMoreHistory"] != true {
			t.Fatalf("budget=%d answer=%v count=%d", budget, seen[answerID], len(seen))
		}
		cursor := Text(got["historyCursor"])
		for cursor != "" {
			payload, err := DecodeHistoryCursor(cursor)
			if err != nil || payload.V != 2 || payload.Pinned == "" {
				t.Fatalf("missing v2 pin %v", err)
			}
			page, err := e.GetThreadHistoryPage(t.Context(), "busy", ThreadHistoryOptions{Cursor: cursor, View: "conversation"})
			if err != nil {
				t.Fatal(err)
			}
			rows := Arr(page["items"])
			if len(rows) == 0 {
				t.Fatal("empty page")
			}
			collect(rows)
			cursor = Text(page["nextCursor"])
		}
		if len(seen) != count+2 || !seen["prompt"] {
			t.Fatalf("received %d rows", len(seen))
		}
	}
}

func TestBoundedCursorVersionsAndQueueOrder(t *testing.T) {
	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	e := New(s)
	seedFastSyncThread(t, e, "v", "v", nil)
	item := func(id, run, kind string) Object {
		return Object{"id": id, "threadId": "v", "runId": run, "createdBy": "user", "inputIntent": "turn_start", "type": kind, "text": id}
	}
	ua, ub, aa, ab := item("A", "a", "user_message"), item("B", "b", "user_message"), item("ansA", "a", "assistant_message"), item("ansB", "b", "assistant_message")
	set := func(items ...any) {
		_, err := s.Update(t.Context(), "", nil, func(tx *store.Tx) (any, error) {
			p, err := tx.Get("thread", "v")
			if err != nil {
				return nil, err
			}
			p["turnItems"] = items
			p["messages"] = []any{}
			p["runs"] = []any{Object{"id": "a", "status": "completed"}, Object{"id": "b", "status": "completed"}}
			RebuildVisibleTurnItems(p)
			return nil, tx.Put("thread", "v", p)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	ids := func(rows []any) string {
		var out []string
		for _, r := range rows {
			out = append(out, Text(Obj(r)["sourceItemId"]))
		}
		return strings.Join(out, ",")
	}
	page := func(c, want string) {
		p, err := e.GetThreadHistoryPage(t.Context(), "v", ThreadHistoryOptions{Cursor: c, View: "conversation"})
		if err != nil {
			t.Fatal(err)
		}
		if got := ids(Arr(p["items"])); got != want {
			t.Fatalf("history %q want %q", got, want)
		}
	}
	set(ua, ub, aa)
	for anchor, want := range map[string]string{"B": "A", "ansA": "A,B"} {
		c, err := EncodeHistoryCursor(1, "v", anchor, 1, false)
		if err != nil {
			t.Fatal(err)
		}
		page(c, want)
	}
	for _, reverse := range []bool{false, true} {
		want, older := "B,ansB", "A,ansA"
		if reverse {
			set(ua, ub, ab, aa)
			want, older = older, want
		} else {
			set(ua, ub, aa, ab)
		}
		b, err := e.GetBoundedThread(t.Context(), "v", BoundedThreadOptions{MaxUserTurns: 1})
		if err != nil {
			t.Fatal(err)
		}
		if got := ids(Arr(Obj(b["projection"])["visibleTurnItems"])); got != want {
			t.Fatalf("window %q want %q", got, want)
		}
		c := Text(b["historyCursor"])
		decoded, err := DecodeHistoryCursor(c)
		if err != nil || decoded.V != 2 {
			t.Fatal("wrong version")
		}
		page(c, older)
	}
	uc, ac := item("C", "c", "user_message"), item("ansC", "c", "assistant_message")
	set(ua, ub, uc, aa)
	before, err := e.GetBoundedThread(t.Context(), "v", BoundedThreadOptions{MaxUserTurns: 1})
	if err != nil {
		t.Fatal(err)
	}
	if got := ids(Arr(Obj(before["projection"])["visibleTurnItems"])); got != "C" {
		t.Fatalf("unexpected anchor %q", got)
	}
	set(ua, ub, uc, aa, ac, ab)
	page(Text(before["historyCursor"]), "A,ansA,B")
	long := strings.Repeat("b", 4000)
	ub["id"] = long
	set(ua, ub, aa, ab)
	b, err := e.GetBoundedThread(t.Context(), "v", BoundedThreadOptions{MaxUserTurns: 1})
	if err != nil {
		t.Fatal(err)
	}
	c := Text(b["historyCursor"])
	if len(c) > MaxCursorLength {
		t.Fatal("oversized cursor")
	}
	page(c, "A,ansA")
}

func TestBoundedPinnedWorkOrderAndOversizedQueue(t *testing.T) {
	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	e := New(s)
	seedFastSyncThread(t, e, "pin", "pin", nil)
	for _, queueOnly := range []bool{false, true} {
		_, err := s.Update(t.Context(), "", nil, func(tx *store.Tx) (any, error) {
			p, err := tx.Get("thread", "pin")
			if err != nil {
				return nil, err
			}
			body := strings.Repeat("q", 65536)
			p["runs"] = []any{Object{"id": "q", "status": "queued", "userMessageId": "msg"}}
			p["messages"] = []any{Object{"id": "msg", "threadId": "pin", "runId": "q", "role": "user", "text": body}}
			items := []any{Object{"id": "queued", "threadId": "pin", "runId": "q", "messageId": "msg", "type": "user_message", "createdBy": "user", "inputIntent": "queued_turn", "text": body}}
			if !queueOnly {
				p["runs"] = append(Arr(p["runs"]), Object{"id": "r", "status": "running"})
				items = []any{Object{"id": "ask", "threadId": "pin", "runId": "r", "type": "user_message", "inputIntent": "turn_start", "createdBy": "user"}, Object{"id": "live", "threadId": "pin", "runId": "r", "type": "assistant_message", "text": "latest", "streaming": true}}
				for i := 0; i < 100; i++ {
					items = append(items, Object{"id": fmt.Sprintf("work-%d", i), "threadId": "pin", "runId": "r", "type": "reasoning", "status": "running", "text": strings.Repeat("x", 512)})
				}
				items = append(items, Object{"id": "queued", "threadId": "pin", "runId": "q", "messageId": "msg", "type": "user_message", "createdBy": "user", "inputIntent": "queued_turn", "text": "short"})
				Obj(Arr(p["messages"])[0])["text"] = "short"
			}
			p["turnItems"] = items
			RebuildVisibleTurnItems(p)
			return nil, tx.Put("thread", "pin", p)
		})
		if err != nil {
			t.Fatal(err)
		}
		b, err := e.GetBoundedThread(t.Context(), "pin", BoundedThreadOptions{MaxUserTurns: 1, MaxEncodedBytes: 32768})
		if err != nil {
			t.Fatal(err)
		}
		rows := Arr(Obj(b["projection"])["visibleTurnItems"])
		if jsonByteLength(b) > 32768 {
			t.Fatal("queue exceeded budget")
		}
		if queueOnly {
			if len(rows) != 0 {
				t.Fatal("oversized body not deferred")
			}
		} else {
			if len(rows) < 3 || Obj(rows[0])["sourceItemId"] != "live" || Obj(rows[len(rows)-1])["sourceItemId"] != "queued" {
				t.Fatal("incorrect pinned order")
			}
			for i := 1; i < len(rows)-1; i++ {
				if Obj(rows[i])["sourceItemId"] != fmt.Sprintf("work-%d", 101-len(rows)+i) {
					t.Fatal("reordered newer work")
				}
			}
		}
		page, err := e.GetThreadHistoryPage(t.Context(), "pin", ThreadHistoryOptions{View: "activity", Cursor: Text(b["historyCursor"])})
		if err != nil {
			t.Fatal(err)
		}
		if queueOnly {
			if len(Arr(page["items"])) != 1 || Obj(Arr(page["items"])[0])["sourceItemId"] != "queued" {
				t.Fatal("queue not recoverable")
			}
		} else if len(Arr(page["items"]))+len(rows) != 103 {
			t.Fatal("missing work")
		}
	}
}
