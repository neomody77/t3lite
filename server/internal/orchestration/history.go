package orchestration

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"regexp"
	"strings"

	"t3lite.local/server/internal/store"
)

const (
	DefaultMaxUserTurns = 10
	OlderUserTurnLimit  = 20
	DefaultMaxItems     = 75
	DefaultMaxTurnItems = 500
	MaxRawTurns         = 150
	MaxEncodedBytes     = 1_048_576
	InlineWorkItemLimit = 150
	MaxCursorLength     = 4_096
)

// MaxRetainedOlderSubagentBytes bounds how many bytes of completed native
// subagents from earlier turns are retained in the initial bounded projection
// so side panels can list them before older timeline pages are loaded.
var MaxRetainedOlderSubagentBytes = MaxEncodedBytes / 2

var (
	ErrInvalidHistoryCursor = errors.New("invalid thread history cursor")
	ErrInvalidHistoryView   = errors.New("invalid thread history view")
	inlineWorkOutputRe      = regexp.MustCompile(`(?i)htmlRender|t3McpApp|"viewedImagePath"|sentMessage`)
	inlineToolNameRe        = regexp.MustCompile(`(?is)(?:delegate.task|send.to.user)`)
)

type HistoryPagePolicy struct {
	MaxUserTurns    int
	MaxItems        int
	MaxTurnItems    int
	MaxEncodedBytes int
	initialWindow   bool
	snapshotRows    int
	pinned          string
}

var defaultHistoryPagePolicy = HistoryPagePolicy{
	MaxUserTurns:    DefaultMaxUserTurns,
	MaxItems:        DefaultMaxItems,
	MaxTurnItems:    DefaultMaxTurnItems,
	MaxEncodedBytes: MaxEncodedBytes,
}

type HistoryCursorPayload struct {
	V         int    `json:"v"`
	Seq       int64  `json:"seq"`
	St        string `json:"st"`
	Si        string `json:"si"`
	P         int    `json:"p"`
	Inclusive bool   `json:"inclusive,omitempty"`
	Pinned    string `json:"pinned,omitempty"`
	Hashed    bool   `json:"hashed,omitempty"`
	Rows      int    `json:"rows,omitempty"`
}

type BoundedThreadOptions struct {
	DeferWork        bool
	CompactTurnItems bool
	DedupeBodies     bool
	CompactIds       bool
	MaxUserTurns     int
	MaxEncodedBytes  int
}

func (opts BoundedThreadOptions) PagePolicy() HistoryPagePolicy {
	policy := defaultHistoryPagePolicy
	if opts.MaxUserTurns > 0 {
		policy.MaxUserTurns = min(max(opts.MaxUserTurns, 1), DefaultMaxUserTurns)
	}
	if opts.MaxEncodedBytes > 0 {
		policy.MaxEncodedBytes = min(max(opts.MaxEncodedBytes, 32*1024), MaxEncodedBytes)
	}
	return policy
}

type ThreadHistoryOptions struct {
	Cursor         string
	ThroughEntryID string
	View           string
	DeferWork      bool
	CompactIds     bool
}

type timelineEntry struct {
	row               Object
	canonicalPosition int
	runStatus         string
	attemptID         string
	attemptStatus     string
	persistentOutput  bool
}

func EncodeHistoryCursor(snapshotSequence int64, sourceThreadID, sourceItemID string, position int, inclusive bool) (string, error) {
	payload := HistoryCursorPayload{
		V:         1,
		Seq:       snapshotSequence,
		St:        sourceThreadID,
		Si:        sourceItemID,
		P:         position,
		Inclusive: inclusive,
	}
	return encodeHistoryPayload(payload)
}

const groupedHistoryVersion = 2

func cursorKey(id string) string {
	sum := sha256.Sum256([]byte(id))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func encodeHistoryPayload(payload HistoryCursorPayload) (string, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	if payload.V == groupedHistoryVersion && !payload.Hashed && base64.RawURLEncoding.EncodedLen(len(raw)) > MaxCursorLength {
		payload.St, payload.Si, payload.Hashed = cursorKey(payload.St), cursorKey(payload.Si), true
		return encodeHistoryPayload(payload)
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func DecodeHistoryCursor(cursor string) (HistoryCursorPayload, error) {
	if len(cursor) == 0 || len(cursor) > MaxCursorLength {
		return HistoryCursorPayload{}, ErrInvalidHistoryCursor
	}
	decodedBytes, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return HistoryCursorPayload{}, ErrInvalidHistoryCursor
	}
	var raw map[string]any
	if err := json.Unmarshal(decodedBytes, &raw); err != nil || raw == nil {
		return HistoryCursorPayload{}, ErrInvalidHistoryCursor
	}
	v, okV := safeInteger(raw["v"])
	seq, okSeq := safeInteger(raw["seq"])
	st, okSt := raw["st"].(string)
	si, okSi := raw["si"].(string)
	p, okP := safeInteger(raw["p"])
	if !okV || (v != 1 && v != groupedHistoryVersion) || !okSeq || seq < 0 || !okSt || st == "" || !okSi || si == "" || !okP || p < 0 {
		return HistoryCursorPayload{}, ErrInvalidHistoryCursor
	}
	var inclusive bool
	if rawInc, exists := raw["inclusive"]; exists {
		b, ok := rawInc.(bool)
		if !ok {
			return HistoryCursorPayload{}, ErrInvalidHistoryCursor
		}
		inclusive = b
	}
	var pinned string
	var hashed bool
	var rows int64
	if v == groupedHistoryVersion {
		var valid bool
		rows, valid = safeInteger(raw["rows"])
		if !valid || rows < 1 || int64(int(rows)) != rows {
			return HistoryCursorPayload{}, ErrInvalidHistoryCursor
		}
		pinned = Text(raw["pinned"])
		hashed = raw["hashed"] == true
		if pinned != "" && len(pinned) != base64.RawURLEncoding.EncodedLen(sha256.Size) {
			return HistoryCursorPayload{}, ErrInvalidHistoryCursor
		}
	}
	return HistoryCursorPayload{
		V:         int(v),
		Seq:       seq,
		St:        st,
		Si:        si,
		P:         int(p),
		Inclusive: inclusive,
		Pinned:    pinned,
		Hashed:    hashed,
		Rows:      int(rows),
	}, nil
}

func isConversationHistoryItem(item Object) bool {
	switch Text(item["type"]) {
	case "command_execution", "reasoning", "file_change", "dynamic_tool":
		return false
	default:
		return true
	}
}

func isThreadHistoryTurnStart(item Object) bool {
	if Text(item["type"]) != "user_message" {
		return false
	}
	intent := Text(item["inputIntent"])
	return intent == "turn_start" || intent == "queued_turn"
}

func isThreadHistoryUserTurn(item Object) bool {
	return isThreadHistoryTurnStart(item) && Text(item["createdBy"]) == "user"
}

func isDeferrableWorkItem(item Object) bool {
	if Text(item["status"]) != "completed" {
		return false
	}
	switch Text(item["type"]) {
	case "command_execution", "reasoning", "file_change", "file_search", "web_search", "dynamic_tool":
		return true
	default:
		return false
	}
}

func isFoldableWorkEntry(entry timelineEntry) bool {
	if entry.persistentOutput {
		return false
	}
	item := Obj(entry.row["item"])
	if item["runId"] == nil || Text(item["runId"]) == "" {
		return false
	}
	if entry.runStatus != "completed" && entry.attemptStatus != "superseded" {
		return false
	}
	return isDeferrableWorkItem(item)
}

func matchesInlineWorkToken(s string, quotedViewed bool) bool {
	if s == "" {
		return false
	}
	lower := strings.ToLower(s)
	if strings.Contains(lower, "htmlrender") || strings.Contains(lower, "t3mcpapp") || strings.Contains(lower, "sentmessage") {
		return true
	}
	if quotedViewed {
		return strings.Contains(lower, `"viewedimagepath"`)
	}
	return strings.Contains(lower, "viewedimagepath")
}

func hasInlineWorkOutputValue(v any) bool {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			if matchesInlineWorkToken(k, false) || hasInlineWorkOutputValue(val) {
				return true
			}
		}
	case []any:
		for _, elem := range x {
			if hasInlineWorkOutputValue(elem) {
				return true
			}
		}
	case string:
		return matchesInlineWorkToken(x, true)
	}
	return false
}

