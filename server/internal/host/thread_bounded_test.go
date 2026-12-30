package host

import (
	"context"
	"encoding/json"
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

	"t3lite.local/server/internal/auth"
	"t3lite.local/server/internal/compat"
	"t3lite.local/server/internal/orchestration"
	"t3lite.local/server/internal/store"
)

func seedBoundedHostThread(t *testing.T, s *Server, ctx context.Context, threadID string, turns int) {
	t.Helper()
	if _, err := s.Engine.MutateProject(ctx, Object{
		"type":          "project.create",
		"commandId":     "host-proj-" + threadID,
		"projectId":     "host-project",
		"workspaceRoot": s.Config.Cwd,
		"title":         "host fixture",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Engine.Dispatch(ctx, Object{
		"type":           "thread.create",
		"commandId":      "host-create-" + threadID,
		"threadId":       threadID,
		"projectId":      "host-project",
		"title":          "bounded host thread",
		"modelSelection": Object{"instanceId": "codex", "model": "gpt-5.4"},
	}); err != nil {
		t.Fatal(err)
	}

	largeCmdOutput := strings.Repeat("host-stdout-line-0123456789abcdef\n", 4500)
	largeToolOutput := strings.Repeat("host-tool-output-0123456789abcdef\n", 1800)

	if _, err := s.Store.Update(ctx, "", Object{}, func(tx *store.Tx) (any, error) {
		p, err := tx.Get("thread", threadID)
		if err != nil {
			return nil, err
		}
		baseTime := time.Date(2026, 12, 13, 11, 0, 0, 0, time.UTC)
		runs := []any{}
		messages := []any{}
		turnItems := []any{}
		plans := []any{}
		handoffs := []any{}
		nextOrdinal := int64(10)
		addItem := func(item Object) {
			item["ordinal"] = nextOrdinal
			nextOrdinal += 10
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
			userText := fmt.Sprintf("Host user prompt %02d", turn)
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
				steerText := "Steer message in turn 2"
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
					"title":            "Run check",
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
					"title":            "Read file",
					"startedAt":        ts,
					"completedAt":      tsDone,
					"updatedAt":        tsDone,
					"type":             "dynamic_tool",
					"toolName":         "read_file",
					"input":            Object{"path": "/tmp/a.txt"},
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
						"input":            Object{"path": fmt.Sprintf("/tmp/h-%d.txt", w)},
						"output":           Object{"ok": true},
					})
				}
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
					"title":            "Send update",
					"startedAt":        ts,
					"completedAt":      tsDone,
					"updatedAt":        tsDone,
					"type":             "dynamic_tool",
					"toolName":         "mcp__t3-code__send_to_user",
					"input":            Object{"message": "Hello"},
					"output":           Object{"sentMessage": Object{"messageId": "m-inline"}},
				})
			}

			asstText := fmt.Sprintf("Host assistant reply %02d", turn)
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
			obj := orchestration.Obj(item)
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

func doOrchestrationGET(t *testing.T, s *Server, token string, path string) (int, Object) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("x-t3-orchestration-protocol", "2")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	var out Object
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("GET %s decode failed (%d): %v\n%s", path, rec.Code, err, rec.Body.String())
	}
	return rec.Code, out
}

