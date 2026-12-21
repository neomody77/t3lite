package orchestration

import (
	"errors"
	"fmt"
	"maps"
	"strings"

	"t3lite.local/server/internal/store"
)

func (e *Engine) requestDriver(p, r Object) string {
	if session := find(p, "providerSessions", "provider-session:"+Text(r["id"])); Text(session["driver"]) != "" {
		return Text(session["driver"])
	}
	id := Text(r["providerInstanceId"])
	if driver := Text(Obj(Obj(e.Settings()["providerInstances"])[id])["driver"]); driver != "" {
		return driver
	}
	return id
}

func (e *Engine) recordRequest(tx *store.Tx, p, r, data Object, kind string) error {
	threadID, runID := Text(Obj(p["thread"])["id"]), Text(r["id"])
	nativeID := Text(data["requestId"])
	if nativeID == "" {
		return errors.New("provider runtime request has no native id")
	}
	id := "request:" + attemptKey(r) + ":" + nativeID
	nodeID := "node:" + id
	requestKind := "permission"
	nodeKind, itemKind := "approval_request", "approval_request"
	if kind == "question.requested" {
		requestKind = "user_input"
		nodeKind = "user_input_request"
		itemKind = "user_input_request"
	} else {
		method := Text(data["method"])
		if strings.Contains(method, "commandExecution") {
			requestKind = "command"
		}
		if strings.Contains(method, "fileChange") {
			requestKind = "file-change"
		}
	}
	node := newNode(nodeID, threadID, runID, Text(r["rootNodeId"]), nodeKind)
	node["parentNodeId"] = r["rootNodeId"]
	node["status"] = "waiting"
	node["runtimeRequestId"] = id
	upsert(p, "nodes", node)
	if err := emit(tx, threadID, "node.updated", node); err != nil {
		return err
	}
	request := Object{"id": id, "nodeId": nodeID, "providerTurnId": Obj(find(p, "attempts", Text(r["activeAttemptId"])))["providerTurnId"], "nativeRequestRef": nil, "kind": requestKind, "status": "pending", "responseCapability": Object{"type": "live", "providerSessionId": "provider-session:" + runID}, "createdAt": Now(), "resolvedAt": nil}
	upsert(p, "runtimeRequests", request)
	native := Obj(p["nativeRequests"])
	driver := e.requestDriver(p, r)
	native[id] = Object{"nativeId": nativeID, "runId": runID, "driver": driver, "data": data}
	p["nativeRequests"] = native
	if err := emit(tx, threadID, "runtime-request.updated", request); err != nil {
		return err
	}
	item := newItem(p, "item:"+id, threadID, runID, nodeID, itemKind)
	item["requestId"] = id
	item["status"] = "pending"
	if itemKind == "approval_request" {
		if driver == "claudeAgent" {
			item["options"] = []any{
				Object{"decision": "cancel", "label": "Cancel"},
				Object{"decision": "decline", "label": "Decline"},
				Object{"decision": "accept", "label": "Approve"},
			}
		}
		item["requestKind"] = requestKind
		item["prompt"] = Text(data["reason"])
		if item["prompt"] == "" {
			item["prompt"] = Text(data["command"])
		}
		if item["prompt"] == "" {
			item["prompt"] = "The provider requested permission to continue."
		}
	} else {
		questions := Arr(data["questions"])
		if len(questions) == 0 {
			questions = Arr(Obj(data["input"])["questions"])
		}
		normalized := []any{}
		for i, v := range questions {
			q := Obj(v)
			id := Text(q["id"])
			if id == "" {
				id = fmt.Sprintf("question-%d", i+1)
			}
			header := Text(q["header"])
			if header == "" {
				header = "Question"
			}
			text := Text(q["question"])
			if text == "" {
				text = Text(q["prompt"])
			}
			if text == "" {
				return errors.New("provider question has no question text")
			}
			out := Object{"id": id, "header": header, "question": text, "options": []any{}}
			copyFields(out, q, "options", "multiSelect", "allowCustomAnswer")
			normalized = append(normalized, out)
		}
		item["questions"] = normalized
	}
	if err := putItem(tx, p, item); err != nil {
		return err
	}
	r["status"] = "waiting"
	return emit(tx, threadID, "run.updated", r)
}

func claudeQuestionAnswers(questions []any, answers Object) Object {
	out := Object{}
	for _, raw := range questions {
		q := Obj(raw)
		value, ok := answers[Text(q["id"])]
		if !ok {
			continue
		}
		text, ok := value.(string)
		if !ok {
			var selected []string
			for _, option := range Arr(value) {
				if label, ok := option.(string); ok {
					selected = append(selected, label)
				}
			}
			text = strings.Join(selected, ", ")
		}
		out[Text(q["question"])] = text
	}
	return out
}

