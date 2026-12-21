// Package lifecycle applies guest transitions inside the owning thread transaction.
package lifecycle

type object = map[string]any

func obj(v any) object  { o, _ := v.(object); return o }
func arr(v any) []any   { a, _ := v.([]any); return a }
func text(v any) string { s, _ := v.(string); return s }

// Close revokes the share and returns pending uploads to delete only after commit.
// Sent uploads belong to the thread's message history.
func Close(thread object) []string {
	share := obj(thread["guestShare"])
	if share == nil {
		return nil
	}
	var released []string
	for _, v := range arr(share["messages"]) {
		m := obj(v)
		if m["status"] != "pending" {
			continue
		}
		for _, a := range arr(m["attachments"]) {
			if id := text(obj(a)["id"]); id != "" {
				released = append(released, id)
			}
		}
	}
	thread["guestShare"] = nil
	return released
}

// CancelSend resolves the original owner-approved send, never a replacement share.
func CancelSend(projection, run object, now string) bool {
	thread := obj(projection["thread"])
	share := obj(thread["guestShare"])
	shareID, threadID := text(share["id"]), text(thread["id"])
	mid, rid := text(run["userMessageId"]), text(run["id"])
	if shareID == "" || threadID == "" || run["threadId"] != threadID || mid == "" || rid == "" {
		return false
	}
	for _, v := range arr(projection["messages"]) {
		m := obj(v)
		if m["id"] != mid || m["threadId"] != threadID || m["runId"] != rid || m["role"] != "user" {
			continue
		}
		guest := obj(obj(m["context"])["guest"])
		id := text(guest["guestMessageId"])
		if id == "" || guest["shareId"] != shareID {
			return false
		}
		for _, candidate := range arr(share["messages"]) {
			message := obj(candidate)
			if message["id"] == id && message["status"] == "sent" {
				message["status"] = "dismissed"
				thread["updatedAt"] = now
				return true
			}
		}
		return false
	}
	return false
}
