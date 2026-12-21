package requests

import (
	"context"
	"errors"
	"strings"

	"t3lite.local/server/internal/store"
)

func safeItem(item Object, feedback bool) Object {
	out := Object{}
	for _, key := range []string{"id", "threadId", "runId", "nodeId", "providerThreadId", "providerTurnId", "nativeItemRef", "parentItemId", "ordinal", "status", "title", "startedAt", "completedAt", "updatedAt", "type"} {
		if v, present := item[key]; present {
			out[key] = v
		}
	}
	if feedback {
		out["preview"] = clone(obj(item["preview"]))
		out["feedbackStatus"] = item["feedbackStatus"]
	} else {
		for _, key := range []string{"label", "reason", "url", "placeholder", "delivery", "secretStatus"} {
			if v, present := item[key]; present {
				out[key] = v
			}
		}
		if list, present := item["fields"]; present {
			fields := []any{}
			for _, v := range arr(list) {
				field := Object{}
				for _, key := range []string{"name", "label", "placeholder", "secret"} {
					if value, present := obj(v)[key]; present {
						field[key] = value
					}
				}
				fields = append(fields, field)
			}
			out["fields"] = fields
		}
	}
	return out
}
func secretLive(p, item Object) bool {
	run := find(p, "runs", text(item["runId"]))
	return run != nil && !terminal(text(run["status"])) && (run["rootNodeId"] == nil || run["rootNodeId"] == item["nodeId"])
}
func answerFields(item, answer Object) (map[string]string, error) {
	if _, hasFields := item["fields"]; !hasFields {
		value, ok := answer["secret"].(string)
		if !ok {
			return nil, secretError("fields_mismatch")
		}
		return map[string]string{"": value}, nil
	}
	values, ok := answer["values"].(map[string]any)
	fields := arr(item["fields"])
	if !ok || len(values) != len(fields) {
		return nil, secretError("fields_mismatch")
	}
	out := map[string]string{}
	for _, f := range fields {
		name := text(obj(f)["name"])
		value, ok := values[name].(string)
		if name == "" || !ok {
			return nil, secretError("fields_mismatch")
		}
		if _, duplicate := out[name]; duplicate {
			return nil, secretError("fields_mismatch")
		}
		out[name] = value
	}
	return out, nil
}
func (s *Service) AnswerSecret(ctx context.Context, payload Object) error {
	p, e := Decode("secrets.answerRequest", payload)
	if e != nil {
		return e
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if s.closed {
		return secretError("load_failed")
	}
	threadID, itemID := text(p["threadId"]), text(p["turnItemId"])
	projection, item, e := s.load(ctx, threadID, itemID, "secret_request")
	if e != nil {
		return e
	}
	if item["secretStatus"] != "pending" {
		return secretError("already_answered")
	}
	if !secretLive(projection, item) {
		return secretError("agent_stopped")
	}
	answer := obj(p["answer"])
	var values map[string]string
	if answer["type"] != "decline" {
		if answer["type"] == "reference" {
			if _, present := item["fields"]; present {
				return secretError("fields_mismatch")
			}
			reference := obj(answer["reference"])
			if s.config.ResolveReference == nil {
				return &Error{Tag: "SecretRequestError", Reason: "reference_unreadable", Provider: text(reference["provider"])}
			}
			value, e := s.config.ResolveReference(ctx, clone(reference))
			if e != nil || trim(value) == "" {
				return &Error{Tag: "SecretRequestError", Reason: "reference_unreadable", Provider: text(reference["provider"])}
			}
			values = map[string]string{"": value}
		} else {
			values, e = answerFields(item, answer)
			if e != nil {
				return e
			}
		}
	}
	project := text(obj(projection["thread"])["projectId"])
	if project == "" {
		return secretError("load_failed")
	}
	refs := []string{}
	cleanup := func() {
		for _, ref := range refs {
			_ = s.remove(ref)
		}
	}
	for field, value := range values {
		ref := s.ref(threadID, itemID, field)
		refs = append(refs, ref)
		if e = s.save(ref, project, value); e != nil {
			cleanup()
			return e
		}
	}
	status := "declined"
	if values != nil {
		status = "saved"
	}
	_, e = s.config.Store.Update(ctx, "", nil, func(tx *store.Tx) (any, error) {
		current, e := tx.Get("thread", threadID)
		if e != nil {
			return nil, secretError("record_failed")
		}
		card := find(current, "turnItems", itemID)
		if card == nil || card["type"] != "secret_request" || card["secretStatus"] != "pending" || !secretLive(current, card) {
			return nil, secretError("agent_stopped")
		}
		if e = s.settle(tx, current, safeItem(card, false), status, false); e != nil {
			return nil, secretError("record_failed")
		}
		return nil, nil
	})
	if e != nil {
		cleanup()
		var typed *Error
		if errors.As(e, &typed) {
			return e
		}
		return secretError("record_failed")
	}
	return nil
}

const feedbackPrefix = "turn-item:feedback-request:"

func (s *Service) AnswerFeedback(ctx context.Context, payload Object) error {
	p, e := Decode("agentFeedback.answerRequest", payload)
	if e != nil {
		return e
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if s.closed {
		return feedbackError("load_failed")
	}
	threadID, itemID := text(p["threadId"]), text(p["turnItemId"])
	_, item, e := s.load(ctx, threadID, itemID, "feedback_request")
	if e != nil {
		return e
	}
	if !strings.HasPrefix(itemID, feedbackPrefix) || len(itemID) == len(feedbackPrefix) {
		return feedbackError("not_found")
	}
	if item["feedbackStatus"] != "pending" {
		return feedbackError("already_answered")
	}
	reportID := strings.TrimPrefix(itemID, feedbackPrefix)
	var report Object
	off := false
	deliver := false
	_, e = s.config.Store.Update(ctx, "", nil, func(tx *store.Tx) (any, error) {
		current, e := tx.Get("thread", threadID)
		if e != nil {
			return nil, feedbackError("record_failed")
		}
		card := find(current, "turnItems", itemID)
		if card == nil || card["type"] != "feedback_request" || card["feedbackStatus"] != "pending" || card["status"] != "waiting" {
			return nil, feedbackError("already_answered")
		}
		if find(current, "runs", text(card["runId"])) == nil {
			return nil, feedbackError("record_failed")
		}
		settle := func(status string, trace any) error {
			v := safeItem(card, true)
			obj(v["preview"])["trace"] = trace
			return s.settle(tx, current, v, status, true)
		}
		stored, lookup := tx.Get("agent-feedback", reportID)
		if lookup == nil {
			status := "cancelled"
			trace := obj(card["preview"])["trace"]
			if stored["sent"] == true {
				status = "sent"
				trace = stored["trace"]
			}
			return nil, settle(status, trace)
		}
		if !errors.Is(lookup, store.ErrNotFound) {
			return nil, feedbackError("record_failed")
		}
		if p["answer"] == "decline" {
			return nil, settle("declined", obj(card["preview"])["trace"])
		}
		if s.feedbackMode() == "off" {
			off = true
			return nil, settle("cancelled", obj(card["preview"])["trace"])
		}
		if s.config.DeliverFeedback == nil {
			return nil, feedbackError("record_failed")
		}
		preview := obj(card["preview"])
		report = Object{}
		for _, key := range []string{"kind", "subject", "expected", "actual", "workaround", "trace"} {
			report[key] = preview[key]
		}
		if p["includeConversation"] == true {
			if trace, present := card["conversationTrace"]; present {
				report["trace"] = trace
			}
		}
		report["id"] = reportID
		report["threadId"] = threadID
		report["runId"] = card["runId"]
		report["createdAt"] = s.now().Format("2006-01-02T15:04:05.000Z07:00")
		report["userRequested"] = true
		report["source"] = "mcp"
		report["sent"] = true
		if e = tx.Put("agent-feedback", reportID, report); e != nil {
			return nil, feedbackError("record_failed")
		}
		deliver = true
		return nil, nil
	})
	if e != nil {
		var typed *Error
		if errors.As(e, &typed) {
			return e
		}
		return feedbackError("record_failed")
	}
	if off {
		return feedbackError("feedback_off")
	}
	if !deliver {
		return nil
	}
	sent, deliveryError := s.config.DeliverFeedback(ctx, clone(report))
	if deliveryError != nil {
		return feedbackError("record_failed")
	}
	_, e = s.config.Store.Update(ctx, "", nil, func(tx *store.Tx) (any, error) {
		current, e := tx.Get("thread", threadID)
		if e != nil {
			return nil, e
		}
		card := find(current, "turnItems", itemID)
		if card == nil || card["feedbackStatus"] != "pending" {
			return nil, feedbackError("record_failed")
		}
		report["sent"] = sent
		if e = tx.Put("agent-feedback", reportID, report); e != nil {
			return nil, e
		}
		status := "cancelled"
		if sent {
			status = "sent"
		}
		v := safeItem(card, true)
		if sent {
			obj(v["preview"])["trace"] = report["trace"]
		}
		return nil, s.settle(tx, current, v, status, true)
	})
	if e != nil {
		return feedbackError("record_failed")
	}
	return nil
}