func (e *Engine) respondRequest(tx *store.Tx, p, cmd Object) error {
	id := Text(cmd["requestId"])
	request := find(p, "runtimeRequests", id)
	if request == nil {
		return errors.New("runtime request not found")
	}
	if request["status"] != "pending" {
		return errors.New("runtime request is no longer pending")
	}
	native := Obj(Obj(p["nativeRequests"])[id])
	if Text(native["nativeId"]) == "" {
		return errors.New("runtime request cannot be resumed")
	}
	result := Object{}
	r := find(p, "runs", Text(native["runId"]))
	if r == nil {
		return errors.New("request run not found")
	}
	driver := Text(native["driver"])
	if driver == "" {
		driver = e.requestDriver(p, r)
	}
	item := find(p, "turnItems", "item:"+id)
	if request["kind"] == "user_input" {
		answers, attachments, err := e.prepareQuestionAnswers(cmd)
		if err != nil {
			return err
		}
		questions := Arr(item["questions"])
		if cmd["answers"] != nil || cmd["attachmentsByQuestionId"] != nil {
			request["answers"] = answers
			if item["type"] == "user_input_request" {
				texts := Object{}
				for _, raw := range questions {
					q := Obj(raw)
					texts[Text(q["id"])] = q["question"]
				}
				item["questionAnswer"] = Object{"requestId": id, "answers": answers, "attachmentsByQuestionId": attachments, "questionTextById": texts}
			}
		}
		if driver == "claudeAgent" {
			input := maps.Clone(Obj(Obj(native["data"])["input"]))
			input["answers"] = claudeQuestionAnswers(questions, answers)
			result = Object{"behavior": "allow", "updatedInput": input}
		} else {
			out := Object{}
			for q, value := range answers {
				a := Arr(value)
				if text, ok := value.(string); ok {
					a = []any{text}
				}
				out[q] = Object{"answers": a}
			}
			result["answers"] = out
		}
	} else {
		decision := Text(cmd["decision"])
		switch decision {
		case "accept", "decline", "cancel":
		case "acceptForSession", "acceptAlways":
			if driver == "claudeAgent" {
				return errors.New("Claude only supports one-time approval for this request")
			}
		default:
			return errors.New("a valid approval decision is required")
		}
		if driver == "claudeAgent" {
			result = Object{"behavior": "deny"}
			if decision == "accept" {
				result["behavior"] = "allow"
				result["updatedInput"] = Obj(Obj(native["data"])["input"])
			}
			if feedback := Text(cmd["feedback"]); feedback != "" {
				result["message"] = feedback
			}
		} else {
			result["decision"] = decision
		}
	}
	now := Now()
	request["status"] = "resolved"
	request["resolvedAt"] = now
	copyFields(request, cmd, "decision", "feedback")
	threadID := Text(Obj(p["thread"])["id"])
	nodeID := Text(request["nodeId"])
	node := find(p, "nodes", nodeID)
	if feedback, ok := cmd["feedback"].(string); ok {
		if err := recordApprovalFeedback(tx, p, request, node, item, feedback, now); err != nil {
			return err
		}
	}
	if err := emit(tx, threadID, "runtime-request.updated", request); err != nil {
		return err
	}
	status := "completed"
	if cmd["decision"] == "decline" || cmd["decision"] == "cancel" {
		status = "cancelled"
	}
	if node != nil {
		node["status"] = status
		node["completedAt"] = now
		if err := emit(tx, threadID, "node.updated", node); err != nil {
			return err
		}
	}
	if item != nil {
		item["status"] = status
		item["completedAt"], item["updatedAt"] = now, now
		if err := putItem(tx, p, item); err != nil {
			return err
		}
	}
	r["status"] = "running"
	if err := emit(tx, threadID, "run.updated", r); err != nil {
		return err
	}
	return tx.Enqueue("response:"+id, "respond", Object{"threadId": threadID, "runId": native["runId"], "requestId": native["nativeId"], "result": result})
}

func recordApprovalFeedback(tx *store.Tx, p, request, node, item Object, feedback, now string) error {
	threadID := Text(Obj(p["thread"])["id"])
	nodeID := Text(request["nodeId"])
	messageID := "approval-feedback:" + Text(request["id"])
	message := Object{"id": messageID, "threadId": threadID, "runId": node["runId"], "nodeId": nodeID, "role": "user", "text": feedback, "attachments": []any{}, "streaming": false, "createdBy": "user", "creationSource": "server", "createdAt": now, "updatedAt": now}
	upsert(p, "messages", message)
	if err := emit(tx, threadID, "message.updated", message); err != nil {
		return err
	}
	reply := newItem(p, "item:"+messageID, threadID, Text(node["runId"]), nodeID, "user_message")
	copyFields(reply, message, "runId", "createdBy", "creationSource", "text", "attachments")
	reply["messageId"], reply["inputIntent"] = messageID, "steer"
	reply["providerThreadId"] = item["providerThreadId"]
	if reply["providerThreadId"] == nil {
		reply["providerThreadId"] = node["providerThreadId"]
	}
	reply["providerTurnId"] = request["providerTurnId"]
	reply["startedAt"], reply["completedAt"], reply["updatedAt"] = now, now, now
	return putItem(tx, p, reply)
}
