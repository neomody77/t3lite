package orchestration

import (
	"encoding/json"
	"strings"
)

// Resume only a binding owned by this instance and this conversation. A
// session.started event alone does not prove that the CLI accepted a prompt.
func switchConversation(p Object, source, target, driver string) error {
	thread := Obj(p["thread"])
	floor := contextBoundaryOrdinal(p)
	delete(p, "providerHandoff")
	delete(p, "nativeResumeId")
	p["nativeResumeInstance"] = target
	thread["activeProviderThreadId"] = nil
	var binding Object
	for _, v := range Arr(p["providerThreads"]) {
		b := Obj(v)
		ref := Obj(b["nativeThreadRef"])
		if b["providerInstanceId"] != target || Text(ref["nativeId"]) == "" || integer(b["firstRunOrdinal"]) < floor || p["workspaceChanged"] == true {
			continue
		}
		if b["appThreadId"] != nil && b["appThreadId"] != thread["id"] || b["driver"] != nil && b["driver"] != driver || ref["driver"] != nil && ref["driver"] != driver {
			continue
		}
		if binding == nil || integer(b["lastRunOrdinal"]) > integer(binding["lastRunOrdinal"]) {
			binding = b
		}
	}
	after := 0
	if binding != nil {
		for _, v := range Arr(p["runs"]) {
			r := Obj(v)
			if r["providerThreadId"] != binding["id"] || r["providerInstanceId"] != target || !handoffTerminal(r) || r["startedAt"] == nil {
				continue
			}
			if r["status"] == "completed" || find(p, "providerTurns", "provider-turn:"+attemptKey(r)) != nil {
				after = max(after, integer(r["ordinal"]))
			}
		}
		if after > 0 || len(Arr(p["runs"])) == 0 {
			p["nativeResumeId"] = Obj(binding["nativeThreadRef"])["nativeId"]
			thread["activeProviderThreadId"] = binding["id"]
		}
	}
	return captureProviderWindow(p, source, target, after)
}

// An extractive brief, not another model run. Keep the opening request and
// recent exchanges, never copy tools, attachments, provider IDs or pending work.
func captureProviderWindow(p Object, source, target string, after int) error {
	delete(p, "providerHandoff")
	threadID := Obj(p["thread"])["id"]
	floor := contextBoundaryOrdinal(p)
	eligible := map[string]bool{}
	for _, v := range Arr(p["runs"]) {
		r := Obj(v)
		n := integer(r["ordinal"])
		if n >= floor && n > after && r["startedAt"] != nil && handoffTerminal(r) && handoffVisible(r) && r["status"] != "cancelled" {
			eligible[Text(r["id"])] = true
		}
	}
	blocked := map[string]bool{}
	for _, v := range Arr(p["turnItems"]) {
		item := Obj(v)
		id := Text(item["messageId"])
		if id != "" && (!handoffVisible(item) || item["parentItemId"] != nil || item["phase"] != nil && item["phase"] != "final_answer") {
			blocked[id] = true
		}
	}
	var window handoffWindow
	byRun := map[string][]handoffMessage{}
	clipped := false
	for _, v := range Arr(p["messages"]) {
		m := Obj(v)
		rid := Text(m["runId"])
		role := Text(m["role"])
		if (rid != "" && !eligible[rid]) || (rid == "" && (floor > 0 || after > 0)) || !handoffVisible(m) || blocked[Text(m["id"])] || (m["threadId"] != nil && m["threadId"] != threadID) || m["scheduledTaskId"] != nil || m["senderThreadId"] != nil || m["notification"] != nil {
			continue
		}
		if role != "assistant" && (role != "user" || m["createdBy"] == "agent") {
			continue
		}
		text := Text(m["text"])
		if strings.TrimSpace(text) == "" {
			continue
		}
		// Budget encoded bytes as escaping can otherwise omit even the latest exchange.
		for limit := 8192; ; limit /= 2 {
			if len(text) > limit {
				text = truncateDetail(text, limit)
				clipped = true
			}
			if b, _ := json.Marshal(text); len(b) <= 16<<10 {
				break
			}
		}
		byRun[rid] = append(byRun[rid], handoffMessage{Role: role, Text: text})
	}
	window.Messages = byRun[""]
	for _, v := range Arr(p["runs"]) {
		if id := Text(Obj(v)["id"]); id != "" {
			window.Messages = append(window.Messages, byRun[id]...)
		}
	}
	if len(window.Messages) == 0 {
		return nil
	}
	raw, err := window.encode()
	if err != nil {
		return err
	}
	var handoff Object
	if err := json.Unmarshal([]byte(raw), &handoff); err != nil {
		return err
	}
	handoff["sourceInstanceId"], handoff["targetInstanceId"] = source, target
	handoff["version"] = 1
	if after > 0 {
		handoff["afterOrdinal"] = after
	}
	if clipped {
		handoff["truncated"] = true
	}
	p["providerHandoff"] = handoff
	return nil
}