func isInlineWorkOutputItem(item Object) bool {
	if Text(item["type"]) != "dynamic_tool" {
		return false
	}
	if vp, ok := item["viewedImagePath"].(string); ok && vp != "" {
		return true
	}
	if tn, ok := item["toolName"].(string); ok && inlineToolNameRe.MatchString(tn) {
		return true
	}
	return hasInlineWorkOutputValue(item)
}

func buildTimelineEntries(rawProjection, wireProjection Object) []timelineEntry {
	runsByID := map[string]Object{}
	for _, v := range Arr(wireProjection["runs"]) {
		r := Obj(v)
		runsByID[Text(r["id"])] = r
	}
	nodesByID := map[string]Object{}
	for _, v := range Arr(wireProjection["nodes"]) {
		n := Obj(v)
		nodesByID[Text(n["id"])] = n
	}
	// Match ProjectionStore: latest attempt by runId + rootNodeId.
	type attemptKey struct {
		runID      string
		rootNodeID string
	}
	latestAttempt := map[attemptKey]Object{}
	for _, v := range Arr(wireProjection["attempts"]) {
		a := Obj(v)
		key := attemptKey{runID: Text(a["runId"]), rootNodeID: Text(a["rootNodeId"])}
		prev, exists := latestAttempt[key]
		if !exists || integer(a["ordinal"]) >= integer(prev["ordinal"]) {
			latestAttempt[key] = a
		}
	}

	rawVisible := Arr(rawProjection["visibleTurnItems"])
	persistentBySource := map[string]bool{}
	for _, v := range rawVisible {
		row := Obj(v)
		item := Obj(row["item"])
		if isInlineWorkOutputItem(item) {
			persistentBySource[Text(row["sourceThreadId"])+":"+Text(row["sourceItemId"])] = true
		}
	}

	wireVisible := Arr(wireProjection["visibleTurnItems"])
	entries := make([]timelineEntry, len(wireVisible))
	for i, v := range wireVisible {
		row := Obj(v)
		item := Obj(row["item"])
		runID := Text(item["runId"])
		nodeID := Text(item["nodeId"])
		rootNodeID := nodeID
		if node, ok := nodesByID[nodeID]; ok && Text(node["rootNodeId"]) != "" {
			rootNodeID = Text(node["rootNodeId"])
		}
		var runStatus, attemptID, attemptStatus string
		if run, ok := runsByID[runID]; ok {
			runStatus = Text(run["status"])
		}
		if runID != "" && rootNodeID != "" {
			if att, ok := latestAttempt[attemptKey{runID: runID, rootNodeID: rootNodeID}]; ok {
				attemptID = Text(att["id"])
				attemptStatus = Text(att["status"])
			}
		}
		key := Text(row["sourceThreadId"]) + ":" + Text(row["sourceItemId"])
		entries[i] = timelineEntry{
			row:               row,
			canonicalPosition: i,
			runStatus:         runStatus,
			attemptID:         attemptID,
			attemptStatus:     attemptStatus,
			persistentOutput:  persistentBySource[key],
		}
	}
	return entries
}

// Queued inputs can precede the previous answer, and queue order may change.
// Move only overlapping prompts. Output and work retain their persisted order.
func groupOverlappingTurns(entries []timelineEntry, threadID string) []timelineEntry {
	starts := map[string]int{}
	firstOutput := map[string]int{}
	lastOutput := map[int]int{}
	for i, entry := range entries {
		if !isLocalRow(threadID, entry.row) {
			continue
		}
		item := Obj(entry.row["item"])
		id := Text(item["runId"])
		if id == "" {
			continue
		}
		if start, ok := starts[id]; ok {
			lastOutput[start] = i
			if _, found := firstOutput[id]; !found {
				firstOutput[id] = i
			}
		} else if isThreadHistoryTurnStart(item) {
			starts[id] = i
		}
	}
	var before map[int][]timelineEntry
	end := -1
	for i, entry := range entries {
		id := Text(Obj(entry.row["item"])["runId"])
		if start, ok := starts[id]; !ok || start != i {
			continue
		}
		if i > end {
			end = lastOutput[i]
			if firstOutput[id] <= i+1 {
				continue
			}
		}
		if before == nil {
			before = make(map[int][]timelineEntry)
		}
		target, answered := firstOutput[id]
		if !answered {
			target = end + 1
		}
		before[target] = append(before[target], entry)
		entries[i].row = nil
		end = max(end, lastOutput[i])
	}
	if before == nil {
		return entries
	}
	out := make([]timelineEntry, 0, len(entries))
	for i, entry := range entries {
		out = append(out, before[i]...)
		if entry.row != nil {
			out = append(out, entry)
		}
	}
	out = append(out, before[len(entries)]...)
	for i := range out {
		out[i].canonicalPosition = i
	}
	return out
}

func itemOrdinalOrPosition(row Object) int {
	item := Obj(row["item"])
	if n, ok := safeInteger(item["ordinal"]); ok {
		return int(n)
	}
	if n, ok := safeInteger(row["position"]); ok {
		return int(n)
	}
	return 0
}

