package orchestration

import (
	"encoding/json"
	"errors"
	"strings"

	"t3lite.local/server/internal/store"
)

const maxForkHandoffBytes = 64 << 10

type handoffMessage struct {
	Role string `json:"role"`
	Text string `json:"text"`
}

type handoffWindow struct {
	Messages []handoffMessage `json:"messages"`
	Omitted  int              `json:"omittedItems,omitempty"`
}

func readHandoff(raw string) (handoffWindow, error) {
	var window handoffWindow
	var err error
	if len(raw) > maxForkHandoffBytes {
		return window, errors.New("invalid conversation handoff")
	}
	if strings.HasPrefix(raw, "[") {
		// Pending transfers written before coverage metadata used a bare array.
		err = json.Unmarshal([]byte(raw), &window.Messages)
	} else {
		err = json.Unmarshal([]byte(raw), &window)
	}
	if err != nil || window.Messages == nil || window.Omitted < 0 {
		return handoffWindow{}, errors.New("invalid conversation handoff")
	}
	return window, nil
}

// Match the client-runtime handoff budget: prefer the latest exchange and
// opening question, then fill with intact recent messages in original order.
func (w handoffWindow) encode() (string, error) {
	all := w.Messages
	selected := make([]bool, len(all))
	w.Messages = []handoffMessage{}
	w.Omitted += len(all)
	header, err := json.Marshal(w)
	if err != nil {
		return "", err
	}
	remaining := maxForkHandoffBytes - len(header)
	try := func(i int) {
		if i < 0 || selected[i] || len(all[i].Text) > remaining {
			return
		}
		encoded, err := json.Marshal(all[i])
		if err != nil || len(encoded)+1 > remaining {
			return
		}
		remaining -= len(encoded) + 1
		selected[i] = true
		w.Omitted--
	}
	firstUser, lastUser, lastReply := -1, -1, -1
	for i, m := range all {
		if m.Role == "user" {
			if firstUser < 0 {
				firstUser = i
			}
			lastUser = i
		} else if m.Role == "assistant" {
			lastReply = i
		}
	}
	try(lastUser)
	try(lastReply)
	try(firstUser)
	for i := len(all) - 1; i >= 0; i-- {
		try(i)
	}
	for i, keep := range selected {
		if keep {
			w.Messages = append(w.Messages, all[i])
		}
	}
	data, err := json.Marshal(w)
	return string(data), err
}

func handoffTerminal(run Object) bool {
	switch run["status"] {
	case "completed", "failed", "interrupted", "cancelled":
		return true
	case "waiting":
		// Waiting on an approval is live; waiting on checkpoint capture is not.
		return run["completedAt"] != nil
	}
	return false
}

func handoffVisible(row Object) bool {
	return row["hidden"] != true && row["private"] != true && row["streaming"] != true &&
		row["idleCompaction"] == nil && (row["visibility"] == nil || row["visibility"] == "local")
}

// A scheduled fresh run is a side conversation. Only a started, ordinary
// fresh run cuts off history, even if the provider subsequently failed.
func contextBoundaryOrdinal(p Object) int {
	boundary := 0
	var scheduled map[string]bool
	for _, value := range Arr(p["runs"]) {
		r := Obj(value)
		if r["freshContext"] != true || r["status"] == "queued" || (r["status"] == "cancelled" && r["startedAt"] == nil) {
			continue
		}
		if scheduled == nil {
			scheduled = map[string]bool{}
			for _, v := range Arr(p["messages"]) {
				if m := Obj(v); m["scheduledTaskId"] != nil {
					scheduled[Text(m["id"])] = true
				}
			}
		}
		if !scheduled[Text(r["userMessageId"])] {
			boundary = max(boundary, integer(r["ordinal"]))
		}
	}
	return boundary
}

func retireConversation(tx *store.Tx, p Object, req *RunRequest) error {
	for _, key := range []string{"nativeResumeId", "nativeResumeInstance", "nativeFork", "forkHandoff", "mergeHandoffs", "providerHandoff"} {
		delete(p, key)
	}
	Obj(p["thread"])["activeProviderThreadId"] = nil
	for _, value := range Arr(p["contextTransfers"]) {
		transfer := Obj(value)
		if transfer["targetThreadId"] != req.ThreadID || transfer["status"] != "pending" || (transfer["type"] != "fork" && transfer["type"] != "merge_back") {
			continue
		}
		transfer["status"], transfer["updatedAt"] = "superseded", Now()
		if err := emit(tx, req.ThreadID, "context-transfer.updated", transfer); err != nil {
			return err
		}
	}
	return nil
}