func boundedFixtureServer(t *testing.T) (*Server, context.Context, string) {
	t.Helper()
	s, ctx := archiveFixture(t)
	s.Config.RPCScopes = compat.RPCScopes()
	s.Config.RPCStreams = map[string]bool{}
	for method, info := range compat.RPCMethods() {
		s.Config.RPCStreams[method] = info.Stream
	}
	issued, err := s.Auth.Issue(auth.IssueInput{Subject: "owner", Label: "bounded-test", TTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	return s, ctx, issued.Token
}

func TestThreadBoundedHTTPWSAndOracle(t *testing.T) {
	s, ctx, token := boundedFixtureServer(t)
	const threadID = "thread-host-bounded"
	seedBoundedHostThread(t, s, ctx, threadID, 15)

	// 1. HTTP /bounded
	status, bounded := doOrchestrationGET(
		t, s, token,
		"/api/orchestration/threads/"+threadID+"/bounded?deferWork=1&compactTurnItems=1&dedupeBodies=1&compactIds=1",
	)
	if status != 200 {
		t.Fatalf("/bounded status=%d body=%v", status, bounded)
	}
	if _, hasIDTable := bounded["idTable"]; hasIDTable {
		t.Fatal("unexpected idTable marker in /bounded JSON")
	}

	// Plain /bounded (no compactIds) to locate a deferred_work sourceItemId for /history?view=work.
	_, plainBounded := doOrchestrationGET(
		t, s, token,
		"/api/orchestration/threads/"+threadID+"/bounded?deferWork=1",
	)
	var workAnchorID, workCursor string
	for _, rowVal := range orchestration.Arr(orchestration.Obj(plainBounded["projection"])["visibleTurnItems"]) {
		row := orchestration.Obj(rowVal)
		if dw := orchestration.Obj(orchestration.Obj(row["item"])["deferredWork"]); orchestration.Text(dw["cursor"]) != "" {
			workAnchorID = orchestration.Text(row["sourceItemId"])
			workCursor = orchestration.Text(dw["cursor"])
			break
		}
	}
	if workAnchorID == "" || workCursor == "" {
		t.Fatal("expected deferredWork anchor in plain bounded projection")
	}

	// 2. HTTP /history missing/invalid cursor -> 400 invalid_history_cursor.
	badStatus, badBody := doOrchestrationGET(t, s, token, "/api/orchestration/threads/"+threadID+"/history")
	if badStatus != 400 || orchestration.Text(badBody["reason"]) != "invalid_history_cursor" {
		t.Fatalf("missing cursor status=%d body=%v", badStatus, badBody)
	}
	badStatus, badBody = doOrchestrationGET(t, s, token, "/api/orchestration/threads/"+threadID+"/history?cursor=bad!!!")
	if badStatus != 400 || orchestration.Text(badBody["reason"]) != "invalid_history_cursor" {
		t.Fatalf("invalid cursor status=%d body=%v", badStatus, badBody)
	}

	// Walk /history pages backward until exhausted.
	cursor := orchestration.Text(bounded["historyCursor"])
	convStatus, convPage := doOrchestrationGET(
		t, s, token,
		"/api/orchestration/threads/"+threadID+"/history?cursor="+url.QueryEscape(cursor)+"&view=conversation&compactIds=1",
	)
	if convStatus != 200 {
		t.Fatalf("/history conversation status=%d body=%v", convStatus, convPage)
	}
	workStatus, workPage := doOrchestrationGET(
		t, s, token,
		"/api/orchestration/threads/"+threadID+"/history?cursor="+url.QueryEscape(workCursor)+"&throughEntryId="+url.QueryEscape(workAnchorID)+"&view=work&compactIds=1",
	)
	if workStatus != 200 {
		t.Fatalf("/history work status=%d body=%v", workStatus, workPage)
	}

	pages := []Object{}
	for cursor != "" {
		stCode, page := doOrchestrationGET(
			t, s, token,
			"/api/orchestration/threads/"+threadID+"/history?cursor="+url.QueryEscape(cursor)+"&deferWork=1&compactIds=1",
		)
		if stCode != 200 {
			t.Fatalf("/history status=%d body=%v", stCode, page)
		}
		pages = append(pages, page)
		if page["hasMoreHistory"] != true {
			break
		}
		cursor = orchestration.Text(page["nextCursor"])
	}

	// 3. HTTP full /threads/{id} should be wire-projected, while unary orchestration.getTurnItem returns full detail.
	fullStatus, fullThread := doOrchestrationGET(t, s, token, "/api/orchestration/threads/"+threadID)
	if fullStatus != 200 {
		t.Fatalf("/threads/{id} status=%d", fullStatus)
	}
	wireCmdTruncated := false
	for _, itemVal := range orchestration.Arr(orchestration.Obj(fullThread["projection"])["turnItems"]) {
		item := orchestration.Obj(itemVal)
		if orchestration.Text(item["id"]) == "item-cmd-14" {
			wireCmdTruncated = item["outputOmitted"] == true || item["detailAvailable"] == true || len(orchestration.Text(item["output"])) < 40000
		}
	}
	if !wireCmdTruncated {
		t.Fatal("expected GET /api/orchestration/threads/{id} to return wire-projected item-cmd-14")
	}

	detailRes, err := s.unary(ctx, "orchestration.getTurnItem", Object{"threadId": threadID, "itemId": "item-cmd-14"})
	if err != nil {
		t.Fatal(err)
	}
	detailItem := orchestration.Obj(orchestration.Obj(detailRes)["item"])
	if len(orchestration.Text(detailItem["output"])) < 100_000 {
		t.Fatalf("expected full detail >100KB from orchestration.getTurnItem, got %d bytes", len(orchestration.Text(detailItem["output"])))
	}

	// 4. WS cold bounded subscribeThread: 1 Chunk with [snapshot, synchronized].
	conn, wsCtx := shellSocket(t, s)
	shellWrite(t, wsCtx, conn, Object{
		"_tag": "Request",
		"id":   "cold-1",
		"tag":  "orchestration.subscribeThread",
		"payload": Object{
			"threadId":                threadID,
			"requestCompletionMarker": true,
			"acceptBoundedSnapshot":   true,
			"acceptDeferredWork":      true,
			"acceptCompactTurnItems":  true,
			"acceptDedupedBodies":     true,
			"acceptCompactIds":        true,
		},
		"headers": []any{},
	})
	coldFrame := shellRead(t, wsCtx, conn)
	if coldFrame["_tag"] != "Chunk" {
		t.Fatalf("expected Chunk, got %v", coldFrame["_tag"])
	}
	wsColdItems := orchestration.Arr(coldFrame["values"])
	if len(wsColdItems) != 2 {
		t.Fatalf("expected 2 batched items [snapshot, synchronized], got %d", len(wsColdItems))
	}
	coldSeq := int64(orchestration.Obj(wsColdItems[0])["snapshotSequence"].(float64))
	shellWrite(t, wsCtx, conn, Object{"_tag": "Ack", "requestId": "cold-1"})
	shellWrite(t, wsCtx, conn, Object{"_tag": "Interrupt", "requestId": "cold-1"})
	_ = shellRead(t, wsCtx, conn)

	// 5. Up-to-date resume (afterSequence == latest): [synchronized] then 1 live event WITHOUT extra synchronized.
	shellWrite(t, wsCtx, conn, Object{
		"_tag": "Request",
		"id":   "head-1",
		"tag":  "orchestration.subscribeThread",
		"payload": Object{
			"threadId":                threadID,
			"afterSequence":           coldSeq,
			"requestCompletionMarker": true,
			"acceptBoundedSnapshot":   true,
		},
		"headers": []any{},
	})
	headFrame := shellRead(t, wsCtx, conn)
	headVals := orchestration.Arr(headFrame["values"])
	if len(headVals) != 1 || orchestration.Text(orchestration.Obj(headVals[0])["kind"]) != "synchronized" {
		t.Fatalf("expected [synchronized] at head, got %v", headVals)
	}
	shellWrite(t, wsCtx, conn, Object{"_tag": "Ack", "requestId": "head-1"})
	if _, err := s.Engine.Dispatch(ctx, Object{
		"type":      "thread.metadata.update",
		"commandId": "live-title-1",
		"threadId":  threadID,
		"title":     "Live Updated Title",
	}); err != nil {
		t.Fatal(err)
	}
	liveFrame := shellRead(t, wsCtx, conn)
	liveVals := orchestration.Arr(liveFrame["values"])
	for _, lv := range liveVals {
		if orchestration.Text(orchestration.Obj(lv)["kind"]) == "synchronized" {
			t.Fatalf("live delta batch must not re-emit synchronized: %v", liveVals)
		}
	}
	shellWrite(t, wsCtx, conn, Object{"_tag": "Ack", "requestId": "head-1"})
	shellWrite(t, wsCtx, conn, Object{"_tag": "Interrupt", "requestId": "head-1"})
	_ = shellRead(t, wsCtx, conn)

	// 6. Short resume with coalescible streaming + non-coalescible events -> 1 Chunk ending in synchronized.
	var resumeBaseSeq int64
	err = s.Store.View(ctx, func(tx *store.Tx) error {
		resumeBaseSeq = tx.Sequence()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Store.Update(ctx, "", Object{}, func(tx *store.Tx) (any, error) {
		for i := 1; i <= 3; i++ {
			if _, err := tx.Emit(threadID, "domain", Object{
				"id":         fmt.Sprintf("ev-stream-%d", i),
				"threadId":   threadID,
				"runId":      "run-15",
				"occurredAt": orchestration.Now(),
				"type":       "message.updated",
				"payload": Object{
					"createdBy":      "agent",
					"creationSource": "provider",
					"id":             "msg-stream-live",
					"threadId":       threadID,
					"runId":          "run-15",
					"nodeId":         "node-15",
					"role":           "assistant",
					"text":           fmt.Sprintf("partial-%d", i),
					"attachments":    []any{},
					"streaming":      true,
					"createdAt":      orchestration.Now(),
					"updatedAt":      orchestration.Now(),
				},
			}); err != nil {
				return nil, err
			}
		}
		return nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Engine.Dispatch(ctx, Object{
		"type":      "thread.metadata.update",
		"commandId": "resume-meta-final",
		"threadId":  threadID,
		"title":     "Resumed Title",
	}); err != nil {
		t.Fatal(err)
	}
	shellWrite(t, wsCtx, conn, Object{
		"_tag": "Request",
		"id":   "resume-1",
		"tag":  "orchestration.subscribeThread",
		"payload": Object{
			"threadId":                threadID,
			"afterSequence":           resumeBaseSeq,
			"requestCompletionMarker": true,
			"acceptBoundedSnapshot":   true,
			"acceptCompactIds":        true,
		},
		"headers": []any{},
	})
	resumeFrame := shellRead(t, wsCtx, conn)
	wsResumeItems := orchestration.Arr(resumeFrame["values"])
	// 3 streaming -> 1 coalesced + 1 metadata-updated + 1 synchronized = 3 items
	if len(wsResumeItems) != 3 {
		t.Fatalf("expected 3 coalesced resume items, got %d: %v", len(wsResumeItems), wsResumeItems)
	}
	shellWrite(t, wsCtx, conn, Object{"_tag": "Ack", "requestId": "resume-1"})
	shellWrite(t, wsCtx, conn, Object{"_tag": "Interrupt", "requestId": "resume-1"})
	_ = shellRead(t, wsCtx, conn)

	// 7. Overflow resume (>128 events) falls back to bounded snapshot + synchronized in 1 Chunk.
	var overflowBaseSeq int64
	err = s.Store.View(ctx, func(tx *store.Tx) error {
		overflowBaseSeq = tx.Sequence()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Store.Update(ctx, "", Object{}, func(tx *store.Tx) (any, error) {
		for i := 1; i <= 130; i++ {
			if _, err := tx.Emit(threadID, "domain", Object{
				"id":         fmt.Sprintf("ev-overflow-%d", i),
				"threadId":   threadID,
				"occurredAt": orchestration.Now(),
				"type":       "thread.metadata-updated",
				"payload":    Object{"title": fmt.Sprintf("Burst %d", i)},
			}); err != nil {
				return nil, err
			}
		}
		return nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	shellWrite(t, wsCtx, conn, Object{
		"_tag": "Request",
		"id":   "overflow-1",
		"tag":  "orchestration.subscribeThread",
		"payload": Object{
			"threadId":                threadID,
			"afterSequence":           overflowBaseSeq,
			"requestCompletionMarker": true,
			"acceptBoundedSnapshot":   true,
			"acceptDeferredWork":      true,
			"acceptCompactTurnItems":  true,
			"acceptDedupedBodies":     true,
			"acceptCompactIds":        true,
		},
		"headers": []any{},
	})
	overflowFrame := shellRead(t, wsCtx, conn)
	wsOverflowItems := orchestration.Arr(overflowFrame["values"])
	if len(wsOverflowItems) != 2 {
		t.Fatalf("expected overflow fallback to 2 items [snapshot, synchronized], got %d", len(wsOverflowItems))
	}
	shellWrite(t, wsCtx, conn, Object{"_tag": "Ack", "requestId": "overflow-1"})
	shellWrite(t, wsCtx, conn, Object{"_tag": "Interrupt", "requestId": "overflow-1"})
	_ = shellRead(t, wsCtx, conn)

	// 8. Validate everything through strict @t3tools/contracts schemas & reducers in Node.
	oracleFixture := Object{
		"bounded":               bounded,
		"pages":                 pages,
		"conversationPage":      convPage,
		"workPage":              workPage,
		"workAnchorId":          workAnchorID,
		"wsColdItems":           wsColdItems,
		"wsResumeItems":         wsResumeItems,
		"wsOverflowItems":       wsOverflowItems,
		"expectedUserTurnCount": 15,
	}
	raw, err := json.Marshal(oracleFixture)
	if err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(t.TempDir(), "thread-bounded.json")
	if err := os.WriteFile(name, raw, 0600); err != nil {
		t.Fatal(err)
	}
	_, file, _, _ := runtime.Caller(0)
	cmd := exec.Command("node", filepath.Join(filepath.Dir(file), "testdata", "thread-bounded-oracle.mjs"), name)
	cmd.Dir = filepath.Clean(filepath.Join(filepath.Dir(file), "../../../clients/web"))
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("thread bounded oracle failed: %v\n%.6000s", err, output)
	}
}

func TestNewestTurnOpenAndOversizedResume(t *testing.T) {
	s, ctx, token := boundedFixtureServer(t)
	const id = "latest-first"
	seedBoundedHostThread(t, s, ctx, id, 13)
	status, opened := doOrchestrationGET(t, s, token, "/api/orchestration/threads/"+id+"/bounded?maxUserTurns=1&maxBytes=65536&deferWork=1")
	if status != 200 {
		t.Fatalf("open status %d", status)
	}
	seq := int64(opened["snapshotSequence"].(float64))
	if _, err := s.Store.Update(ctx, "", Object{}, func(tx *store.Tx) (any, error) {
		p, err := tx.Get("thread", id)
		if err != nil {
			return nil, err
		}
		older := map[string]string{}
		for _, v := range orchestration.Arr(p["messages"])[:8] {
			msg := orchestration.Obj(v)
			text := strings.Repeat("older content", 900)
			msg["text"] = text
			older[orchestration.Text(msg["id"])] = text
			if _, err := tx.Emit(id, "domain", Object{"threadId": id, "runId": msg["runId"], "type": "message.updated", "payload": msg}); err != nil {
				return nil, err
			}
		}
		for _, v := range orchestration.Arr(p["turnItems"]) {
			item := orchestration.Obj(v)
			if text, ok := older[orchestration.Text(item["messageId"])]; ok {
				item["text"] = text
			}
		}
		for _, v := range orchestration.Arr(p["visibleTurnItems"]) {
			item := orchestration.Obj(orchestration.Obj(v)["item"])
			if text, ok := older[orchestration.Text(item["messageId"])]; ok {
				item["text"] = text
			}
		}
		return nil, tx.Put("thread", id, p)
	}); err != nil {
		t.Fatal(err)
	}
	opts := orchestration.BoundedThreadOptions{MaxUserTurns: 1, MaxEncodedBytes: 65536, DeferWork: true}
	legacy, high, err := s.loadThreadInitialBatch(ctx, id, true, seq, false, opts)
	if err != nil || len(legacy) != 8 {
		t.Fatalf("legacy resume got %d events: %v", len(legacy), err)
	}
	resumed, next, err := s.loadThreadInitialBatch(ctx, id, true, seq, true, opts)
	if err != nil || next != high || len(resumed) != 1 || resumed[0]["kind"] != "snapshot" {
		t.Fatalf("bounded resume got %d items at %d, want snapshot at %d: %v", len(resumed), next, high, err)
	}
	for _, snapshot := range []Object{opened, resumed[0]} {
		p := orchestration.Obj(snapshot["projection"])
		msgs := orchestration.Arr(p["messages"])
		runs := orchestration.Arr(p["runs"])
		if len(msgs) != 2 || orchestration.Obj(msgs[0])["id"] != "msg-user-13" || orchestration.Obj(msgs[1])["id"] != "msg-asst-13" || len(runs) != 13 || orchestration.Obj(runs[12])["status"] != "completed" {
			t.Fatal("missing latest messages or status")
		}
		var anchor, cursor string
		for _, v := range orchestration.Arr(p["visibleTurnItems"]) {
			row := orchestration.Obj(v)
			item := orchestration.Obj(row["item"])
			if item["runId"] != "run-13" || item["output"] != nil {
				t.Fatalf("unexpected item %v", item["id"])
			}
			if dw := orchestration.Obj(item["deferredWork"]); orchestration.Text(dw["cursor"]) != "" {
				anchor = orchestration.Text(row["sourceItemId"])
				cursor = orchestration.Text(dw["cursor"])
			}
		}
		work, err := s.Engine.GetThreadHistoryPage(ctx, id, orchestration.ThreadHistoryOptions{View: "work", Cursor: cursor, ThroughEntryID: anchor})
		if err != nil || len(orchestration.Arr(work["items"])) == 0 {
			t.Fatalf("expand work: %v", err)
		}
		older, err := s.Engine.GetThreadHistoryPage(ctx, id, orchestration.ThreadHistoryOptions{View: "conversation", Cursor: orchestration.Text(snapshot["historyCursor"])})
		items := orchestration.Arr(older["items"])
		if err != nil || len(items) == 0 || orchestration.Obj(items[len(items)-1])["sourceItemId"] != "item-msg-asst-12" {
			t.Fatalf("older page does not end at previous reply: %v", err)
		}
	}
}

func TestThreadBoundedReviewRegressions(t *testing.T) {
	s, ctx, token := boundedFixtureServer(t)
	const threadID = "thread-host-review-reg"
	seedBoundedHostThread(t, s, ctx, threadID, 15)

	// 1. Invalid history view -> HTTP 400 invalid_command.
	_, bounded := doOrchestrationGET(t, s, token, "/api/orchestration/threads/"+threadID+"/bounded?deferWork=1")
	cursor := orchestration.Text(bounded["historyCursor"])
	if cursor == "" {
		t.Fatal("expected historyCursor")
	}
	badViewStatus, badViewBody := doOrchestrationGET(
		t, s, token,
		"/api/orchestration/threads/"+threadID+"/history?cursor="+url.QueryEscape(cursor)+"&view=bogus",
	)
	if badViewStatus != 400 ||
		orchestration.Text(badViewBody["_tag"]) != "EnvironmentRequestInvalidError" ||
		orchestration.Text(badViewBody["code"]) != "invalid_request" ||
		orchestration.Text(badViewBody["reason"]) != "invalid_command" {
		t.Fatalf("invalid view returned status=%d body=%v", badViewStatus, badViewBody)
	}

	// 2. subscribeThread with afterSequence on nonexistent thread -> Exit Failure (not synchronized).
	conn, wsCtx := shellSocket(t, s)
	conn.SetReadLimit(32 << 20)
	shellWrite(t, wsCtx, conn, Object{
		"_tag": "Request",
		"id":   "missing-thread-1",
		"tag":  "orchestration.subscribeThread",
		"payload": Object{
			"threadId":                "thread-does-not-exist",
			"afterSequence":           1,
			"requestCompletionMarker": true,
		},
		"headers": []any{},
	})
	missingFrame := shellRead(t, wsCtx, conn)
	if missingFrame["_tag"] != "Exit" ||
		orchestration.Obj(missingFrame["exit"])["_tag"] != "Failure" {
		t.Fatalf("expected Exit Failure for nonexistent thread afterSequence, got %v", missingFrame)
	}

	// 3. subscribeThread with afterSequence across deletion vs after deletion.
	const delThreadID = "thread-del"
	if _, err := s.Engine.Dispatch(ctx, Object{
		"type":           "thread.create",
		"commandId":      "create-del",
		"threadId":       delThreadID,
		"projectId":      "host-project",
		"title":          "Delete me",
		"modelSelection": Object{"instanceId": "codex", "model": "gpt-5.4"},
	}); err != nil {
		t.Fatal(err)
	}
	var preDeleteSeq, postDeleteSeq, highWaterSeq int64
	if err := s.Store.View(ctx, func(tx *store.Tx) error {
		preDeleteSeq = tx.Sequence()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Engine.Dispatch(ctx, Object{
		"type":      "thread.delete",
		"commandId": "del-1",
		"threadId":  delThreadID,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Store.View(ctx, func(tx *store.Tx) error {
		postDeleteSeq = tx.Sequence()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Engine.Dispatch(ctx, Object{
		"type":      "thread.metadata.update",
		"commandId": "bump-seq-after-del",
		"threadId":  threadID,
		"title":     "Global seq advance",
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Store.View(ctx, func(tx *store.Tx) error {
		highWaterSeq = tx.Sequence()
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// 3a. Subscribing from before deletion replays thread.deleted + synchronized.
	shellWrite(t, wsCtx, conn, Object{
		"_tag": "Request",
		"id":   "del-replay",
		"tag":  "orchestration.subscribeThread",
		"payload": Object{
			"threadId":                delThreadID,
			"afterSequence":           preDeleteSeq,
			"requestCompletionMarker": true,
		},
		"headers": []any{},
	})
	delReplayFrame := shellRead(t, wsCtx, conn)
	delVals := orchestration.Arr(delReplayFrame["values"])
	if delReplayFrame["_tag"] != "Chunk" || len(delVals) != 2 ||
		orchestration.Text(orchestration.Obj(orchestration.Obj(delVals[0])["event"])["type"]) != "thread.deleted" ||
		orchestration.Text(orchestration.Obj(delVals[1])["kind"]) != "synchronized" {
		t.Fatalf("expected [thread.deleted, synchronized], got %v", delReplayFrame)
	}
	shellWrite(t, wsCtx, conn, Object{"_tag": "Ack", "requestId": "del-replay"})
	shellWrite(t, wsCtx, conn, Object{"_tag": "Interrupt", "requestId": "del-replay"})
	_ = shellRead(t, wsCtx, conn)

	// 3b. Subscribing at or after deletion returns Exit Failure (both postDeleteSeq < highWater and == highWater).
	for _, seq := range []int64{postDeleteSeq, highWaterSeq} {
		reqID := fmt.Sprintf("del-gone-%d", seq)
		shellWrite(t, wsCtx, conn, Object{
			"_tag": "Request",
			"id":   reqID,
			"tag":  "orchestration.subscribeThread",
			"payload": Object{
				"threadId":                delThreadID,
				"afterSequence":           seq,
				"requestCompletionMarker": true,
			},
			"headers": []any{},
		})
		goneFrame := shellRead(t, wsCtx, conn)
		if goneFrame["_tag"] != "Exit" ||
			orchestration.Obj(goneFrame["exit"])["_tag"] != "Failure" {
			t.Fatalf("expected Exit Failure for deleted thread at seq %d, got %v", seq, goneFrame)
		}
	}

	// 4. WS resume >1 MiB byte overflow fallback (<128 events).
	var byteBaseSeq int64
	if err := s.Store.View(ctx, func(tx *store.Tx) error {
		byteBaseSeq = tx.Sequence()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	largeBody := strings.Repeat("b", 420*1024)
	if _, err := s.Store.Update(ctx, "", Object{}, func(tx *store.Tx) (any, error) {
		for i := 1; i <= 3; i++ {
			if _, err := tx.Emit(threadID, "domain", Object{
				"id":         fmt.Sprintf("ev-byte-overflow-%d", i),
				"threadId":   threadID,
				"runId":      "run-15",
				"occurredAt": orchestration.Now(),
				"type":       "message.updated",
				"payload": Object{
					"createdBy":      "agent",
					"creationSource": "provider",
					"id":             fmt.Sprintf("msg-byte-overflow-%d", i),
					"threadId":       threadID,
					"runId":          "run-15",
					"nodeId":         "node-15",
					"role":           "assistant",
					"text":           largeBody,
					"attachments":    []any{},
					"streaming":      false,
					"createdAt":      orchestration.Now(),
					"updatedAt":      orchestration.Now(),
				},
			}); err != nil {
				return nil, err
			}
		}
		return nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	shellWrite(t, wsCtx, conn, Object{
		"_tag": "Request",
		"id":   "byte-overflow-1",
		"tag":  "orchestration.subscribeThread",
		"payload": Object{
			"threadId":                threadID,
			"afterSequence":           byteBaseSeq,
			"requestCompletionMarker": true,
			"acceptBoundedSnapshot":   true,
			"acceptDeferredWork":      true,
			"acceptCompactTurnItems":  true,
			"acceptDedupedBodies":     true,
			"acceptCompactIds":        true,
		},
		"headers": []any{},
	})
	byteOverflowFrame := shellRead(t, wsCtx, conn)
	byteOverflowVals := orchestration.Arr(byteOverflowFrame["values"])
	if len(byteOverflowVals) != 2 ||
		orchestration.Text(orchestration.Obj(byteOverflowVals[0])["kind"]) != "snapshot" ||
		orchestration.Text(orchestration.Obj(byteOverflowVals[1])["kind"]) != "synchronized" {
		t.Fatalf("expected >1MiB resume fallback to [snapshot, synchronized], got %v", byteOverflowFrame)
	}
	shellWrite(t, wsCtx, conn, Object{"_tag": "Ack", "requestId": "byte-overflow-1"})
	shellWrite(t, wsCtx, conn, Object{"_tag": "Interrupt", "requestId": "byte-overflow-1"})
	_ = shellRead(t, wsCtx, conn)

	// 5. WS live tail coalescing + 1 MiB batch splitting.
	var liveHeadSeq int64
	if err := s.Store.View(ctx, func(tx *store.Tx) error {
		liveHeadSeq = tx.Sequence()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	shellWrite(t, wsCtx, conn, Object{
		"_tag": "Request",
		"id":   "live-batch-1",
		"tag":  "orchestration.subscribeThread",
		"payload": Object{
			"threadId":                threadID,
			"afterSequence":           liveHeadSeq,
			"requestCompletionMarker": true,
		},
		"headers": []any{},
	})
	syncFrame := shellRead(t, wsCtx, conn)
	if syncVals := orchestration.Arr(syncFrame["values"]); len(syncVals) != 1 || orchestration.Text(orchestration.Obj(syncVals[0])["kind"]) != "synchronized" {
		t.Fatalf("expected [synchronized], got %v", syncFrame)
	}

	// Emit 5 streaming deltas + 1 metadata event while client hasn't Acked yet.
	if _, err := s.Store.Update(ctx, "", Object{}, func(tx *store.Tx) (any, error) {
		for i := 1; i <= 5; i++ {
			if _, err := tx.Emit(threadID, "domain", Object{
				"id":         fmt.Sprintf("ev-live-coal-%d", i),
				"threadId":   threadID,
				"runId":      "run-15",
				"occurredAt": orchestration.Now(),
				"type":       "message.updated",
				"payload": Object{
					"createdBy":      "agent",
					"creationSource": "provider",
					"id":             "msg-live-coalesce",
					"threadId":       threadID,
					"runId":          "run-15",
					"nodeId":         "node-15",
					"role":           "assistant",
					"text":           fmt.Sprintf("chunk-%d", i),
					"attachments":    []any{},
					"streaming":      true,
					"createdAt":      orchestration.Now(),
					"updatedAt":      orchestration.Now(),
				},
			}); err != nil {
				return nil, err
			}
		}
		return nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Engine.Dispatch(ctx, Object{
		"type":      "thread.metadata.update",
		"commandId": "live-coal-meta",
		"threadId":  threadID,
		"title":     "Coalesced Live Title",
	}); err != nil {
		t.Fatal(err)
	}
	shellWrite(t, wsCtx, conn, Object{"_tag": "Ack", "requestId": "live-batch-1"})

	coalFrame := shellRead(t, wsCtx, conn)
	coalVals := orchestration.Arr(coalFrame["values"])
	if len(coalVals) != 2 {
		t.Fatalf("expected 2 coalesced live items (chunk-5 + metadata), got %d: %v", len(coalVals), coalVals)
	}
	if gotText := orchestration.Text(orchestration.Obj(orchestration.Obj(orchestration.Obj(coalVals[0])["event"])["payload"])["text"]); gotText != "chunk-5" {
		t.Fatalf("expected coalesced streaming text chunk-5, got %q", gotText)
	}

	// Emit 4 non-coalescible 400 KB events while client hasn't Acked yet.
	splitBody := strings.Repeat("s", 400*1024)
	if _, err := s.Store.Update(ctx, "", Object{}, func(tx *store.Tx) (any, error) {
		for i := 1; i <= 4; i++ {
			if _, err := tx.Emit(threadID, "domain", Object{
				"id":         fmt.Sprintf("ev-live-split-%d", i),
				"threadId":   threadID,
				"runId":      "run-15",
				"occurredAt": orchestration.Now(),
				"type":       "message.updated",
				"payload": Object{
					"createdBy":      "agent",
					"creationSource": "provider",
					"id":             fmt.Sprintf("msg-split-%d", i),
					"threadId":       threadID,
					"runId":          "run-15",
					"nodeId":         "node-15",
					"role":           "assistant",
					"text":           splitBody,
					"attachments":    []any{},
					"streaming":      false,
					"createdAt":      orchestration.Now(),
					"updatedAt":      orchestration.Now(),
				},
			}); err != nil {
				return nil, err
			}
		}
		return nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	shellWrite(t, wsCtx, conn, Object{"_tag": "Ack", "requestId": "live-batch-1"})

	chunkCount := 0
	var delivered []int64
	for len(delivered) < 4 {
		f := shellRead(t, wsCtx, conn)
		if f["_tag"] != "Chunk" {
			t.Fatalf("expected Chunk during split batch delivery, got %v", f)
		}
		chunkCount++
		vals := orchestration.Arr(f["values"])
		rawVals, err := json.Marshal(vals)
		if err != nil {
			t.Fatal(err)
		}
		if int64(len(rawVals)) > maxThreadLiveBatchBytes {
			t.Fatalf("live Chunk encoded %d bytes exceeds maxThreadLiveBatchBytes=%d", len(rawVals), maxThreadLiveBatchBytes)
		}
		for _, v := range vals {
			seq := int64(orchestration.Obj(v)["sequence"].(float64))
			if len(delivered) > 0 && seq <= delivered[len(delivered)-1] {
				t.Fatalf("out-of-order live sequence %d after %d", seq, delivered[len(delivered)-1])
			}
			delivered = append(delivered, seq)
		}
		shellWrite(t, wsCtx, conn, Object{"_tag": "Ack", "requestId": "live-batch-1"})
	}
	if chunkCount < 2 {
		t.Fatalf("expected >=2 Chunks for 1.6 MiB live batch, got %d", chunkCount)
	}
	shellWrite(t, wsCtx, conn, Object{"_tag": "Interrupt", "requestId": "live-batch-1"})
	_ = shellRead(t, wsCtx, conn)
}