func deferWorkTimelineEntries(entries []timelineEntry) []timelineEntry {
	blocked := map[string]bool{}
	for _, entry := range entries {
		item := Obj(entry.row["item"])
		runID := Text(item["runId"])
		if runID == "" {
			continue
		}
		kind := Text(item["type"])
		if kind == "run_interrupt_request" || kind == "run_interrupt_result" || (kind == "error" && Text(item["status"]) == "failed" && item["parentItemId"] == nil) {
			blocked[runID] = true
		}
	}

	segments := map[string]int{}
	type groupKey struct {
		sourceThreadID string
		runID          string
		segment        int
		attemptID      string
	}
	groups := map[groupKey][]int{}
	var groupOrder []groupKey

	for idx, entry := range entries {
		item := Obj(entry.row["item"])
		runID := Text(item["runId"])
		if runID == "" {
			continue
		}
		if Text(item["type"]) == "user_message" {
			segments[runID]++
		}
		if blocked[runID] || !isFoldableWorkEntry(entry) {
			continue
		}
		key := groupKey{
			sourceThreadID: Text(entry.row["sourceThreadId"]),
			runID:          runID,
			segment:        segments[runID],
			attemptID:      entry.attemptID,
		}
		if _, exists := groups[key]; !exists {
			groupOrder = append(groupOrder, key)
		}
		groups[key] = append(groups[key], idx)
	}

	omitted := map[int]bool{}
	anchors := map[int]timelineEntry{}
	for _, key := range groupOrder {
		idxs := groups[key]
		if len(idxs) <= InlineWorkItemLimit {
			continue
		}
		firstIdx := idxs[0]
		lastIdx := idxs[len(idxs)-1]
		first := entries[firstIdx]
		last := entries[lastIdx]
		for _, idx := range idxs[1:] {
			omitted[idx] = true
		}
		lastOrdinal := itemOrdinalOrPosition(last.row)
		cursor, err := EncodeHistoryCursor(
			0,
			Text(last.row["sourceThreadId"]),
			Text(last.row["sourceItemId"]),
			lastOrdinal,
			true,
		)
		if err != nil {
			continue
		}
		nextItem := shallowCloneObject(Obj(first.row["item"]))
		nextItem["deferredWork"] = Object{
			"cursor":      cursor,
			"itemCount":   len(idxs),
			"lastOrdinal": lastOrdinal,
		}
		nextRow := shallowCloneObject(first.row)
		nextRow["item"] = nextItem
		nextEntry := first
		nextEntry.row = nextRow
		anchors[firstIdx] = nextEntry
	}

	if len(omitted) == 0 {
		return entries
	}
	out := make([]timelineEntry, 0, len(entries)-len(omitted))
	for idx, entry := range entries {
		if omitted[idx] {
			continue
		}
		if anchor, ok := anchors[idx]; ok {
			out = append(out, anchor)
		} else {
			out = append(out, entry)
		}
	}
	return out
}

func threadHistoryTurnStarts(entries []timelineEntry) []bool {
	startedRuns := map[string]bool{}
	starts := make([]bool, len(entries))
	for i, entry := range entries {
		item := Obj(entry.row["item"])
		kind := Text(item["type"])
		if kind != "user_message" && kind != "notification" {
			continue
		}
		runID := Text(item["runId"])
		firstInput := runID != "" && !startedRuns[runID]
		if runID != "" {
			startedRuns[runID] = true
		}
		if kind == "notification" {
			starts[i] = firstInput
		} else {
			starts[i] = isThreadHistoryTurnStart(item)
		}
	}
	return starts
}

func findCursorEndIndex(entries []timelineEntry, cursor HistoryCursorPayload) int {
	for i, entry := range entries {
		st, si := Text(entry.row["sourceThreadId"]), Text(entry.row["sourceItemId"])
		if cursor.Hashed {
			st, si = cursorKey(st), cursorKey(si)
		}
		if st == cursor.St && si == cursor.Si {
			if cursor.Inclusive {
				return i + 1
			}
			return i
		}
	}
	for i, entry := range entries {
		if cursor.Inclusive {
			if Text(entry.row["sourceThreadId"]) == cursor.St && itemOrdinalOrPosition(entry.row) > cursor.P {
				return i
			}
		} else {
			if integer(entry.row["position"]) >= cursor.P {
				return i
			}
		}
	}
	return len(entries)
}

func rowPosition(row Object, fallback int) int {
	if n, ok := safeInteger(row["position"]); ok {
		return int(n)
	}
	return fallback
}

func renumberVisibleRows(entries []timelineEntry) []any {
	rows := make([]any, len(entries))
	for i, entry := range entries {
		if pos, ok := safeInteger(entry.row["position"]); ok && int(pos) == i {
			rows[i] = entry.row
		} else {
			next := shallowCloneObject(entry.row)
			next["position"] = i
			rows[i] = next
		}
	}
	return rows
}

func renumberTimelineEntries(entries []timelineEntry) []timelineEntry {
	out := make([]timelineEntry, len(entries))
	for i, entry := range entries {
		if pos, ok := safeInteger(entry.row["position"]); ok && int(pos) == i {
			out[i] = entry
		} else {
			next := shallowCloneObject(entry.row)
			next["position"] = i
			entry.row = next
			out[i] = entry
		}
	}
	return out
}

func rowByteLength(row Object) int {
	return jsonByteLength(row)
}

type timelinePageSelection struct {
	entries        []timelineEntry
	nextCursor     any
	hasMoreHistory bool
}

func selectOlderTimelinePage(
	entries []timelineEntry,
	exclusiveEnd int,
	snapshotSequence int64,
	policy HistoryPagePolicy,
	rowBytesFn func(Object) int,
) timelinePageSelection {
	end := exclusiveEnd
	if end > len(entries) {
		end = len(entries)
	}
	if end <= 0 {
		return timelinePageSelection{
			entries:        []timelineEntry{},
			nextCursor:     nil,
			hasMoreHistory: false,
		}
	}

	candidates := entries[:end]
	turnStarts := threadHistoryTurnStarts(candidates)
	hasUserTurn := false
	for _, entry := range candidates {
		if isThreadHistoryUserTurn(Obj(entry.row["item"])) {
			hasUserTurn = true
			break
		}
	}

	turnLimit := 0
	maxItems := policy.MaxItems
	if hasUserTurn {
		turnLimit = policy.MaxUserTurns
		if policy.MaxTurnItems > 0 {
			maxItems = policy.MaxTurnItems
		}
	}

	selected := make([]timelineEntry, 0, min(end, maxItems))
	encodedBytes := 0
	userTurns := 0
	rawTurns := 0

	for i := end - 1; i >= 0; i-- {
		entry := entries[i]
		if len(selected) > 0 && (len(selected) >= maxItems || (turnLimit > 0 && (userTurns >= turnLimit || rawTurns >= MaxRawTurns))) {
			break
		}
		rb := 0
		if rowBytesFn != nil {
			rb = rowBytesFn(entry.row)
		}
		if policy.initialWindow && len(selected) == 0 && entry.runStatus == "queued" && rb > policy.MaxEncodedBytes {
			// The queue control record remains available. Fetch the oversized body
			// on the first older page, where one item always makes progress.
			c, err := encodeHistoryPayload(HistoryCursorPayload{V: groupedHistoryVersion, Rows: policy.snapshotRows, Seq: snapshotSequence, St: Text(entry.row["sourceThreadId"]), Si: Text(entry.row["sourceItemId"]), P: rowPosition(entry.row, i), Inclusive: true})
			if err == nil {
				return timelinePageSelection{nextCursor: c, hasMoreHistory: true}
			}
		}
		if len(selected) > 0 && encodedBytes+rb > policy.MaxEncodedBytes {
			break
		}
		selected = append(selected, entry)
		encodedBytes += rb
		item := Obj(entry.row["item"])
		if isThreadHistoryUserTurn(item) && !(policy.initialWindow && isLive(entry.runStatus)) {
			userTurns++
		}
		if turnStarts[i] {
			rawTurns++
		}
	}

	if userTurns == 0 && len(selected) > policy.MaxItems && !(policy.initialWindow && rawTurns > 0) {
		selected = selected[:policy.MaxItems]
	}

	// Reverse into chronological order.
	for l, r := 0, len(selected)-1; l < r; l, r = l+1, r-1 {
		selected[l], selected[r] = selected[r], selected[l]
	}

	oldestIndex := -1
	var nextCursor any
	if len(selected) > 0 {
		oldest := selected[0]
		oldestThread := Text(oldest.row["sourceThreadId"])
		oldestItem := Text(oldest.row["sourceItemId"])
		for i, entry := range entries {
			if Text(entry.row["sourceThreadId"]) == oldestThread && Text(entry.row["sourceItemId"]) == oldestItem {
				oldestIndex = i
				break
			}
		}
		if oldestIndex > 0 {
			payload := HistoryCursorPayload{V: 1, Seq: snapshotSequence, St: oldestThread, Si: oldestItem, P: rowPosition(oldest.row, oldestIndex)}
			if policy.snapshotRows > 0 {
				payload.Rows = policy.snapshotRows
				payload.V = groupedHistoryVersion
				payload.Pinned = policy.pinned
			}
			if c, err := encodeHistoryPayload(payload); err == nil {
				nextCursor = c
			}
		}
	}

	return timelinePageSelection{
		entries:        renumberTimelineEntries(selected),
		nextCursor:     nextCursor,
		hasMoreHistory: oldestIndex > 0,
	}
}