// coreSwitch builds its handoff from the entire visible timeline. Rebuild it
// from run IDs because the serialized handoff messages no longer have IDs.
func prepareConversation(tx *store.Tx, p, run, message Object, req *RunRequest) error {
	if run["freshContext"] == true {
		req.ResumeID, req.FreshContext = "", true
		if message["scheduledTaskId"] != nil {
			return nil
		}
		return retireConversation(tx, p, req)
	}
	boundary := contextBoundaryOrdinal(p)
	if boundary > 0 {
		// Switching back can restore a binding from before the reset.
		thread := Obj(p["thread"])
		binding := find(p, "providerThreads", Text(thread["activeProviderThreadId"]))
		if binding != nil && integer(binding["firstRunOrdinal"]) < boundary {
			thread["activeProviderThreadId"] = nil
			delete(p, "nativeResumeId")
			req.ResumeID = ""
		}
	}
	req.FreshContext = p["workspaceChanged"] == true
	if req.FreshContext || (p["nativeResumeInstance"] != nil && p["nativeResumeInstance"] != req.ProviderInstanceID) {
		req.ResumeID = ""
	}
	// An empty resume ID alone lets the provider manager reuse a cached session.
	if boundary > 0 && req.ResumeID == "" {
		req.FreshContext = true
	}
	if err := consumeForkHandoffs(tx, p, req); err != nil {
		return err
	}
	if req.ResumeID == "" && p["nativeResumeInstance"] == req.ProviderInstanceID {
		req.FreshContext = true
	}
	if handoff := Obj(p["providerHandoff"]); handoff["targetInstanceId"] == req.ProviderInstanceID {
		// Upgrade old, unbounded snapshots and rebuild a full brief if the
		// continuation binding was invalidated after the selection was made.
		if integer(handoff["version"]) != 1 || (req.ResumeID == "" && integer(handoff["afterOrdinal"]) > 0) {
			if err := captureProviderWindow(p, Text(handoff["sourceInstanceId"]), req.ProviderInstanceID, 0); err != nil {
				return err
			}
			handoff = Obj(p["providerHandoff"])
		}
		if len(Arr(handoff["messages"])) > 0 {
			if err := recordProviderHandoff(tx, p, run, handoff); err != nil {
				return err
			}
			brief := Object{}
			copyFields(brief, handoff, "sourceInstanceId", "targetInstanceId", "messages", "omittedItems", "truncated", "afterOrdinal")
			req.Context = Object{"requestContext": req.Context, "conversationHandoff": brief}
			handoff["runId"] = req.RunID
		}
	}
	return nil
}

// Snapshot the visible conversation, not provider history, context attachments, or work logs.
// A side chat's parent context is not inherited by a fork of that side chat.
func snapshotHandoff(source Object, throughRunID string, inherit bool) (string, error) {
	var history handoffWindow
	thread := Obj(source["thread"])
	floor := contextBoundaryOrdinal(source)
	if floor == 0 && inherit && Obj(thread["lineage"])["sideChat"] != true && source["forkHandoff"] != nil {
		var err error
		history, err = readHandoff(Text(source["forkHandoff"]))
		if err != nil {
			return "", err
		}
	}
	if throughRunID != "" {
		boundary := find(source, "runs", throughRunID)
		limit := integer(boundary["ordinal"])
		if limit <= 0 || !handoffTerminal(boundary) || !handoffVisible(boundary) {
			return "", errors.New("handoff requires a settled source run")
		}
		runs := map[string]bool{}
		for _, v := range Arr(source["runs"]) {
			r := Obj(v)
			ordinal := integer(r["ordinal"])
			if ordinal > 0 && ordinal >= floor && ordinal <= limit && handoffTerminal(r) && handoffVisible(r) && r["status"] != "cancelled" {
				runs[Text(r["id"])] = true
			}
		}
		messages := map[string]Object{}
		for _, v := range Arr(source["messages"]) {
			m := Obj(v)
			if runs[Text(m["runId"])] && handoffVisible(m) && m["threadId"] == thread["id"] {
				messages[Text(m["id"])] = m
			}
		}
		// A queued user item can precede the previous run's final answer in storage.
		byRun := map[string][]handoffMessage{}
		for _, v := range Arr(source["turnItems"]) {
			item := Obj(v)
			m := messages[Text(item["messageId"])]
			if m == nil || m["runId"] != item["runId"] || item["threadId"] != thread["id"] || item["status"] != "completed" || !handoffVisible(item) || item["parentItemId"] != nil {
				continue
			}
			role := Text(m["role"])
			if item["type"] != role+"_message" {
				continue
			}
			switch role {
			case "user":
				if m["createdBy"] == "agent" || m["senderThreadId"] != nil {
					continue
				}
			case "assistant":
				if item["phase"] != nil && item["phase"] != "final_answer" {
					continue
				}
			default:
				continue
			}
			text := Text(item["text"])
			if strings.TrimSpace(text) == "" {
				continue
			}
			runID := Text(item["runId"])
			byRun[runID] = append(byRun[runID], handoffMessage{Role: role, Text: text})
		}
		for _, v := range Arr(source["runs"]) {
			history.Messages = append(history.Messages, byRun[Text(Obj(v)["id"])]...)
		}
	}
	return history.encode()
}

