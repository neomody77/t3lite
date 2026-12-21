package sharing

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"t3lite.local/server/internal/auth"
	"t3lite.local/server/internal/orchestration"
)

type historyCursor struct {
	ThreadID string `json:"threadId"`
	ShareID  string `json:"shareId"`
	Before   int64  `json:"before"`
	Expires  int64  `json:"expires"`
}

func (s *Service) cursor(session *auth.GuestSession, before int64) string {
	c := historyCursor{ThreadID: session.ThreadID, ShareID: session.ShareID, Before: before, Expires: time.Now().Add(time.Hour).Unix()}
	b, _ := json.Marshal(c)
	p := base64.RawURLEncoding.EncodeToString(b)
	m := hmac.New(sha256.New, s.historyKey)
	m.Write([]byte(p))
	return p + "." + base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}
func (s *Service) decodeCursor(token string, session *auth.GuestSession) (historyCursor, error) {
	var c historyCursor
	invalid := errors.New("invalid history cursor")
	if len(token) > 4096 {
		return c, invalid
	}
	parts := strings.Split(token, ".")
	if len(parts) != 2 {
		return c, invalid
	}
	sig, e := base64.RawURLEncoding.DecodeString(parts[1])
	if e != nil {
		return c, invalid
	}
	m := hmac.New(sha256.New, s.historyKey)
	m.Write([]byte(parts[0]))
	if !hmac.Equal(sig, m.Sum(nil)) {
		return c, invalid
	}
	b, e := base64.RawURLEncoding.DecodeString(parts[0])
	if e != nil || json.Unmarshal(b, &c) != nil || c.ThreadID != session.ThreadID || c.ShareID != session.ShareID || c.Expires <= time.Now().Unix() || c.Before < 0 {
		return c, invalid
	}
	return c, nil
}
func projectedRows(p Object) []any {
	if rows := arr(p["visibleTurnItems"]); len(rows) > 0 {
		return rows
	}
	rows := []any{}
	for i, v := range arr(p["turnItems"]) {
		it := obj(v)
		rows = append(rows, Object{"position": i, "visibility": "local", "sourceThreadId": it["threadId"], "sourceItemId": it["id"], "item": it})
	}
	return rows
}
func rowItems(rows []any) []any {
	out := []any{}
	for _, r := range rows {
		out = append(out, obj(r)["item"])
	}
	return out
}
func snapshotItems(p Object) []any { return rowItems(projectedRows(p)) }
func (s *Service) openingSnapshot(p Object, sequence int64, session *auth.GuestSession) Object {
	clean := obj(scrub(orchestration.WithoutPrivateHandoffs(p)))
	rows := projectedRows(clean)
	var cursor any
	hasMore := len(rows) > 100
	if hasMore {
		start := len(rows) - 100
		cursor = s.cursor(session, num(obj(rows[start])["position"]))
		rows = rows[start:]
		clean["visibleTurnItems"] = rows
		ids := map[string]bool{}
		for _, row := range rows {
			ids[text(obj(obj(row)["item"])["id"])] = true
		}
		items := []any{}
		for _, v := range arr(clean["turnItems"]) {
			if ids[text(obj(v)["id"])] {
				items = append(items, v)
			}
		}
		clean["turnItems"] = items
	}
	return Object{"kind": "snapshot", "snapshotSequence": sequence, "projection": clean, "historyCursor": cursor, "hasMoreHistory": hasMore, "latestLocalTurnOrdinal": nil}
}