// A page carries both the timeline card and its task record. Count both when
// selecting the window, but never charge an inherited row for a local task.
func withSubagentBytes(threadID string, records map[string]Object, measure func(Object) int) func(Object) int {
	if len(records) == 0 {
		return measure
	}
	return func(row Object) int {
		n := measure(row)
		item := Obj(row["item"])
		if row["sourceThreadId"] == threadID && item["type"] == "subagent" {
			if sub := records[Text(item["subagentId"])]; sub != nil {
				n += jsonByteLength(sub)
			}
		}
		return n
	}
}

func projectedRowBoundedSnapshotEncodedBytes(threadID string) func(Object) int {
	return func(row Object) int {
		rowBytes := jsonByteLength(row)
		if isLocalRow(threadID, row) {
			return rowBytes + jsonByteLength(row["item"])
		}
		return rowBytes
	}
}

func computeLatestLocalTurnOrdinal(turnItems []any) any {
	var latest any
	var maxOrd int64 = -1
	for _, v := range turnItems {
		item := Obj(v)
		if ord, ok := safeInteger(item["ordinal"]); ok {
			if latest == nil || ord > maxOrd {
				maxOrd = ord
				latest = ord
			}
		}
	}
	return latest
}

func pendingRequestIDsOf(projection Object) map[string]bool {
	out := map[string]bool{}
	for _, v := range Arr(projection["runtimeRequests"]) {
		req := Obj(v)
		if Text(req["status"]) == "pending" {
			out[Text(req["id"])] = true
		}
	}
	return out
}

func isRetainedDependency(item Object, pendingRequestIDs map[string]bool) bool {
	kind := Text(item["type"])
	if kind == "run_interrupt_request" {
		return true
	}
	if kind == "user_input_request" || kind == "approval_request" {
		return pendingRequestIDs[Text(item["requestId"])]
	}
	return false
}

func messagesForBoundedProjection(projection Object, turnItems []any) []any {
	retainedMessageIDs := map[string]bool{}
	for _, v := range turnItems {
		item := Obj(v)
		if msgID := Text(item["messageId"]); msgID != "" {
			retainedMessageIDs[msgID] = true
		}
	}

	var latestRun Object
	var latestOrd int64 = -1
	for _, v := range Arr(projection["runs"]) {
		run := Obj(v)
		ord, _ := safeInteger(run["ordinal"])
		if latestRun == nil || ord > latestOrd {
			latestRun = run
			latestOrd = ord
		}
	}

	retainedRunIDs := map[string]bool{}
	for _, v := range Arr(projection["runs"]) {
		run := Obj(v)
		status := Text(run["status"])
		if status == "queued" {
			continue
		}
		if (latestRun != nil && Text(run["id"]) == Text(latestRun["id"])) ||
			status == "preparing" ||
			status == "starting" ||
			status == "running" ||
			status == "waiting" {
			retainedRunIDs[Text(run["id"])] = true
			if umid := Text(run["userMessageId"]); umid != "" {
				retainedMessageIDs[umid] = true
			}
		}
	}

	kept := []any{}
	for _, v := range Arr(projection["messages"]) {
		msg := Obj(v)
		runID := Text(msg["runId"])
		if retainedMessageIDs[Text(msg["id"])] ||
			(runID != "" && retainedRunIDs[runID]) ||
			msg["delegatedCompletion"] != nil ||
			msg["workflowScript"] == true {
			kept = append(kept, msg)
		}
	}
	return kept
}

func missingInterruptRequests(all []timelineEntry, page []timelineEntry) []timelineEntry {
	runs := map[string]bool{}
	for _, entry := range page {
		item := Obj(entry.row["item"])
		if Text(item["type"]) == "run_interrupt_result" {
			if runID := Text(item["runId"]); runID != "" {
				runs[runID] = true
			}
		}
	}
	for _, entry := range page {
		item := Obj(entry.row["item"])
		if Text(item["type"]) == "run_interrupt_request" {
			if runID := Text(item["runId"]); runID != "" {
				delete(runs, runID)
			}
		}
	}
	if len(runs) == 0 {
		return nil
	}
	var missing []timelineEntry
	for _, entry := range all {
		item := Obj(entry.row["item"])
		if Text(item["type"]) == "run_interrupt_request" {
			if runID := Text(item["runId"]); runID != "" && runs[runID] {
				missing = append(missing, entry)
			}
		}
	}
	return missing
}

func BuildBoundedThreadProjection(rawProjection Object, snapshotSequence int64, deferWork bool) Object {
	return BuildBoundedThreadProjectionWithPolicy(rawProjection, snapshotSequence, deferWork, defaultHistoryPagePolicy)
}