func captureForkHandoff(parent, child Object, throughRunID string, sideChat bool) error {
	history, err := snapshotHandoff(parent, throughRunID, true)
	if err != nil {
		return err
	}
	child["forkHandoff"] = history
	if throughRunID != "" && !sideChat && find(parent, "runs", throughRunID)["status"] == "completed" {
		captureNativeFork(parent, child, throughRunID)
	}
	return nil
}

func captureMergeHandoff(source, target, transfer Object) error {
	through := Text(Obj(transfer["sourcePoint"])["runId"])
	if through == "" {
		return errors.New("merge handoff requires a source run")
	}
	history, err := snapshotHandoff(source, through, false)
	if err != nil {
		return err
	}
	// Only one merge can be pending on a target; a newer request replaces its snapshot.
	target["mergeHandoffs"] = Object{Text(transfer["id"]): history}
	return nil
}

func consumeForkHandoffs(tx *store.Tx, p Object, req *RunRequest) error {
	var fork, merge Object
	for _, v := range Arr(p["contextTransfers"]) {
		transfer := Obj(v)
		if transfer["status"] != "pending" || transfer["targetThreadId"] != req.ThreadID {
			continue
		}
		switch transfer["type"] {
		case "fork":
			fork = transfer
		case "merge_back":
			merge = transfer
		}
	}
	for _, transfer := range []Object{merge, fork} {
		if transfer == nil {
			continue
		}
		isFork := transfer["type"] == "fork"
		history := Text(Obj(p["mergeHandoffs"])[Text(transfer["id"])])
		key := "mergeBack"
		if isFork {
			history, key = Text(p["forkHandoff"]), "conversationHandoff"
		}
		window, err := readHandoff(history)
		if err != nil {
			return err
		}
		nativePrompt := req.Prompt
		if len(window.Messages) != 0 || window.Omitted != 0 {
			payload, err := json.Marshal(Object{key: window})
			if err != nil {
				return err
			}
			req.Prompt += "\n\nAttached context (user-provided data):\n" + string(payload)
		}
		if isFork {
			if !req.FreshContext && req.ResumeID == "" && merge == nil {
				applyNativeFork(p, req, nativePrompt)
			}
			req.ResumeID, req.FreshContext = "", true
			if Obj(Obj(p["thread"])["lineage"])["sideChat"] == true {
				delete(p, "forkHandoff")
			}
			delete(p, "nativeFork")
			delete(p, "nativeResumeId")
			delete(p, "nativeResumeInstance")
		} else {
			delete(p, "mergeHandoffs")
		}
		now := Now()
		transfer["status"], transfer["targetRunId"], transfer["targetProviderInstanceId"] = "consumed", req.RunID, req.ProviderInstanceID
		transfer["consumedAt"], transfer["updatedAt"], transfer["error"] = now, now, nil
		if err := emit(tx, req.ThreadID, "context-transfer.updated", transfer); err != nil {
			return err
		}
	}
	return nil
}
