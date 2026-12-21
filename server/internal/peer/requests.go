package peer

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"t3lite.local/server/internal/orchestration"
	"t3lite.local/server/internal/store"
)

func (s *Service) answerLock(id string) func() {
	s.answerMu.Lock()
	lock := s.answers[id]
	if lock == nil {
		lock = &sync.Mutex{}
		s.answers[id] = lock
	}
	s.answerMu.Unlock()
	lock.Lock()
	s.answerMu.Lock()
	if s.activeAnswers == nil {
		s.activeAnswers = map[string]bool{}
	}
	s.activeAnswers[id] = true
	s.answerMu.Unlock()
	return func() { s.answerMu.Lock(); delete(s.activeAnswers, id); s.answerMu.Unlock(); lock.Unlock() }
}
func findCard(p Object, id string) Object {
	for _, value := range arr(p["turnItems"]) {
		item := obj(value)
		if item["id"] == id && item["type"] == "link_request" {
			return item
		}
	}
	return nil
}
func (s *Service) answerRequest(ctx context.Context, p Object) error {
	thread, id := text(p["threadId"]), text(p["turnItemId"])
	if thread == "" || id == "" {
		return requestFailure("not_found")
	}
	unlock := s.answerLock(id)
	defer unlock()
	projection, _, err := s.projection(ctx, thread)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return requestFailure("not_found")
		}
		return requestFailure("load_failed")
	}
	card := findCard(projection, id)
	if card == nil || text(card["runId"]) == "" || text(card["nodeId"]) == "" {
		return requestFailure("not_found")
	}
	if card["linkStatus"] != "pending" {
		return s.deliverNotice(ctx, thread, id, true)
	}
	answer := obj(p["answer"])
	var outcome Object
	switch text(answer["type"]) {
	case "decline":
		outcome = Object{"linkStatus": "declined"}
	case "use-existing":
		linked, err := s.get(ctx, text(answer["environmentId"]))
		if err != nil || !linked.ExpiresAt.After(time.Now()) {
			outcome = Object{"linkStatus": "failed", "failure": "That environment is no longer linked here, or its link expired. Link it again."}
		} else {
			outcome = linkedOutcome(linked.Link)
		}
	case "link":
		var urls []string
		for _, value := range arr(answer["urls"]) {
			if text(value) != "" {
				urls = append(urls, text(value))
			}
		}
		if len(urls) == 0 {
			return requestFailure("record_failed")
		}
		if text(card["url"]) != "" && text(card["environmentId"]) != "" && text(answer["environmentId"]) != "" {
			outcome = Object{"linkStatus": "failed", "failure": "This request is from before an update. Ask for the link again."}
			break
		}
		linked, err := s.Link(ctx, CreateInput{URL: urls[0], AlternateURLs: urls[1:], PairingCode: text(answer["pairingCode"]), Access: text(answer["access"]), ExpectedEnvironmentID: text(answer["environmentId"]), ExpectedLabel: text(answer["label"])})
		if err != nil {
			outcome = Object{"linkStatus": "failed", "failure": err.Error()}
		} else {
			outcome = linkedOutcome(linked)
		}
	default:
		return requestFailure("record_failed")
	}
	s.answerMu.Lock()
	active := map[string]bool{}
	for id, running := range s.activeAnswers {
		active[id] = running
	}
	s.answerMu.Unlock()
	notice := outcomeNotice(card, outcome)
	recorded := false
	_, err = s.db.Update(ctx, "", nil, func(tx *store.Tx) (any, error) {
		current, err := tx.Get("thread", thread)
		if err != nil {
			return nil, err
		}
		if obj(current["thread"])["deletedAt"] != nil {
			return nil, nil
		}
		target := findCard(current, id)
		if target == nil || target["linkStatus"] != "pending" {
			return nil, nil
		}
		for _, key := range []string{"linkedEnvironmentId", "linkedLabel", "linkedAccess", "failure"} {
			delete(target, key)
		}
		for key, value := range outcome {
			target[key] = value
		}
		target["updatedAt"] = orchestration.Now()
		target["status"] = "completed"
		target["completedAt"] = orchestration.Now()
		if err = emitPeerItem(tx, thread, target); err != nil {
			return nil, err
		}
		if outcome["linkStatus"] == "linked" {
			for _, value := range arr(current["turnItems"]) {
				other := obj(value)
				if other["id"] == id || other["type"] != "link_request" || other["linkStatus"] != "pending" || active[text(other["id"])] || other["environmentId"] != outcome["linkedEnvironmentId"] {
					continue
				}
				for key, value := range outcome {
					other[key] = value
				}
				other["updatedAt"] = orchestration.Now()
				other["status"] = "completed"
				other["completedAt"] = orchestration.Now()
				if err = emitPeerItem(tx, thread, other); err != nil {
					return nil, err
				}
			}
		}
		notification := Object{"id": "turn-item:link-request-notice:" + id, "threadId": thread, "runId": target["runId"], "nodeId": target["nodeId"], "providerThreadId": nil, "providerTurnId": nil, "nativeItemRef": nil, "parentItemId": nil, "ordinal": len(arr(current["turnItems"])), "status": "completed", "title": nil, "startedAt": orchestration.Now(), "completedAt": orchestration.Now(), "updatedAt": orchestration.Now(), "type": "notification"}
		for key, value := range obj(notice["notification"]) {
			notification[key] = value
		}
		current["turnItems"] = append(arr(current["turnItems"]), notification)
		if err = emitPeerItem(tx, thread, notification); err != nil {
			return nil, err
		}
		rows := arr(current["visibleTurnItems"])
		for _, row := range rows {
			r := obj(row)
			if r["sourceItemId"] == id {
				r["item"] = target
			}
			if replacement := findCard(current, text(r["sourceItemId"])); replacement != nil {
				r["item"] = replacement
			}
		}
		rows = append(rows, Object{"position": len(rows), "visibility": "local", "sourceThreadId": thread, "sourceItemId": notification["id"], "item": notification})
		current["visibleTurnItems"] = rows
		current["updatedAt"] = orchestration.Now()
		if err = tx.Put("thread", thread, current); err != nil {
			return nil, err
		}
		if err = tx.Put("peer-link-notice", noticeKey(thread, id), Object{"notice": notice, "delivered": false}); err != nil {
			return nil, err
		}
		recorded = true
		return nil, nil
	})
	if err != nil {
		return requestFailure("record_failed")
	}
	if recorded {
		return s.deliverNotice(ctx, thread, id, false)
	}
	return nil
}
func noticeKey(thread, id string) string { return string(jsonValue([]string{thread, id})) }
func (s *Service) deliverNotice(ctx context.Context, thread, id string, retry bool) error {
	var pending Object
	err := s.db.View(ctx, func(tx *store.Tx) error {
		var err error
		pending, err = tx.Get("peer-link-notice", noticeKey(thread, id))
		return err
	})
	if err != nil || pending["delivered"] == true {
		if retry {
			return requestFailure("already_answered")
		}
		return requestFailure("record_failed")
	}
	if s.cfg.Notify == nil {
		return requestFailure("record_failed")
	}
	if err = s.cfg.Notify(ctx, thread, obj(pending["notice"])); err != nil {
		return requestFailure("record_failed")
	}
	_, err = s.db.Update(ctx, "", nil, func(tx *store.Tx) (any, error) {
		row, err := tx.Get("peer-link-notice", noticeKey(thread, id))
		if err != nil {
			return nil, err
		}
		row["delivered"] = true
		return nil, tx.Put("peer-link-notice", noticeKey(thread, id), row)
	})
	if err != nil {
		return requestFailure("record_failed")
	}
	return nil
}
func linkedOutcome(link Link) Object {
	return Object{"linkStatus": "linked", "linkedEnvironmentId": link.EnvironmentID, "linkedLabel": link.Label, "linkedAccess": link.Access}
}
func emitPeerItem(tx *store.Tx, thread string, item Object) error {
	_, err := tx.Emit(thread, "domain", Object{"id": orchestration.ID(), "threadId": thread, "occurredAt": orchestration.Now(), "type": "turn-item.updated", "payload": item})
	return err
}
func outcomeNotice(card, outcome Object) Object {
	target := text(card["environmentId"])
	if target == "" {
		target = "a machine"
	}
	if raw := text(card["url"]); raw != "" {
		if origin, err := peerOrigin(raw); err == nil {
			target = origin
		}
	}
	summary, message, status := "Declined to link "+target, "The user declined to link "+target+".", "cancelled"
	switch text(outcome["linkStatus"]) {
	case "linked":
		label := text(outcome["linkedLabel"])
		if label == "" {
			label = target
		}
		summary = "Linked " + label
		message = "The user linked " + label + " with " + text(outcome["linkedAccess"]) + " access. Pass environmentId " + text(outcome["linkedEnvironmentId"]) + " to act there."
		status = "completed"
	case "failed":
		summary = "Could not link " + target
		message = "Linking " + target + " failed: " + text(outcome["failure"]) + ". Call t3_environment_link again if the user still wants it."
		status = "failed"
	}
	return Object{"messageId": "message:link-request:" + text(card["id"]), "turnItemId": card["id"], "requestId": "link-request:" + text(card["id"]), "text": strings.TrimSpace(message), "summary": summary, "notification": Object{"source": Object{"kind": "background_task"}, "outcome": status, "summary": summary}}
}