func BuildBoundedThreadProjectionWithPolicy(rawProjection Object, snapshotSequence int64, deferWork bool, policy HistoryPagePolicy) Object {
	maxBytes := policy.MaxEncodedBytes
	if maxBytes <= 0 {
		maxBytes = MaxEncodedBytes
	}
	maxUserTurns := policy.MaxUserTurns
	if maxUserTurns <= 0 {
		maxUserTurns = DefaultMaxUserTurns
	}
	latestLocalTurnOrdinal := computeLatestLocalTurnOrdinal(Arr(rawProjection["turnItems"]))
	wire := ProjectThreadProjectionForWire(rawProjection)
	threadID := Text(Obj(wire["thread"])["id"])

	runOrdinals := map[string]int64{}
	for _, v := range Arr(wire["runs"]) {
		run := Obj(v)
		if ord, ok := safeInteger(run["ordinal"]); ok {
			runOrdinals[Text(run["id"])] = ord
		}
	}

	var latestTodoList Object
	var latestTodoOrdinal int64 = -1
	for _, v := range Arr(wire["plans"]) {
		plan := Obj(v)
		if Text(plan["kind"]) == "todo_list" && Text(plan["status"]) != "superseded" {
			if runID := Text(plan["runId"]); runID != "" {
				if ord, ok := runOrdinals[runID]; ok && ord >= latestTodoOrdinal {
					latestTodoList = plan
					latestTodoOrdinal = ord
				}
			}
		}
	}

	controlPlans := []any{}
	for _, v := range Arr(wire["plans"]) {
		plan := Obj(v)
		if Text(plan["status"]) == "active" || (latestTodoList != nil && Text(plan["id"]) == Text(latestTodoList["id"])) {
			controlPlans = append(controlPlans, plan)
		}
	}
	controlHandoffs := []any{}
	for _, v := range Arr(wire["contextHandoffs"]) {
		handoff := Obj(v)
		st := Text(handoff["status"])
		if st == "pending" || st == "ready" {
			controlHandoffs = append(controlHandoffs, handoff)
		}
	}

	controlProjection := shallowCloneObject(wire)
	controlProjection["plans"] = controlPlans
	controlProjection["contextHandoffs"] = controlHandoffs

	// Only page out completed native tasks that can be recovered from a local
	// history card. Active and linked tasks remain available outside the window.
	paged := map[string]Object{}
	if tasks := Arr(wire["subagents"]); len(tasks) > 0 {
		cards := map[string]Object{}
		for _, v := range Arr(wire["visibleTurnItems"]) {
			row := Obj(v)
			item := Obj(row["item"])
			if row["sourceThreadId"] == threadID && item["type"] == "subagent" && item["origin"] == "provider_native" && item["childThreadId"] == nil {
				cards[Text(item["subagentId"])] = item
			}
		}
		controlTasks := []any{}
		for _, v := range tasks {
			sub := Obj(v)
			id := Text(sub["id"])
			if sub["completedAt"] != nil && sameSubagentTask(cards[id], sub, threadID) {
				paged[id] = sub
			} else {
				controlTasks = append(controlTasks, sub)
			}
		}
		controlProjection["subagents"] = controlTasks
	}
	pendingRequestIDs := pendingRequestIDsOf(controlProjection)
	dependencyReserve := 0
	for _, v := range Arr(controlProjection["turnItems"]) {
		item := Obj(v)
		if isRetainedDependency(item, pendingRequestIDs) {
			dependencyReserve += jsonByteLength(item)
		}
	}

	budgetProbe := shallowCloneObject(controlProjection)
	budgetProbe["messages"] = []any{}
	budgetProbe["turnItems"] = []any{}
	budgetProbe["visibleTurnItems"] = []any{}
	controlBytes := jsonByteLength(budgetProbe)

	halfMinusReserve := max(0, maxBytes/2-dependencyReserve)
	remaining := maxBytes - dependencyReserve - controlBytes - 1024
	windowBudget := max(halfMinusReserve, remaining)

	entries := groupOverlappingTurns(buildTimelineEntries(rawProjection, wire), threadID)
	snapshotRows := len(entries)
	if deferWork {
		entries = deferWorkTimelineEntries(entries)
	}

	windowPolicy := defaultHistoryPagePolicy
	windowPolicy.initialWindow = true
	windowPolicy.snapshotRows = snapshotRows
	windowPolicy.MaxUserTurns = maxUserTurns
	windowPolicy.MaxEncodedBytes = windowBudget
	rowBytes := projectedRowBoundedSnapshotEncodedBytes(threadID)
	queued := map[string]bool{}
	for _, v := range Arr(wire["runs"]) {
		if run := Obj(v); run["status"] == "queued" {
			queued[Text(run["id"])] = true
		}
	}
	if len(queued) > 0 {
		windowPolicy.MaxEncodedBytes = max(0, remaining)
	}
	queuedMessages := map[string]Object{}
	for _, v := range Arr(wire["messages"]) {
		if msg := Obj(v); queued[Text(msg["runId"])] {
			queuedMessages[Text(msg["id"])] = msg
		}
	}
	measure := withSubagentBytes(threadID, paged, func(row Object) int {
		n := rowBytes(row)
		if msg := queuedMessages[Text(Obj(row["item"])["messageId"])]; msg != nil {
			n += jsonByteLength(msg)
		}
		return n
	})
	window := selectOlderTimelinePage(entries, len(entries), snapshotSequence, windowPolicy, measure)
	// If queue or work rows consumed the budget, reserve the latest active
	// answer first. Carry its ID through older pages until they pass it.
	for i := len(entries) - 1; i >= 0 && window.hasMoreHistory; i-- {
		entry := entries[i]
		if entry.runStatus == "queued" || !isLive(entry.runStatus) || !isLocalRow(threadID, entry.row) || Obj(entry.row["item"])["type"] != "assistant_message" {
			continue
		}
		if i < len(entries)-len(window.entries) {
			copy(entries[i:], entries[i+1:])
			entries[len(entries)-1] = entry
			windowPolicy.pinned = cursorKey(Text(entry.row["sourceItemId"]))
			window = selectOlderTimelinePage(entries, len(entries), snapshotSequence, windowPolicy, measure)
			copy(window.entries[1:], window.entries[:len(window.entries)-1])
			window.entries[0] = entry
		}
		break
	}

	visibleTurnItems := renumberVisibleRows(window.entries)

	turnItems := []any{}
	seenItemIDs := map[string]bool{}
	for _, v := range visibleTurnItems {
		row := Obj(v)
		if !isLocalRow(threadID, row) {
			continue
		}
		item := Obj(row["item"])
		id := Text(item["id"])
		if !seenItemIDs[id] {
			seenItemIDs[id] = true
			turnItems = append(turnItems, item)
		}
	}
	visibleLocalIDs := map[string]bool{}
	for _, v := range visibleTurnItems {
		row := Obj(v)
		if isLocalRow(threadID, row) {
			visibleLocalIDs[Text(row["sourceItemId"])] = true
		}
	}
	for _, v := range Arr(controlProjection["turnItems"]) {
		item := Obj(v)
		if !isRetainedDependency(item, pendingRequestIDs) {
			continue
		}
		id := Text(item["id"])
		if visibleLocalIDs[id] || seenItemIDs[id] {
			continue
		}
		seenItemIDs[id] = true
		turnItems = append(turnItems, item)
	}

	visibleSubagentIDs := map[string]bool{}
	visiblePlanIDs := map[string]bool{}
	visibleHandoffIDs := map[string]bool{}
	for _, v := range turnItems {
		item := Obj(v)
		kind := Text(item["type"])
		if kind == "subagent" {
			visibleSubagentIDs[Text(item["subagentId"])] = true
		} else if kind == "proposed_plan" || kind == "todo_list" {
			if pid := Text(item["planId"]); pid != "" {
				visiblePlanIDs[pid] = true
			}
		} else if kind == "handoff" {
			if hid := Text(item["contextHandoffId"]); hid != "" {
				visibleHandoffIDs[hid] = true
			}
		}
	}

	plans := []any{}
	for _, v := range Arr(wire["plans"]) {
		plan := Obj(v)
		pid := Text(plan["id"])
		isControl := Text(plan["status"]) == "active" || (latestTodoList != nil && pid == Text(latestTodoList["id"]))
		if !isControl && !visiblePlanIDs[pid] {
			continue
		}
		if isControl {
			plans = append(plans, plan)
		} else {
			p := shallowCloneObject(plan)
			if Text(p["kind"]) == "proposed_plan" {
				p["markdown"] = ""
			} else {
				delete(p, "explanation")
			}
			p["detailInTurnItem"] = true
			plans = append(plans, p)
		}
	}

	handoffs := []any{}
	for _, v := range Arr(wire["contextHandoffs"]) {
		handoff := Obj(v)
		hid := Text(handoff["id"])
		st := Text(handoff["status"])
		isControl := st == "pending" || st == "ready"
		if !isControl && !visibleHandoffIDs[hid] {
			continue
		}
		if isControl {
			handoffs = append(handoffs, handoff)
		} else {
			h := shallowCloneObject(handoff)
			h["summaryText"] = ""
			h["detailInTurnItem"] = true
			handoffs = append(handoffs, h)
		}
	}

	boundedProjection := shallowCloneObject(controlProjection)
	if len(paged) > 0 {
		allTasks := Arr(wire["subagents"])
		retainedOlder := map[string]bool{}
		olderBytes := 0
		olderSubagentCap := MaxRetainedOlderSubagentBytes
		if maxBytes < MaxEncodedBytes {
			olderSubagentCap = min(olderSubagentCap, maxBytes/4)
		}
		for i := len(allTasks) - 1; i >= 0; i-- {
			sub := Obj(allTasks[i])
			id := Text(sub["id"])
			if paged[id] == nil || visibleSubagentIDs[id] {
				continue
			}
			size := jsonByteLength(sub)
			if olderBytes+size > olderSubagentCap {
				break
			}
			retainedOlder[id] = true
			olderBytes += size
		}
		tasks := []any{}
		for _, v := range allTasks {
			id := Text(Obj(v)["id"])
			if paged[id] == nil || visibleSubagentIDs[id] || retainedOlder[id] {
				tasks = append(tasks, v)
			}
		}
		boundedProjection["subagents"] = tasks
	}
	boundedProjection["plans"] = plans
	boundedProjection["contextHandoffs"] = handoffs
	boundedProjection["messages"] = messagesForBoundedProjection(controlProjection, turnItems)
	boundedProjection["turnItems"] = turnItems
	boundedProjection["visibleTurnItems"] = visibleTurnItems

	return Object{
		"snapshotSequence":       snapshotSequence,
		"projection":             boundedProjection,
		"historyCursor":          window.nextCursor,
		"hasMoreHistory":         window.hasMoreHistory,
		"latestLocalTurnOrdinal": latestLocalTurnOrdinal,
	}
}

