package orchestration

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"t3lite.local/server/internal/store"
)

func BenchmarkColdThreadSnapshot(b *testing.B) {
	st, err := store.Open(filepath.Join(b.TempDir(), "db"))
	if err != nil {
		b.Fatal(err)
	}
	defer st.Close()
	seedRichBoundedThread(b, New(st), "large", 80)
	for _, turns := range []int{4, 1} {
		b.Run(fmt.Sprintf("turns=%d", turns), func(b *testing.B) {
			opts := BoundedThreadOptions{MaxUserTurns: turns, MaxEncodedBytes: turns * 65536, DeferWork: true, CompactTurnItems: true, DedupeBodies: true, CompactIds: true}
			var snapshot Object
			for b.Loop() {
				// Use a fresh engine so repeated opens can't hit the snapshot cache.
				snapshot, _, err = New(st).GetThreadStreamSnapshot(b.Context(), "large", true, opts)
				if err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(jsonByteLength(snapshot)), "wire-B/op")
		})
	}
}

func seedRichBoundedThread(t testing.TB, e *Engine, threadID string, turns int) {
	t.Helper()
	ctx := context.Background()
	cwd := t.TempDir()
	if _, err := e.MutateProject(ctx, Object{
		"type":          "project.create",
		"commandId":     "proj-" + threadID,
		"projectId":     "proj-1",
		"workspaceRoot": cwd,
		"title":         "Fixture Project",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Dispatch(ctx, Object{
		"type":           "thread.create",
		"commandId":      "create-" + threadID,
		"threadId":       threadID,
		"projectId":      "proj-1",
		"title":          "Bounded Fixture Thread",
		"modelSelection": Object{"instanceId": "codex", "model": "gpt-5.4"},
	}); err != nil {
		t.Fatal(err)
	}

	largeCmdOutput := strings.Repeat("stdout-line-0123456789abcdef\n", 4500) // ~135 KB
	largeToolOutput := strings.Repeat("tool-result-row-0123456789abcdef\n", 1800)

	if _, err := e.Store.Update(ctx, "", Object{}, func(tx *store.Tx) (any, error) {
		p, err := tx.Get("thread", threadID)
		if err != nil {
			return nil, err
		}
		baseTime := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
		runs := []any{}
		messages := []any{}
		turnItems := []any{}
		plans := []any{}
		handoffs := []any{}
		nextOrdinal := int64(10)
		addItem := func(item Object) {
			item["ordinal"] = nextOrdinal
			nextOrdinal += 10 // sparse ordinals
			turnItems = append(turnItems, item)
		}

		for turn := 1; turn <= turns; turn++ {
			ts := baseTime.Add(time.Duration(turn) * time.Minute).Format(time.RFC3339Nano)
			tsDone := baseTime.Add(time.Duration(turn)*time.Minute + 30*time.Second).Format(time.RFC3339Nano)
			runID := fmt.Sprintf("run-%02d", turn)
			nodeID := fmt.Sprintf("node-%02d", turn)
			userMsgID := fmt.Sprintf("msg-user-%02d", turn)
			asstMsgID := fmt.Sprintf("msg-asst-%02d", turn)

			runs = append(runs, Object{
				"id":                 runID,
				"threadId":           threadID,
				"ordinal":            turn,
				"providerInstanceId": "codex",
				"modelSelection":     Object{"instanceId": "codex", "model": "gpt-5.4"},
				"providerThreadId":   nil,
				"userMessageId":      userMsgID,
				"rootNodeId":         nodeID,
				"activeAttemptId":    nil,
				"status":             "completed",
				"queuePosition":      nil,
				"requestedAt":        ts,
				"startedAt":          ts,
				"completedAt":        tsDone,
				"checkpointId":       nil,
				"contextHandoffId":   nil,
			})

			userText := fmt.Sprintf("User prompt %02d", turn)
			messages = append(messages, Object{
				"createdBy":      "user",
				"creationSource": "web",
				"id":             userMsgID,
				"threadId":       threadID,
				"runId":          runID,
				"nodeId":         nodeID,
				"role":           "user",
				"text":           userText,
				"attachments":    []any{},
				"streaming":      false,
				"createdAt":      ts,
				"updatedAt":      ts,
			})
			addItem(Object{
				"id":               "item-" + userMsgID,
				"threadId":         threadID,
				"runId":            runID,
				"nodeId":           nodeID,
				"providerThreadId": nil,
				"providerTurnId":   nil,
				"nativeItemRef":    nil,
				"parentItemId":     nil,
				"status":           "completed",
				"title":            nil,
				"startedAt":        ts,
				"completedAt":      ts,
				"updatedAt":        ts,
				"type":             "user_message",
				"createdBy":        "user",
				"creationSource":   "web",
				"messageId":        userMsgID,
				"inputIntent":      "turn_start",
				"text":             userText,
				"attachments":      []any{},
			})

			if turn == 2 {
				steerMsgID := "msg-steer-02"
				steerText := "Follow-up steer inside turn 2"
				messages = append(messages, Object{
					"createdBy":      "user",
					"creationSource": "web",
					"id":             steerMsgID,
					"threadId":       threadID,
					"runId":          runID,
					"nodeId":         nodeID,
					"role":           "user",
					"text":           steerText,
					"attachments":    []any{},
					"streaming":      false,
					"createdAt":      ts,
					"updatedAt":      ts,
				})
				addItem(Object{
					"id":               "item-" + steerMsgID,
					"threadId":         threadID,
					"runId":            runID,
					"nodeId":           nodeID,
					"providerThreadId": nil,
					"providerTurnId":   nil,
					"nativeItemRef":    nil,
					"parentItemId":     nil,
					"status":           "completed",
					"title":            nil,
					"startedAt":        ts,
					"completedAt":      ts,
					"updatedAt":        ts,
					"type":             "user_message",
					"createdBy":        "user",
					"creationSource":   "web",
					"messageId":        steerMsgID,
					"inputIntent":      "steer",
					"text":             steerText,
					"attachments":      []any{},
				})
			}

			if turn >= 12 {
				// Deferrable work items + oversized command execution.
				addItem(Object{
					"id":               fmt.Sprintf("item-cmd-%02d", turn),
					"threadId":         threadID,
					"runId":            runID,
					"nodeId":           nodeID,
					"providerThreadId": nil,
					"providerTurnId":   nil,
					"nativeItemRef":    nil,
					"parentItemId":     nil,
					"status":           "completed",
					"title":            "Run build check",
					"startedAt":        ts,
					"completedAt":      tsDone,
					"updatedAt":        tsDone,
					"type":             "command_execution",
					"input":            "go test ./...",
					"output":           largeCmdOutput,
					"exitCode":         0,
				})
				addItem(Object{
					"id":               fmt.Sprintf("item-tool-%02d", turn),
					"threadId":         threadID,
					"runId":            runID,
					"nodeId":           nodeID,
					"providerThreadId": nil,
					"providerTurnId":   nil,
					"nativeItemRef":    nil,
					"parentItemId":     nil,
					"status":           "completed",
					"title":            "Read tool",
					"startedAt":        ts,
					"completedAt":      tsDone,
					"updatedAt":        tsDone,
					"type":             "dynamic_tool",
					"toolName":         "read_file",
					"input":            Object{"path": "/tmp/example.txt"},
					"output":           Object{"content": largeToolOutput},
				})
			}

			if turn == 13 {
				for w := 1; w <= 155; w++ {
					addItem(Object{
						"id":               fmt.Sprintf("item-fold-%03d", w),
						"threadId":         threadID,
						"runId":            runID,
						"nodeId":           nodeID,
						"providerThreadId": nil,
						"providerTurnId":   nil,
						"nativeItemRef":    nil,
						"parentItemId":     nil,
						"status":           "completed",
						"title":            fmt.Sprintf("Read batch %d", w),
						"startedAt":        ts,
						"completedAt":      tsDone,
						"updatedAt":        tsDone,
						"type":             "dynamic_tool",
						"toolName":         "read_file",
						"input":            Object{"path": fmt.Sprintf("/tmp/f-%d.txt", w)},
						"output":           Object{"ok": true},
					})
				}
				// Inline work items that must remain inline when DeferWork is enabled.
				addItem(Object{
					"id":               "item-inline-send",
					"threadId":         threadID,
					"runId":            runID,
					"nodeId":           nodeID,
					"providerThreadId": nil,
					"providerTurnId":   nil,
					"nativeItemRef":    nil,
					"parentItemId":     nil,
					"status":           "completed",
					"title":            "Send to user",
					"startedAt":        ts,
					"completedAt":      tsDone,
					"updatedAt":        tsDone,
					"type":             "dynamic_tool",
					"toolName":         "mcp__t3-code__send_to_user",
					"input":            Object{"message": "Ready for inspection"},
					"output":           Object{"sentMessage": Object{"messageId": "msg-inline"}},
				})
				addItem(Object{
					"id":               "item-inline-html",
					"threadId":         threadID,
					"runId":            runID,
					"nodeId":           nodeID,
					"providerThreadId": nil,
					"providerTurnId":   nil,
					"nativeItemRef":    nil,
					"parentItemId":     nil,
					"status":           "completed",
					"title":            "Render chart",
					"startedAt":        ts,
					"completedAt":      tsDone,
					"updatedAt":        tsDone,
					"type":             "dynamic_tool",
					"toolName":         "htmlRender",
					"input":            Object{"html": "<p>ok</p>"},
					"output": Object{
						"htmlRender": Object{
							"attachmentId": "att-html-1",
							"title":        "Latency Chart",
							"height":       240,
						},
					},
				})
			}

			if turn == 12 {
				planID := "plan-12"
				plans = append(plans, Object{
					"id":          planID,
					"threadId":    threadID,
					"runId":       runID,
					"kind":        "proposed_plan",
					"status":      "completed",
					"title":       "Proposed Implementation",
					"markdown":    strings.Repeat("## Plan section\nDetailed text\n", 100),
					"steps":       []any{},
					"explanation": nil,
					"createdAt":   ts,
					"updatedAt":   tsDone,
				})
				addItem(Object{
					"id":               "item-plan-12",
					"threadId":         threadID,
					"runId":            runID,
					"nodeId":           nodeID,
					"providerThreadId": nil,
					"providerTurnId":   nil,
					"nativeItemRef":    nil,
					"parentItemId":     nil,
					"status":           "completed",
					"title":            nil,
					"startedAt":        ts,
					"completedAt":      tsDone,
					"updatedAt":        tsDone,
					"type":             "proposed_plan",
					"planId":           planID,
					"markdown":         strings.Repeat("## Plan section\nDetailed text\n", 100),
					"streaming":        false,
				})
				handoffID := "handoff-12"
				handoffs = append(handoffs, Object{
					"id":                      handoffID,
					"threadId":                threadID,
					"status":                  "applied",
					"strategy":                "full_thread_summary",
					"fromProviderThreadIds":   []any{"pth-1"},
					"toProviderThreadId":      "pth-2",
					"fromProviderInstanceIds": []any{"codex"},
					"toProviderInstanceId":    "codex",
					"summaryText":             strings.Repeat("Handoff summary line\n", 80),
					"createdAt":               ts,
					"updatedAt":               tsDone,
				})
				addItem(Object{
					"id":                      "item-handoff-12",
					"threadId":                threadID,
					"runId":                   runID,
					"nodeId":                  nodeID,
					"providerThreadId":        nil,
					"providerTurnId":          nil,
					"nativeItemRef":           nil,
					"parentItemId":            nil,
					"status":                  "completed",
					"title":                   nil,
					"startedAt":               ts,
					"completedAt":             tsDone,
					"updatedAt":               tsDone,
					"type":                    "handoff",
					"contextHandoffId":        handoffID,
					"fromProviderThreadIds":   []any{"pth-1"},
					"toProviderThreadId":      "pth-2",
					"fromProviderInstanceIds": []any{"codex"},
					"toProviderInstanceId":    "codex",
					"strategy":                "full_thread_summary",
					"summary":                 strings.Repeat("Handoff summary line\n", 80),
				})
			}

			asstText := fmt.Sprintf("Assistant reply %02d", turn)
			messages = append(messages, Object{
				"createdBy":      "agent",
				"creationSource": "provider",
				"id":             asstMsgID,
				"threadId":       threadID,
				"runId":          runID,
				"nodeId":         nodeID,
				"role":           "assistant",
				"text":           asstText,
				"attachments":    []any{},
				"streaming":      false,
				"createdAt":      tsDone,
				"updatedAt":      tsDone,
			})
			addItem(Object{
				"id":               "item-" + asstMsgID,
				"threadId":         threadID,
				"runId":            runID,
				"nodeId":           nodeID,
				"providerThreadId": nil,
				"providerTurnId":   nil,
				"nativeItemRef":    nil,
				"parentItemId":     nil,
				"status":           "completed",
				"title":            nil,
				"startedAt":        tsDone,
				"completedAt":      tsDone,
				"updatedAt":        tsDone,
				"type":             "assistant_message",
				"messageId":        asstMsgID,
				"text":             asstText,
				"streaming":        false,
			})
		}

		visible := make([]any, 0, len(turnItems))
		for idx, item := range turnItems {
			obj := Obj(item)
			visible = append(visible, Object{
				"position":       idx,
				"visibility":     "local",
				"sourceThreadId": threadID,
				"sourceItemId":   obj["id"],
				"item":           obj,
			})
		}
		p["runs"] = runs
		p["messages"] = messages
		p["turnItems"] = turnItems
		p["visibleTurnItems"] = visible
		p["plans"] = plans
		p["contextHandoffs"] = handoffs
		return nil, tx.Put("thread", threadID, p)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestBuildBoundedAndDetailProjection(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	e := New(st)
	const threadID = "thread-bounded-1"
	seedRichBoundedThread(t, e, threadID, 15)

	ctx := context.Background()
	bounded, err := e.GetBoundedThread(ctx, threadID, BoundedThreadOptions{
		DeferWork:        true,
		CompactTurnItems: true,
		DedupeBodies:     true,
		CompactIds:       true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, hasIDTable := bounded["idTable"]; hasIDTable {
		t.Fatal("must not emit idTable field in encoded JSON")
	}
	if len(Arr(bounded["ids"])) == 0 {
		t.Fatal("expected interned ids table")
	}
	if bounded["hasMoreHistory"] != true {
		t.Fatalf("expected hasMoreHistory=true, got %v", bounded["hasMoreHistory"])
	}
	cursor := Text(bounded["historyCursor"])
	if cursor == "" {
		t.Fatal("expected non-empty historyCursor")
	}
	if bounded["turnItemsOmitLocalVisible"] != true {
		t.Fatal("expected turnItemsOmitLocalVisible=true")
	}
	latestOrd, ok := safeInteger(bounded["latestLocalTurnOrdinal"])
	if !ok || latestOrd < 150 {
		t.Fatalf("unexpected latestLocalTurnOrdinal=%v", bounded["latestLocalTurnOrdinal"])
	}

	// Uncompacted bounded snapshot to inspect turn items & inline work preservation.
	plain, err := e.GetBoundedThread(ctx, threadID, BoundedThreadOptions{
		DeferWork: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	proj := Obj(plain["projection"])
	userTurns := 0
	sawTruncatedCmd := false
	sawInlineSend := false
	sawInlineHTML := false
	sawDeferredGroup := false
	for _, v := range Arr(proj["visibleTurnItems"]) {
		row := Obj(v)
		item := Obj(row["item"])
		switch Text(item["type"]) {
		case "user_message":
			if Text(item["inputIntent"]) != "steer" {
				userTurns++
			}
		case "command_execution":
			if Text(item["id"]) == "item-cmd-14" {
				sawTruncatedCmd = item["outputOmitted"] == true || item["detailAvailable"] == true || len(Text(item["output"])) < 40000
			}
		case "dynamic_tool":
			switch Text(item["id"]) {
			case "item-inline-send":
				sawInlineSend = true
			case "item-inline-html":
				sawInlineHTML = true
			}
		}
		if item["deferredWork"] != nil {
			sawDeferredGroup = true
		}
	}
	if userTurns != DefaultMaxUserTurns {
		t.Fatalf("expected %d newest user turns, got %d", DefaultMaxUserTurns, userTurns)
	}
	if !sawTruncatedCmd {
		t.Fatal("expected oversized command_execution output to be slimmed on wire")
	}
	if !sawInlineSend || !sawInlineHTML {
		t.Fatalf("expected inline tools preserved (send=%v html=%v)", sawInlineSend, sawInlineHTML)
	}
	if !sawDeferredGroup {
		t.Fatal("expected deferrable work items folded into deferred_work group")
	}

	// Verify ProjectTurnItemForDetail restores full >100 KB command output.
	full, err := e.GetThread(ctx, threadID)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range Arr(Obj(full["projection"])["turnItems"]) {
		item := Obj(v)
		if Text(item["id"]) == "item-cmd-14" {
			detail := ProjectTurnItemForDetail(item)
			if len(Text(detail["output"])) < 100_000 {
				t.Fatalf("expected full detail output >100KB, got %d bytes", len(Text(detail["output"])))
			}
		}
	}
}

func TestGetThreadHistoryPageAllViews(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	e := New(st)
	const threadID = "thread-history-1"
	seedRichBoundedThread(t, e, threadID, 15)
	ctx := context.Background()

	bounded, err := e.GetBoundedThread(ctx, threadID, BoundedThreadOptions{DeferWork: true})
	if err != nil {
		t.Fatal(err)
	}
	cursor := Text(bounded["historyCursor"])
	if cursor == "" {
		t.Fatal("missing initial cursor")
	}

	// Check conversation view.
	convPage, err := e.GetThreadHistoryPage(ctx, threadID, ThreadHistoryOptions{
		Cursor: cursor,
		View:   "conversation",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range Arr(convPage["items"]) {
		kind := Text(Obj(Obj(v)["item"])["type"])
		if kind != "user_message" && kind != "assistant_message" && kind != "notification" && kind != "proposed_plan" && kind != "error" {
			t.Fatalf("unexpected item type %q in conversation history view", kind)
		}
	}

	// Check work view for deferred work group in bounded window.
	var workAnchorID, workCursor string
	for _, v := range Arr(Obj(bounded["projection"])["visibleTurnItems"]) {
		row := Obj(v)
		if dw := Obj(Obj(row["item"])["deferredWork"]); Text(dw["cursor"]) != "" {
			workAnchorID = Text(row["sourceItemId"])
			workCursor = Text(dw["cursor"])
			break
		}
	}
	if workAnchorID == "" || workCursor == "" {
		t.Fatal("expected deferredWork cursor in bounded window")
	}
	workPage, err := e.GetThreadHistoryPage(ctx, threadID, ThreadHistoryOptions{
		Cursor:         workCursor,
		ThroughEntryID: workAnchorID,
		View:           "work",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(Arr(workPage["items"])) == 0 {
		t.Fatal("expected non-empty work expansion page")
	}

	// Walk all older pages until exhausted.
	pages := 0
	for cursor != "" {
		page, err := e.GetThreadHistoryPage(ctx, threadID, ThreadHistoryOptions{
			Cursor:     cursor,
			DeferWork:  true,
			CompactIds: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(Arr(page["items"])) == 0 {
			t.Fatal("expected non-empty history page")
		}
		pages++
		if page["hasMoreHistory"] != true {
			if page["nextCursor"] != nil {
				t.Fatalf("expected nil nextCursor at beginning, got %v", page["nextCursor"])
			}
			break
		}
		cursor = Text(page["nextCursor"])
		if pages > 10 {
			t.Fatal("history cursor did not converge")
		}
	}

	if _, err := e.GetThreadHistoryPage(ctx, threadID, ThreadHistoryOptions{Cursor: "not-valid-base64!"}); !errors.Is(err, ErrInvalidHistoryCursor) {
		t.Fatalf("expected ErrInvalidHistoryCursor, got %v", err)
	}
}

func TestThreadVisitMetadataDoesNotBumpUpdatedAt(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	e := New(st)
	ctx := context.Background()
	cwd := t.TempDir()
	if _, err := e.MutateProject(ctx, Object{"type": "project.create", "commandId": "p1", "projectId": "p1", "workspaceRoot": cwd, "title": "P"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Dispatch(ctx, Object{"type": "thread.create", "commandId": "t1", "threadId": "t1", "projectId": "p1", "title": "Visit test", "modelSelection": Object{"instanceId": "codex", "model": "gpt-5.4"}}); err != nil {
		t.Fatal(err)
	}

	before, err := e.GetThread(ctx, "t1")
	if err != nil {
		t.Fatal(err)
	}
	origThreadUpdatedAt := Text(Obj(Obj(before["projection"])["thread"])["updatedAt"])
	origProjUpdatedAt := Text(Obj(before["projection"])["updatedAt"])
	baseSeq := before["snapshotSequence"].(int64)

	ts1 := "2026-12-13T12:00:00Z"
	res1, err := e.Dispatch(ctx, Object{"type": "thread.visit", "commandId": "v1", "threadId": "t1", "visitedAt": ts1})
	if err != nil {
		t.Fatal(err)
	}
	seq1 := Obj(res1)["sequence"].(int64)
	if seq1 <= baseSeq {
		t.Fatalf("expected forward visit to emit event, seq=%d base=%d", seq1, baseSeq)
	}

	// Same timestamp is an idempotent no-op.
	resSame, err := e.Dispatch(ctx, Object{"type": "thread.visit", "commandId": "v-same", "threadId": "t1", "visitedAt": ts1})
	if err != nil {
		t.Fatal(err)
	}
	if Obj(resSame)["sequence"].(int64) != seq1 {
		t.Fatalf("same visitedAt should not emit event: got %v want %d", resSame, seq1)
	}

	// Older timestamp is also a no-op.
	resOlder, err := e.Dispatch(ctx, Object{"type": "thread.visit", "commandId": "v-old", "threadId": "t1", "visitedAt": "2026-12-13T11:59:00Z"})
	if err != nil {
		t.Fatal(err)
	}
	if Obj(resOlder)["sequence"].(int64) != seq1 {
		t.Fatalf("older visitedAt should not emit event: got %v want %d", resOlder, seq1)
	}

	afterVisit, err := e.GetThread(ctx, "t1")
	if err != nil {
		t.Fatal(err)
	}
	visitedThread := Obj(Obj(afterVisit["projection"])["thread"])
	if Text(visitedThread["lastVisitedAt"]) != ts1 {
		t.Fatalf("expected lastVisitedAt=%q, got %v", ts1, visitedThread["lastVisitedAt"])
	}
	if Text(visitedThread["updatedAt"]) != origThreadUpdatedAt {
		t.Fatalf("visit bumped thread.updatedAt from %q to %q", origThreadUpdatedAt, visitedThread["updatedAt"])
	}

	if _, err := e.Dispatch(ctx, Object{"type": "thread.tag.set", "commandId": "tag1", "threadId": "t1", "tag": "pinned", "tagged": true}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Dispatch(ctx, Object{"type": "thread.mark-unread", "commandId": "mu1", "threadId": "t1"}); err == nil {
		t.Fatal("cannot mark a thread without a completed run unread")
	}

	after, err := e.GetThread(ctx, "t1")
	if err != nil {
		t.Fatal(err)
	}
	afterThread := Obj(Obj(after["projection"])["thread"])
	if afterThread["lastVisitedAt"] != ts1 {
		t.Fatalf("rejected mark-unread changed lastVisitedAt: %v", afterThread["lastVisitedAt"])
	}
	if Text(afterThread["updatedAt"]) != origThreadUpdatedAt {
		t.Fatalf("thread.updatedAt bumped from %q to %q", origThreadUpdatedAt, afterThread["updatedAt"])
	}
	if Text(Obj(after["projection"])["updatedAt"]) != origProjUpdatedAt {
		t.Fatalf("projection.updatedAt bumped from %q to %q", origProjUpdatedAt, Obj(after["projection"])["updatedAt"])
	}
}

func TestCoalesceThreadReplayEvents(t *testing.T) {
	events := []store.Event{
		{Sequence: 1, ThreadID: "t1", Kind: "domain", Body: Object{"type": "thread.created", "threadId": "t1"}},
		{Sequence: 2, ThreadID: "t1", Kind: "domain", Body: Object{"type": "thread.deleted", "threadId": "t1"}},
		{Sequence: 3, ThreadID: "t1", Kind: "domain", Body: Object{"type": "thread.created", "threadId": "t1"}},
		{Sequence: 4, ThreadID: "t1", Kind: "domain", Body: Object{"type": "message.updated", "threadId": "t1", "runId": "r1", "payload": Object{"id": "m1", "role": "assistant", "streaming": true, "text": "a"}}},
		{Sequence: 5, ThreadID: "t1", Kind: "domain", Body: Object{"type": "message.updated", "threadId": "t1", "runId": "r1", "payload": Object{"id": "m1", "role": "assistant", "streaming": true, "text": "ab"}}},
		{Sequence: 6, ThreadID: "t1", Kind: "domain", Body: Object{"type": "turn-item.updated", "threadId": "t1", "runId": "r1", "payload": Object{"id": "ti1", "type": "command_execution", "status": "running", "input": "ls", "output": "x"}}},
		{Sequence: 7, ThreadID: "t1", Kind: "domain", Body: Object{"type": "turn-item.updated", "threadId": "t1", "runId": "r1", "payload": Object{"id": "ti1", "type": "command_execution", "status": "running", "input": "ls", "output": "xy"}}},
		{Sequence: 8, ThreadID: "t1", Kind: "domain", Body: Object{"type": "turn-item.updated", "threadId": "t1", "runId": "r1", "payload": Object{"id": "ti1", "type": "command_execution", "status": "completed", "input": "ls", "output": "xyz"}}},
	}

	coalesced, hasCreate := CoalesceThreadReplayEvents(events)
	if !hasCreate {
		t.Fatal("expected hasCreate=true after recreate")
	}
	// Sequences retained after seq 2 deletion: 2 (deleted), 3 (created), 5 (latest streaming msg), 7 (latest running item), 8 (completed item).
	if len(coalesced) != 5 {
		t.Fatalf("expected 5 coalesced items, got %d: %#v", len(coalesced), coalesced)
	}
	gotSeqs := []int64{}
	for _, item := range coalesced {
		gotSeqs = append(gotSeqs, item["sequence"].(int64))
	}
	want := []int64{2, 3, 5, 7, 8}
	for i := range want {
		if gotSeqs[i] != want[i] {
			t.Fatalf("seq[%d]=%d want %d (all=%v)", i, gotSeqs[i], want[i], gotSeqs)
		}
	}
}

func TestGetThreadHistoryPageWorkExcludesPersistentOutput(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	e := New(st)
	ctx := context.Background()
	const threadID = "thread-work-inline"
	if _, err := e.MutateProject(ctx, Object{
		"type":          "project.create",
		"commandId":     "proj-work-inline",
		"projectId":     "proj-work-inline",
		"workspaceRoot": t.TempDir(),
		"title":         "Work Inline Fixture",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Dispatch(ctx, Object{
		"type":           "thread.create",
		"commandId":      "create-work-inline",
		"threadId":       threadID,
		"projectId":      "proj-work-inline",
		"title":          "Work Inline Thread",
		"modelSelection": Object{"instanceId": "codex", "model": "gpt-5.4"},
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := e.Store.Update(ctx, "", Object{}, func(tx *store.Tx) (any, error) {
		p, err := tx.Get("thread", threadID)
		if err != nil {
			return nil, err
		}
		ts := "2026-12-13T12:00:00Z"
		turnItems := []any{}
		nextOrdinal := int64(10)
		addItem := func(item Object) {
			item["ordinal"] = nextOrdinal
			nextOrdinal += 10
			turnItems = append(turnItems, item)
		}
		addItem(Object{
			"id": "item-u1", "threadId": threadID, "runId": "run-1", "nodeId": "node-1",
			"status": "completed", "startedAt": ts, "completedAt": ts, "updatedAt": ts,
			"type": "user_message", "createdBy": "user", "creationSource": "web",
			"messageId": "msg-u1", "inputIntent": "turn_start", "text": "hello", "attachments": []any{},
		})
		for w := 1; w <= 80; w++ {
			addItem(Object{
				"id": fmt.Sprintf("item-work-%03d", w), "threadId": threadID, "runId": "run-1", "nodeId": "node-1",
				"status": "completed", "title": fmt.Sprintf("Read %d", w),
				"startedAt": ts, "completedAt": ts, "updatedAt": ts,
				"type": "dynamic_tool", "toolName": "read_file",
				"input": Object{"path": fmt.Sprintf("/tmp/w-%d.txt", w)}, "output": Object{"ok": true},
			})
		}
		addItem(Object{
			"id": "item-inline-mid", "threadId": threadID, "runId": "run-1", "nodeId": "node-1",
			"status": "completed", "title": "Send inline update",
			"startedAt": ts, "completedAt": ts, "updatedAt": ts,
			"type": "dynamic_tool", "toolName": "mcp__t3-code__send_to_user",
			"input": Object{"message": "hi"}, "output": Object{"sentMessage": Object{"messageId": "m-inline"}},
		})
		for w := 81; w <= 160; w++ {
			addItem(Object{
				"id": fmt.Sprintf("item-work-%03d", w), "threadId": threadID, "runId": "run-1", "nodeId": "node-1",
				"status": "completed", "title": fmt.Sprintf("Read %d", w),
				"startedAt": ts, "completedAt": ts, "updatedAt": ts,
				"type": "dynamic_tool", "toolName": "read_file",
				"input": Object{"path": fmt.Sprintf("/tmp/w-%d.txt", w)}, "output": Object{"ok": true},
			})
		}
		addItem(Object{
			"id": "item-a1", "threadId": threadID, "runId": "run-1", "nodeId": "node-1",
			"status": "completed", "startedAt": ts, "completedAt": ts, "updatedAt": ts,
			"type": "assistant_message", "messageId": "msg-a1", "text": "done", "streaming": false,
		})
		visible := make([]any, 0, len(turnItems))
		for i, rawItem := range turnItems {
			it := Obj(rawItem)
			visible = append(visible, Object{
				"position": i, "visibility": "local", "sourceThreadId": threadID, "sourceItemId": it["id"], "item": it,
			})
		}
		p["runs"] = []any{Object{"id": "run-1", "threadId": threadID, "ordinal": 1, "status": "completed", "rootNodeId": "node-1"}}
		p["messages"] = []any{
			Object{"id": "msg-u1", "threadId": threadID, "runId": "run-1", "nodeId": "node-1", "role": "user", "text": "hello", "createdBy": "user", "creationSource": "web", "attachments": []any{}, "streaming": false, "createdAt": ts, "updatedAt": ts},
			Object{"id": "msg-a1", "threadId": threadID, "runId": "run-1", "nodeId": "node-1", "role": "assistant", "text": "done", "createdBy": "agent", "creationSource": "provider", "attachments": []any{}, "streaming": false, "createdAt": ts, "updatedAt": ts},
		}
		p["turnItems"] = turnItems
		p["visibleTurnItems"] = visible
		return nil, tx.Put("thread", threadID, p)
	}); err != nil {
		t.Fatal(err)
	}

	bounded, err := e.GetBoundedThread(ctx, threadID, BoundedThreadOptions{DeferWork: true})
	if err != nil {
		t.Fatal(err)
	}
	var anchorID, workCursor string
	sawInline := false
	for _, v := range Arr(Obj(bounded["projection"])["visibleTurnItems"]) {
		row := Obj(v)
		sid := Text(row["sourceItemId"])
		if sid == "item-inline-mid" {
			sawInline = true
		}
		if dw := Obj(Obj(row["item"])["deferredWork"]); Text(dw["cursor"]) != "" {
			anchorID = sid
			workCursor = Text(dw["cursor"])
		}
	}
	if !sawInline || anchorID == "" || workCursor == "" {
		t.Fatalf("expected inline item + deferredWork cursor (sawInline=%v anchorID=%q cursor=%q)", sawInline, anchorID, workCursor)
	}

	var collected []string
	cur := workCursor
	for pages := 0; cur != ""; pages++ {
		if pages > 10 {
			t.Fatal("work pagination did not converge")
		}
		workPage, err := e.GetThreadHistoryPage(ctx, threadID, ThreadHistoryOptions{
			Cursor:         cur,
			ThroughEntryID: anchorID,
			View:           "work",
		})
		if err != nil {
			t.Fatal(err)
		}
		items := Arr(workPage["items"])
		if len(items) == 0 {
			t.Fatal("expected non-empty work page")
		}
		for _, v := range items {
			sid := Text(Obj(v)["sourceItemId"])
			if sid == "item-inline-mid" {
				t.Fatal("view=work returned inline persistentOutput item-inline-mid")
			}
			collected = append(collected, sid)
		}
		if workPage["hasMoreHistory"] != true {
			break
		}
		cur = Text(workPage["nextCursor"])
	}
	if len(collected) != 160 {
		t.Fatalf("expected 160 deferred work items across pages excluding inline persistentOutput item, got %d", len(collected))
	}
}

func TestGetThreadHistoryPageConversationIgnoresWorkBytesInFirstPass(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	e := New(st)
	ctx := context.Background()
	const threadID = "thread-conv-work-bytes"
	if _, err := e.MutateProject(ctx, Object{
		"type":          "project.create",
		"commandId":     "proj-conv-bytes",
		"projectId":     "proj-conv-bytes",
		"workspaceRoot": t.TempDir(),
		"title":         "Conv Bytes Fixture",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Dispatch(ctx, Object{
		"type":           "thread.create",
		"commandId":      "create-conv-bytes",
		"threadId":       threadID,
		"projectId":      "proj-conv-bytes",
		"title":          "Conv Work Bytes Thread",
		"modelSelection": Object{"instanceId": "codex", "model": "gpt-5.4"},
	}); err != nil {
		t.Fatal(err)
	}

	largeReasoning := strings.Repeat("r", 60*1024)
	var wireWorkBytes int
	if _, err := e.Store.Update(ctx, "", Object{}, func(tx *store.Tx) (any, error) {
		p, err := tx.Get("thread", threadID)
		if err != nil {
			return nil, err
		}
		baseTime := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
		runs := []any{}
		messages := []any{}
		turnItems := []any{}
		nextOrdinal := int64(10)
		addItem := func(item Object) {
			item["ordinal"] = nextOrdinal
			nextOrdinal += 10
			turnItems = append(turnItems, item)
		}

		for turn := 1; turn <= 11; turn++ {
			ts := baseTime.Add(time.Duration(turn) * time.Minute).Format(time.RFC3339Nano)
			runID := fmt.Sprintf("run-%02d", turn)
			nodeID := fmt.Sprintf("node-%02d", turn)
			uID := fmt.Sprintf("msg-user-%02d", turn)
			aID := fmt.Sprintf("msg-asst-%02d", turn)
			runs = append(runs, Object{"id": runID, "threadId": threadID, "ordinal": turn, "status": "completed", "rootNodeId": nodeID})
			messages = append(messages,
				Object{"id": uID, "threadId": threadID, "runId": runID, "nodeId": nodeID, "role": "user", "text": fmt.Sprintf("prompt %02d", turn), "createdBy": "user", "creationSource": "web", "attachments": []any{}, "streaming": false, "createdAt": ts, "updatedAt": ts},
				Object{"id": aID, "threadId": threadID, "runId": runID, "nodeId": nodeID, "role": "assistant", "text": fmt.Sprintf("reply %02d", turn), "createdBy": "agent", "creationSource": "provider", "attachments": []any{}, "streaming": false, "createdAt": ts, "updatedAt": ts},
			)
			addItem(Object{
				"id": "item-" + uID, "threadId": threadID, "runId": runID, "nodeId": nodeID,
				"status": "completed", "startedAt": ts, "completedAt": ts, "updatedAt": ts,
				"type": "user_message", "createdBy": "user", "creationSource": "web",
				"messageId": uID, "inputIntent": "turn_start", "text": fmt.Sprintf("prompt %02d", turn), "attachments": []any{},
			})
			addItem(Object{
				"id": "item-" + aID, "threadId": threadID, "runId": runID, "nodeId": nodeID,
				"status": "completed", "startedAt": ts, "completedAt": ts, "updatedAt": ts,
				"type": "assistant_message", "messageId": aID, "text": fmt.Sprintf("reply %02d", turn), "streaming": false,
			})
			if turn == 1 {
				for r := 1; r <= 25; r++ {
					it := Object{
						"id": fmt.Sprintf("item-reason-%02d", r), "threadId": threadID, "runId": runID, "nodeId": nodeID,
						"status": "completed", "startedAt": ts, "completedAt": ts, "updatedAt": ts,
						"type": "reasoning", "text": largeReasoning,
					}
					addItem(it)
					wireWorkBytes += jsonByteLength(Object{
						"position": len(turnItems) - 1, "visibility": "local",
						"sourceThreadId": threadID, "sourceItemId": it["id"], "item": ProjectTurnItemForWire(it),
					})
				}
			}
		}

		visible := make([]any, 0, len(turnItems))
		for i, rawItem := range turnItems {
			it := Obj(rawItem)
			visible = append(visible, Object{
				"position": i, "visibility": "local", "sourceThreadId": threadID, "sourceItemId": it["id"], "item": it,
			})
		}
		p["runs"] = runs
		p["messages"] = messages
		p["turnItems"] = turnItems
		p["visibleTurnItems"] = visible
		return nil, tx.Put("thread", threadID, p)
	}); err != nil {
		t.Fatal(err)
	}
	if wireWorkBytes <= MaxEncodedBytes {
		t.Fatalf("fixture setup invalid: wireWorkBytes=%d <= MaxEncodedBytes=%d", wireWorkBytes, MaxEncodedBytes)
	}

	bounded, err := e.GetBoundedThread(ctx, threadID, BoundedThreadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cursor := Text(bounded["historyCursor"])
	if cursor == "" {
		t.Fatal("expected historyCursor for turn 1")
	}

	convPage, err := e.GetThreadHistoryPage(ctx, threadID, ThreadHistoryOptions{
		Cursor: cursor,
		View:   "conversation",
	})
	if err != nil {
		t.Fatal(err)
	}
	convItems := Arr(convPage["items"])
	if len(convItems) != 2 {
		t.Fatalf("expected 2 conversation items in turn 1 despite >1 MiB trailing work items, got %d", len(convItems))
	}
	if Text(Obj(convItems[0])["sourceItemId"]) != "item-msg-user-01" || Text(Obj(convItems[1])["sourceItemId"]) != "item-msg-asst-01" {
		t.Fatalf("unexpected conversation items: %v", convItems)
	}

	if _, err := e.GetThreadHistoryPage(ctx, threadID, ThreadHistoryOptions{Cursor: cursor, View: "bogus"}); !errors.Is(err, ErrInvalidHistoryView) {
		t.Fatalf("expected ErrInvalidHistoryView, got %v", err)
	}
}

func TestGetBoundedThreadNarrowNewestWindowAndBackwardPaging(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	e := New(st)
	ctx := context.Background()
	const threadID = "thread-narrow"
	if _, err := e.MutateProject(ctx, Object{"type": "project.create", "commandId": "p-n", "projectId": "p-n", "workspaceRoot": t.TempDir(), "title": "P"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Dispatch(ctx, Object{"type": "thread.create", "commandId": "c-n", "threadId": threadID, "projectId": "p-n", "title": "Narrow", "modelSelection": Object{"instanceId": "codex", "model": "gpt-5.4"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Store.Update(ctx, "", Object{}, func(tx *store.Tx) (any, error) {
		p, err := tx.Get("thread", threadID)
		if err != nil {
			return nil, err
		}
		baseTime := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
		runs, messages, turnItems, visible := []any{}, []any{}, []any{}, []any{}
		ord := int64(10)
		for turn := 1; turn <= 12; turn++ {
			ts := baseTime.Add(time.Duration(turn) * time.Minute).Format(time.RFC3339Nano)
			runID := fmt.Sprintf("run-%02d", turn)
			nodeID := fmt.Sprintf("node-%02d", turn)
			uID := fmt.Sprintf("u-%02d", turn)
			aID := fmt.Sprintf("a-%02d", turn)
			runs = append(runs, Object{"id": runID, "threadId": threadID, "ordinal": turn, "status": "completed", "rootNodeId": nodeID})
			messages = append(messages,
				Object{"id": uID, "threadId": threadID, "runId": runID, "nodeId": nodeID, "role": "user", "text": fmt.Sprintf("turn-%02d", turn), "createdBy": "user", "creationSource": "web", "attachments": []any{}, "streaming": false, "createdAt": ts, "updatedAt": ts},
				Object{"id": aID, "threadId": threadID, "runId": runID, "nodeId": nodeID, "role": "assistant", "text": fmt.Sprintf("ans-%02d", turn), "createdBy": "agent", "creationSource": "provider", "attachments": []any{}, "streaming": false, "createdAt": ts, "updatedAt": ts},
			)
			for _, it := range []Object{
				{"id": "item-" + uID, "ordinal": ord, "threadId": threadID, "runId": runID, "nodeId": nodeID, "status": "completed", "startedAt": ts, "completedAt": ts, "updatedAt": ts, "type": "user_message", "createdBy": "user", "creationSource": "web", "messageId": uID, "inputIntent": "turn_start", "text": fmt.Sprintf("turn-%02d", turn), "attachments": []any{}},
				{"id": "item-" + aID, "ordinal": ord + 10, "threadId": threadID, "runId": runID, "nodeId": nodeID, "status": "completed", "startedAt": ts, "completedAt": ts, "updatedAt": ts, "type": "assistant_message", "messageId": aID, "text": fmt.Sprintf("ans-%02d", turn), "streaming": false},
			} {
				visible = append(visible, Object{"position": len(turnItems), "visibility": "local", "sourceThreadId": threadID, "sourceItemId": it["id"], "item": it})
				turnItems = append(turnItems, it)
			}
			ord += 20
		}
		p["runs"], p["messages"], p["turnItems"], p["visibleTurnItems"] = runs, messages, turnItems, visible
		return nil, tx.Put("thread", threadID, p)
	}); err != nil {
		t.Fatal(err)
	}

	bounded, err := e.GetBoundedThread(ctx, threadID, BoundedThreadOptions{MaxUserTurns: 4, MaxEncodedBytes: 262_144})
	if err != nil {
		t.Fatal(err)
	}
	if bounded["hasMoreHistory"] != true {
		t.Fatalf("expected hasMoreHistory=true, got %#v", bounded["hasMoreHistory"])
	}
	seen := map[string]bool{}
	userTurns := 0
	for _, v := range Arr(Obj(bounded["projection"])["visibleTurnItems"]) {
		it := Obj(Obj(v)["item"])
		seen[Text(it["id"])] = true
		if Text(it["type"]) == "user_message" {
			userTurns++
		}
	}
	if userTurns != 4 {
		t.Fatalf("expected 4 newest user turns, got %d", userTurns)
	}
	if !seen["item-u-12"] || !seen["item-u-09"] || seen["item-u-08"] {
		t.Fatalf("expected turns 9..12 in initial window, got seen=%v", seen)
	}
	cursor := Text(bounded["historyCursor"])
	if cursor == "" {
		t.Fatal("missing historyCursor")
	}
	page, err := e.GetThreadHistoryPage(ctx, threadID, ThreadHistoryOptions{Cursor: cursor})
	if err != nil {
		t.Fatal(err)
	}
	if page["hasMoreHistory"] != false {
		t.Fatalf("expected remaining 8 turns to fit in one page, got hasMoreHistory=%v", page["hasMoreHistory"])
	}
	for _, v := range Arr(page["items"]) {
		seen[Text(Obj(v)["sourceItemId"])] = true
	}
	for turn := 1; turn <= 12; turn++ {
		if !seen[fmt.Sprintf("item-u-%02d", turn)] {
			t.Fatalf("missing turn %02d after backward paging", turn)
		}
	}
}