func formatBoundedEnvelope(bounded Object, compactTurnItems, dedupeBodies, compactIds bool) Object {
	out := shallowCloneObject(bounded)
	projection := Obj(out["projection"])
	if dedupeBodies {
		projection = DedupeSnapshotBodies(projection)
	}
	if compactTurnItems {
		if compacted, omitted := OmitLocalVisibleTurnItems(projection); omitted {
			projection = compacted
			out["turnItemsOmitLocalVisible"] = true
		}
	}
	out["projection"] = projection
	if compactIds {
		out = EncodeRecordIdTable(out, "projection")
	}
	return out
}

func loadActiveThreadInTx(tx *store.Tx, id string) (Object, int64, error) {
	p, err := tx.Get("thread", id)
	if err != nil {
		return nil, 0, err
	}
	if Obj(p["thread"])["deletedAt"] != nil {
		return nil, 0, store.ErrNotFound
	}
	return store.NormalizeThreadProjection(p), tx.Sequence(), nil
}

// BuildThreadStreamSnapshotItem builds the WS subscribeThread initial snapshot stream item.
func BuildThreadStreamSnapshotItem(normalized Object, seq int64, acceptBounded bool, opts BoundedThreadOptions) Object {
	if acceptBounded {
		bounded := BuildBoundedThreadProjectionWithPolicy(normalized, seq, opts.DeferWork, opts.PagePolicy())
		item := formatBoundedEnvelope(bounded, opts.CompactTurnItems, opts.DedupeBodies, opts.CompactIds)
		item["kind"] = "snapshot"
		return item
	}
	projection := ProjectThreadProjectionForWire(normalized)
	if opts.DedupeBodies {
		projection = DedupeSnapshotBodies(projection)
	}
	return Object{
		"kind":             "snapshot",
		"snapshotSequence": seq,
		"projection":       projection,
	}
}

const maxBoundedSnapshotCacheEntries = 32

type boundedSnapshotCacheKey struct {
	threadID            string
	rev                 uint64
	opts                BoundedThreadOptions
	olderSubagentBudget int
}

type boundedSnapshotCacheEntry struct {
	key      boundedSnapshotCacheKey
	envelope Object
}

func reencodeHistoryCursorSequence(cursor string, seq int64) string {
	if cursor == "" {
		return ""
	}
	payload, err := DecodeHistoryCursor(cursor)
	if err != nil || payload.Seq == seq {
		return cursor
	}
	payload.Seq = seq
	reencoded, err := encodeHistoryPayload(payload)
	if err != nil {
		return cursor
	}
	return reencoded
}

func cloneCachedBoundedEnvelope(cached Object, seq int64, withSnapshotKind bool) Object {
	out := shallowCloneObject(cached)
	out["snapshotSequence"] = seq
	if cur := Text(out["historyCursor"]); cur != "" {
		out["historyCursor"] = reencodeHistoryCursorSequence(cur, seq)
	}
	if withSnapshotKind {
		out["kind"] = "snapshot"
	} else {
		delete(out, "kind")
	}
	return out
}

func (e *Engine) getBoundedSnapshotCache(key boundedSnapshotCacheKey) Object {
	if key.rev == 0 {
		return nil
	}
	e.boundedCacheMu.Lock()
	defer e.boundedCacheMu.Unlock()
	for i, entry := range e.boundedCache {
		if entry.key == key {
			if i != len(e.boundedCache)-1 {
				copy(e.boundedCache[i:], e.boundedCache[i+1:])
				e.boundedCache[len(e.boundedCache)-1] = entry
			}
			return entry.envelope
		}
	}
	return nil
}

func (e *Engine) putBoundedSnapshotCache(key boundedSnapshotCacheKey, envelope Object) {
	if key.rev == 0 {
		return
	}
	stored := shallowCloneObject(envelope)
	delete(stored, "kind")
	e.boundedCacheMu.Lock()
	defer e.boundedCacheMu.Unlock()
	for i, entry := range e.boundedCache {
		if entry.key == key {
			copy(e.boundedCache[i:], e.boundedCache[i+1:])
			e.boundedCache[len(e.boundedCache)-1] = boundedSnapshotCacheEntry{key: key, envelope: stored}
			return
		}
	}
	if len(e.boundedCache) >= maxBoundedSnapshotCacheEntries {
		copy(e.boundedCache, e.boundedCache[1:])
		e.boundedCache[len(e.boundedCache)-1] = boundedSnapshotCacheEntry{key: key, envelope: stored}
		return
	}
	e.boundedCache = append(e.boundedCache, boundedSnapshotCacheEntry{key: key, envelope: stored})
}

func (e *Engine) loadBoundedSnapshot(ctx context.Context, id string, opts BoundedThreadOptions, withSnapshotKind bool) (Object, int64, error) {
	cacheKey := boundedSnapshotCacheKey{threadID: id, opts: opts, olderSubagentBudget: MaxRetainedOlderSubagentBytes}
	var hit Object
	var rawJSON []byte
	var seq int64
	var rev uint64
	err := e.Store.View(ctx, func(tx *store.Tx) error {
		seq = tx.Sequence()
		rev = tx.ThreadRevision(id)
		cacheKey.rev = rev
		if rev != 0 {
			if cached := e.getBoundedSnapshotCache(cacheKey); cached != nil {
				rec, sErr := tx.Get("thread_shell", id)
				if sErr == nil {
					if rec["deletedAt"] != nil {
						return store.ErrNotFound
					}
					hit = cloneCachedBoundedEnvelope(cached, seq, withSnapshotKind)
					return nil
				}
				if !errors.Is(sErr, store.ErrNotFound) {
					return sErr
				}
			}
		}
		var err error
		rawJSON, err = tx.ThreadBytes(id)
		return err
	})
	if err != nil {
		return nil, 0, err
	}
	if hit != nil {
		return hit, seq, nil
	}
	var p Object
	if err := json.Unmarshal(rawJSON, &p); err != nil {
		return nil, 0, err
	}
	if Obj(p["thread"])["deletedAt"] != nil {
		return nil, 0, store.ErrNotFound
	}
	normalized := store.NormalizeDecodedThreadProjection(p)
	bounded := BuildBoundedThreadProjectionWithPolicy(normalized, seq, opts.DeferWork, opts.PagePolicy())
	formatted := formatBoundedEnvelope(bounded, opts.CompactTurnItems, opts.DedupeBodies, opts.CompactIds)
	e.putBoundedSnapshotCache(cacheKey, formatted)
	return cloneCachedBoundedEnvelope(formatted, seq, withSnapshotKind), seq, nil
}

func (e *Engine) GetBoundedThread(ctx context.Context, id string, opts BoundedThreadOptions) (Object, error) {
	out, _, err := e.loadBoundedSnapshot(ctx, id, opts, false)
	return out, err
}

// CanResumeBoundedThread reports whether a client holding a cached thread at `after`
// can skip downloading a full bounded snapshot and replay deltas over WebSocket instead.
func (e *Engine) CanResumeBoundedThread(ctx context.Context, id string, after int64) (bool, error) {
	if after <= 0 {
		return false, nil
	}
	resumable := false
	err := e.Store.View(ctx, func(tx *store.Tx) error {
		exists, err := tx.Has("thread", id)
		if err != nil || !exists {
			return err
		}
		retained, err := tx.RetainsCursor(after)
		if err != nil || !retained {
			return err
		}
		if after >= tx.Sequence() {
			resumable = true
			return nil
		}
		replayable, err := tx.ThreadReplayStats(id, after, 256, 2<<20)
		if err != nil {
			return err
		}
		resumable = replayable
		return nil
	})
	return resumable, err
}

// GetThreadStreamSnapshot reads the current thread snapshot item and sequence inside one store view.
func (e *Engine) GetThreadStreamSnapshot(ctx context.Context, id string, acceptBounded bool, opts BoundedThreadOptions) (Object, int64, error) {
	if acceptBounded {
		return e.loadBoundedSnapshot(ctx, id, opts, true)
	}
	var rawJSON []byte
	var seq int64
	err := e.Store.View(ctx, func(tx *store.Tx) error {
		var err error
		rawJSON, err = tx.ThreadBytes(id)
		if err != nil {
			return err
		}
		seq = tx.Sequence()
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	var p Object
	if err := json.Unmarshal(rawJSON, &p); err != nil {
		return nil, 0, err
	}
	if Obj(p["thread"])["deletedAt"] != nil {
		return nil, 0, store.ErrNotFound
	}
	normalized := store.NormalizeDecodedThreadProjection(p)
	item := BuildThreadStreamSnapshotItem(normalized, seq, false, opts)
	return item, seq, nil
}

func olderHistoryPagePolicy(entries []timelineEntry, cursor HistoryCursorPayload, throughEntryID string) HistoryPagePolicy {
	policy := HistoryPagePolicy{
		MaxUserTurns:    OlderUserTurnLimit,
		MaxItems:        DefaultMaxItems,
		MaxTurnItems:    DefaultMaxTurnItems,
		MaxEncodedBytes: MaxEncodedBytes,
	}
	if throughEntryID == "" {
		return policy
	}
	anchorIndex := findCursorEndIndex(entries, cursor)
	targetIndex := -1
	for i, entry := range entries {
		item := Obj(entry.row["item"])
		entryID := Text(item["messageId"])
		if entryID == "" {
			entryID = Text(item["id"])
		}
		if entryID == throughEntryID {
			targetIndex = i
			break
		}
	}
	if targetIndex < 0 || targetIndex >= anchorIndex {
		return policy
	}
	turns := 0
	for i := targetIndex; i < anchorIndex; i++ {
		if isThreadHistoryUserTurn(Obj(entries[i].row["item"])) {
			turns++
		}
	}
	extra := 1
	if isThreadHistoryUserTurn(Obj(entries[targetIndex].row["item"])) {
		extra = 0
	}
	policy.MaxUserTurns = min(OlderUserTurnLimit*2, max(OlderUserTurnLimit, turns+extra))
	policy.MaxItems *= 2
	policy.MaxTurnItems *= 2
	return policy
}

func (e *Engine) GetThreadHistoryPage(ctx context.Context, id string, opts ThreadHistoryOptions) (Object, error) {
	cursor, err := DecodeHistoryCursor(opts.Cursor)
	if err != nil {
		return nil, err
	}
	switch opts.View {
	case "", "conversation", "activity", "work":
	default:
		return nil, ErrInvalidHistoryView
	}

	var rawJSON []byte
	var seq int64
	err = e.Store.View(ctx, func(tx *store.Tx) error {
		var err error
		rawJSON, err = tx.ThreadBytes(id)
		if err != nil {
			return err
		}
		seq = tx.Sequence()
		return nil
	})
	if err != nil {
		return nil, err
	}
	var p Object
	if err := json.Unmarshal(rawJSON, &p); err != nil {
		return nil, err
	}
	if Obj(p["thread"])["deletedAt"] != nil {
		return nil, store.ErrNotFound
	}
	raw := store.NormalizeDecodedThreadProjection(p)
	wire := ProjectThreadProjectionForWire(raw)
	indexed := buildTimelineEntries(raw, wire)
	if cursor.V == groupedHistoryVersion {
		// A later queue promotion can append output in a different run order.
		// Only regroup rows present when this history window was opened.
		indexed = indexed[:min(len(indexed), cursor.Rows)]
		indexed = groupOverlappingTurns(indexed, id)
	}
	if cursor.Pinned != "" {
		for i, entry := range indexed {
			if isLocalRow(id, entry.row) && cursorKey(Text(entry.row["sourceItemId"])) == cursor.Pinned {
				copy(indexed[i:], indexed[i+1:])
				indexed[len(indexed)-1] = entry
				for j := i; j < len(indexed); j++ {
					indexed[j].canonicalPosition = j
				}
				break
			}
		}
	}
	tasks := map[string]Object{}
	for _, v := range Arr(wire["subagents"]) {
		sub := Obj(v)
		if sub["threadId"] == id {
			tasks[Text(sub["id"])] = sub
		}
	}
	pageBytes := withSubagentBytes(id, tasks, rowByteLength)

	var page timelinePageSelection
	var finalEntries []timelineEntry

	if opts.View == "work" {
		end := findCursorEndIndex(indexed, cursor)
		start := -1
		for i, entry := range indexed {
			if Text(entry.row["sourceItemId"]) == opts.ThroughEntryID {
				start = i
				break
			}
		}
		if start < 0 || start >= end {
			return nil, ErrInvalidHistoryCursor
		}
		anchor := indexed[start]
		anchorSourceThread := Text(anchor.row["sourceThreadId"])
		anchorRunID := Text(Obj(anchor.row["item"])["runId"])
		workItems := []timelineEntry{}
		for i := start; i < end; i++ {
			entry := indexed[i]
			item := Obj(entry.row["item"])
			if Text(entry.row["sourceThreadId"]) == anchorSourceThread &&
				Text(item["runId"]) == anchorRunID &&
				entry.attemptID == anchor.attemptID &&
				!entry.persistentOutput &&
				isDeferrableWorkItem(item) {
				workItems = append(workItems, entry)
			}
		}
		policy := defaultHistoryPagePolicy
		policy.snapshotRows = cursor.Rows
		policy.pinned = cursor.Pinned
		page = selectOlderTimelinePage(workItems, len(workItems), seq, policy, rowByteLength)
		finalEntries = page.entries
	} else {
		historyItems := indexed
		if opts.DeferWork {
			historyItems = deferWorkTimelineEntries(indexed)
		}
		policy := olderHistoryPagePolicy(indexed, cursor, opts.ThroughEntryID)
		policy.snapshotRows = cursor.Rows
		policy.pinned = cursor.Pinned
		rawEnd := findCursorEndIndex(indexed, cursor)
		end := len(historyItems)
		if rawEnd < len(indexed) {
			cursorCanon := indexed[rawEnd].canonicalPosition
			found := -1
			for i, entry := range historyItems {
				if entry.canonicalPosition >= cursorCanon {
					found = i
					break
				}
			}
			if found >= 0 {
				end = found
			}
		}
		firstPassRowBytes := pageBytes
		if opts.View == "conversation" {
			firstPassRowBytes = nil
		}
		page = selectOlderTimelinePage(historyItems, end, seq, policy, firstPassRowBytes)

		if opts.View == "conversation" {
			lastCanon := -1
			if len(page.entries) > 0 {
				lastCanon = page.entries[len(page.entries)-1].canonicalPosition
			}
			endPos := lastCanon + 1
			hasUserTurns := false
			for _, entry := range indexed {
				if entry.canonicalPosition < endPos && isThreadHistoryUserTurn(Obj(entry.row["item"])) {
					hasUserTurns = true
					break
				}
			}
			items := page.entries
			if hasUserTurns {
				filtered := make([]timelineEntry, 0, len(page.entries))
				for _, entry := range page.entries {
					if isConversationHistoryItem(Obj(entry.row["item"])) {
						filtered = append(filtered, entry)
					}
				}
				items = filtered
			}
			bounded := selectOlderTimelinePage(items, len(items), seq, policy, pageBytes)
			requests := missingInterruptRequests(indexed, bounded.entries)
			merged := make([]timelineEntry, 0, len(requests)+len(bounded.entries))
			merged = append(merged, requests...)
			merged = append(merged, bounded.entries...)
			merged = renumberTimelineEntries(merged)
			filteredRows := make([]timelineEntry, 0, len(merged))
			for _, entry := range merged {
				if isConversationHistoryItem(Obj(entry.row["item"])) {
					filteredRows = append(filteredRows, entry)
				}
			}
			finalEntries = filteredRows
			if bounded.hasMoreHistory {
				page.nextCursor = bounded.nextCursor
				page.hasMoreHistory = true
			}
		} else {
			requests := missingInterruptRequests(indexed, page.entries)
			merged := make([]timelineEntry, 0, len(requests)+len(page.entries))
			merged = append(merged, requests...)
			merged = append(merged, page.entries...)
			finalEntries = renumberTimelineEntries(merged)
		}
	}

	subagentIDs := map[string]bool{}
	rows := make([]any, len(finalEntries))
	for i, entry := range finalEntries {
		rows[i] = entry.row
		item := Obj(entry.row["item"])
		if Text(item["type"]) == "subagent" && Text(entry.row["sourceThreadId"]) == id {
			if sid := Text(item["subagentId"]); sid != "" {
				subagentIDs[sid] = true
			}
		}
	}

	subagents := []any{}
	if len(subagentIDs) > 0 {
		for _, v := range Arr(wire["subagents"]) {
			sub := Obj(v)
			if sub["threadId"] == id && subagentIDs[Text(sub["id"])] {
				subagents = append(subagents, sub)
			}
		}
	}

	out := Object{
		"snapshotSequence": seq,
		"items":            rows,
		"nextCursor":       page.nextCursor,
		"hasMoreHistory":   page.hasMoreHistory,
	}
	if len(subagents) > 0 {
		out["subagents"] = subagents
	}
	if opts.CompactIds {
		out = EncodeRecordIdTable(out, "")
	}
	return out, nil
}

func coalescibleUpdateKey(ev Object) string {
	evType := Text(ev["type"])
	prefix := Text(ev["threadId"]) + "\x00" + Text(ev["runId"]) + "\x00" + evType
	payload := Obj(ev["payload"])
	switch evType {
	case "message.updated":
		streaming, _ := payload["streaming"].(bool)
		if Text(payload["role"]) == "assistant" && streaming {
			return prefix + "\x00" + Text(payload["id"])
		}
		return ""
	case "turn-item.updated":
		if Text(payload["status"]) != "running" {
			return ""
		}
		itemType := Text(payload["type"])
		switch itemType {
		case "assistant_message", "reasoning":
			streaming, _ := payload["streaming"].(bool)
			if !streaming {
				return ""
			}
		case "command_execution", "file_change", "file_search", "web_search", "dynamic_tool":
		default:
			return ""
		}
		return prefix + "\x00" + itemType + "\x00" + Text(payload["id"])
	default:
		return ""
	}
}

// CoalesceThreadReplayEvents slices after the latest deletion, supersedes intermediate
// streaming updates like ThreadLiveEventCoalescer.ts, projects each event for wire,
// and reports whether any surviving domain event is thread.created.
func CoalesceThreadReplayEvents(events []store.Event) ([]Object, bool) {
	domain := make([]store.Event, 0, len(events))
	lastDeletion := -1
	for _, ev := range events {
		if ev.Kind != "domain" {
			continue
		}
		if Text(ev.Body["type"]) == "thread.deleted" {
			lastDeletion = len(domain)
		}
		domain = append(domain, ev)
	}
	if lastDeletion >= 0 {
		domain = domain[lastDeletion:]
	}

	hasThreadCreated := false
	latestUpdates := map[string]int{}
	superseded := map[int]bool{}
	pendingKeys := map[string]string{}
	for i, ev := range domain {
		evType := Text(ev.Body["type"])
		if evType == "thread.created" {
			hasThreadCreated = true
		}
		key := coalescibleUpdateKey(ev.Body)
		if key == "" {
			clear(latestUpdates)
			clear(pendingKeys)
			continue
		}
		if prevKey, ok := pendingKeys[evType]; ok && prevKey != key {
			clear(latestUpdates)
		}
		pendingKeys[evType] = key
		if prevIdx, ok := latestUpdates[key]; ok {
			superseded[prevIdx] = true
		}
		latestUpdates[key] = i
	}

	items := make([]Object, 0, len(domain))
	for i, ev := range domain {
		if superseded[i] {
			continue
		}
		items = append(items, Object{
			"kind":     "event",
			"sequence": ev.Sequence,
			"event":    ProjectDomainEventForWire(ev.Body),
		})
	}
	return items, hasThreadCreated
}
