package peer

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"t3lite.local/server/internal/auth"
	"t3lite.local/server/internal/orchestration"
	"t3lite.local/server/internal/store"
)

func jsonResponse(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func refusal(w http.ResponseWriter, status int, code string) {
	jsonResponse(w, status, Object{"error": code})
}
func httpFailure(w http.ResponseWriter, status int, message string) {
	tag := "EnvironmentHttpForbiddenError"
	if status == 401 {
		tag = "EnvironmentHttpUnauthorizedError"
	}
	if status >= 500 {
		tag = "EnvironmentHttpInternalServerError"
	}
	jsonResponse(w, status, Object{"_tag": tag, "message": message})
}
func (s *Service) Register(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/peer-link/client-pairing", s.handleClientPairing)
	mux.HandleFunc("GET /api/links/thread/stream", s.handleThreadStream)
	mux.HandleFunc("GET /api/links/thread/history", s.handleThreadHistory)
	mux.HandleFunc("GET /api/links/thread/item", s.handleThreadItem)
}
func hasOrigin(r *http.Request) bool {
	for name := range r.Header {
		if strings.EqualFold(name, "Origin") {
			return true
		}
	}
	return false
}
func (s *Service) handleClientPairing(w http.ResponseWriter, r *http.Request) {
	if hasOrigin(r) {
		httpFailure(w, 403, "This route does not accept browser requests.")
		return
	}
	caller, err := s.cfg.Auth.AuthenticatePeer(r)
	if err != nil {
		status := 401
		var authError *auth.Error
		if errors.As(err, &authError) && authError.Status == 403 {
			status = 403
		}
		httpFailure(w, status, "Only a linked environment's session is accepted here.")
		return
	}
	if !s.enabled() {
		httpFailure(w, 403, linkedOff)
		return
	}
	if auth.PeerAccess(caller) != "full-access" {
		httpFailure(w, 403, "Only a full-access link may pair a client here.")
		return
	}
	var request struct {
		Scopes      []string `json:"scopes"`
		ClientLabel string   `json:"clientLabel"`
		Link        *struct {
			Access string `json:"access"`
		} `json:"link"`
	}
	body := http.MaxBytesReader(w, r.Body, 64<<10)
	decoder := json.NewDecoder(body)
	if decoder.Decode(&request) != nil || strings.TrimSpace(request.ClientLabel) == "" || request.Scopes == nil {
		refusal(w, 400, "invalid_request")
		return
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		refusal(w, 400, "invalid_request")
		return
	}
	via := strings.TrimPrefix(strings.TrimPrefix(caller.Client.Label, "T3Lite · "), "T3 Code · ")
	if via == "" {
		via = "MCP client"
	}
	in := auth.PairingInput{}
	if request.Link != nil {
		if _, err = scopes(request.Link.Access); err != nil {
			refusal(w, 400, "invalid_request")
			return
		}
		in.Access = request.Link.Access
		in.Purpose = "peer-link"
		in.Label = "Link · via " + via
	} else {
		allowed := auth.StandardScopes()
		in.Scopes = []string{}
		for _, scope := range allowed {
			if contains(request.Scopes, scope) {
				in.Scopes = append(in.Scopes, scope)
			}
		}
		if len(in.Scopes) == 0 {
			httpFailure(w, 403, "The client holds no access a pairing could carry.")
			return
		}
		label := []rune(request.ClientLabel)
		if len(label) > 80 {
			label = label[:80]
		}
		in.Label = string(label) + " · via " + via
		in.TTL = 3 * time.Minute
	}
	issued, err := s.cfg.Auth.CreatePairing(in)
	if err != nil {
		httpFailure(w, 500, "The pairing could not be created.")
		return
	}
	w.Header().Set(expiryHeader, caller.ExpiresAt.UTC().Format(time.RFC3339Nano))
	jsonResponse(w, 200, Object{"credential": issued.Credential, "expiresAt": issued.ExpiresAt})
}
func (s *Service) admitThread(w http.ResponseWriter, r *http.Request) (*auth.Session, Object, int64, bool) {
	if hasOrigin(r) {
		refusal(w, 403, "origin_not_allowed")
		return nil, nil, 0, false
	}
	session, err := s.cfg.Auth.AuthenticatePeer(r)
	if err != nil {
		status := 401
		code := "unauthorized"
		var authError *auth.Error
		if errors.As(err, &authError) && authError.Status == 403 {
			status = 403
			code = "not_a_link_session"
		}
		refusal(w, status, code)
		return nil, nil, 0, false
	}
	if !s.enabled() {
		refusal(w, 403, "linked_environments_off")
		return nil, nil, 0, false
	}
	id := r.URL.Query().Get("thread")
	if id == "" {
		refusal(w, 400, "invalid_request")
		return nil, nil, 0, false
	}
	p, sequence, err := s.projection(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			refusal(w, 404, "thread_not_found")
		} else {
			refusal(w, 500, "thread_read_failed")
		}
		return nil, nil, 0, false
	}
	w.Header().Set(expiryHeader, session.ExpiresAt.UTC().Format(time.RFC3339Nano))
	return session, p, sequence, true
}
func (s *Service) projection(ctx context.Context, id string) (Object, int64, error) {
	detail, err := s.cfg.Engine.GetThread(ctx, id)
	if err != nil {
		return nil, 0, err
	}
	p := obj(detail["projection"])
	if obj(p["thread"])["deletedAt"] != nil {
		return nil, 0, store.ErrNotFound
	}
	return p, number(detail["snapshotSequence"]), nil
}
func projectedRows(p Object) []any {
	if rows := arr(p["visibleTurnItems"]); len(rows) > 0 {
		return rows
	}
	rows := []any{}
	for i, value := range arr(p["turnItems"]) {
		item := obj(value)
		rows = append(rows, Object{"position": i, "visibility": "local", "sourceThreadId": item["threadId"], "sourceItemId": item["id"], "item": item})
	}
	return rows
}

const windowRows = 600

func (s *Service) openingSnapshot(p Object, sequence int64, session *auth.Session) Object {
	clean := clone(orchestration.WithoutPrivateHandoffs(p))
	rows := projectedRows(clean)
	var cursor any
	more := len(rows) > windowRows
	if more {
		rows = rows[len(rows)-windowRows:]
		cursor = s.signCursor(text(obj(clean["thread"])["id"]), session.SessionID, number(obj(rows[0])["position"]))
	}
	clean["visibleTurnItems"] = rows
	keep := map[string]bool{}
	messageIDs := map[string]bool{}
	for _, row := range rows {
		item := obj(obj(row)["item"])
		keep[text(item["id"])] = true
		messageIDs[text(item["messageId"])] = true
	}
	if more {
		items := []any{}
		for _, item := range arr(clean["turnItems"]) {
			if keep[text(obj(item)["id"])] {
				items = append(items, item)
			}
		}
		clean["turnItems"] = items
		messages := []any{}
		for _, message := range arr(clean["messages"]) {
			if messageIDs[text(obj(message)["id"])] {
				messages = append(messages, message)
			}
		}
		clean["messages"] = messages
	}
	var ordinal any
	for _, run := range arr(clean["runs"]) {
		n := number(obj(run)["ordinal"])
		if ordinal == nil || n > number(ordinal) {
			ordinal = n
		}
	}
	return Object{"kind": "snapshot", "snapshotSequence": sequence, "projection": clean, "historyCursor": cursor, "hasMoreHistory": more, "latestLocalTurnOrdinal": ordinal}
}
func (s *Service) decodeCursor(raw, thread, session string) (int64, error) {
	invalid := errors.New("invalid thread history cursor")
	if len(raw) > 4096 {
		return 0, invalid
	}
	parts := strings.Split(raw, ".")
	if len(parts) != 2 {
		return 0, invalid
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return 0, invalid
	}
	mac := hmac.New(sha256.New, s.cursorKey)
	mac.Write([]byte(parts[0]))
	if !hmac.Equal(signature, mac.Sum(nil)) {
		return 0, invalid
	}
	body, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return 0, invalid
	}
	var cursor Object
	if json.Unmarshal(body, &cursor) != nil || cursor["thread"] != thread || cursor["session"] != session || number(cursor["expires"]) <= time.Now().Unix() || number(cursor["before"]) < 0 {
		return 0, invalid
	}
	return number(cursor["before"]), nil
}
func (s *Service) handleThreadHistory(w http.ResponseWriter, r *http.Request) {
	session, p, sequence, ok := s.admitThread(w, r)
	if !ok {
		return
	}
	raw := r.URL.Query().Get("cursor")
	if raw == "" {
		refusal(w, 400, "invalid_request")
		return
	}
	thread := r.URL.Query().Get("thread")
	before, err := s.decodeCursor(raw, thread, session.SessionID)
	if err != nil {
		refusal(w, 500, "thread_read_failed")
		return
	}
	rows := []any{}
	for _, row := range projectedRows(p) {
		if number(obj(row)["position"]) < before {
			rows = append(rows, row)
		}
	}
	more := len(rows) > windowRows
	var next any
	if more {
		rows = rows[len(rows)-windowRows:]
		next = s.signCursor(thread, session.SessionID, number(obj(rows[0])["position"]))
	}
	jsonResponse(w, 200, Object{"snapshotSequence": sequence, "items": rows, "nextCursor": next, "hasMoreHistory": more, "subagents": []any{}})
}
func (s *Service) handleThreadItem(w http.ResponseWriter, r *http.Request) {
	_, p, _, ok := s.admitThread(w, r)
	if !ok {
		return
	}
	id := r.URL.Query().Get("item")
	if id == "" {
		refusal(w, 400, "invalid_request")
		return
	}
	var item any
	for _, row := range projectedRows(p) {
		candidate := obj(obj(row)["item"])
		if candidate["id"] == id {
			item = candidate
			break
		}
	}
	if item == nil {
		for _, candidate := range arr(p["turnItems"]) {
			if obj(candidate)["id"] == id {
				item = candidate
				break
			}
		}
	}
	jsonResponse(w, 200, Object{"item": item})
}
func sendSSE(w http.ResponseWriter, item Object) error {
	if _, err := fmt.Fprintf(w, "data: %s\n\n", jsonValue(item)); err != nil {
		return err
	}
	return http.NewResponseController(w).Flush()
}
func (s *Service) handleThreadStream(w http.ResponseWriter, r *http.Request) {
	// Subscribe before reading the initial projection so no thread update is lost.
	changes, unsubscribe := s.db.Subscribe()
	defer unsubscribe()
	authChanges, unsubscribeAuth := s.cfg.Auth.SubscribeChanges()
	defer unsubscribeAuth()
	settings, unsubscribeSettings := s.settingsChanges()
	defer unsubscribeSettings()
	session, p, sequence, ok := s.admitThread(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	release := s.cfg.Auth.TrackConnection(session.SessionID, cancel)
	defer release()
	thread := r.URL.Query().Get("thread")
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(200)
	if sendSSE(w, s.openingSnapshot(p, sequence, session)) != nil {
		return
	}
	tick := time.NewTicker(20 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case _, open := <-changes:
			if !open {
				return
			}
		case _, open := <-authChanges:
			if !open {
				return
			}
		case _, open := <-settings:
			if !open {
				settings = nil
			}
		case <-tick.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			if http.NewResponseController(w).Flush() != nil {
				return
			}
		}
		if !s.enabled() || s.cfg.Auth.CheckPeerSession(session) != nil {
			return
		}
		if _, _, err := s.projection(ctx, thread); err != nil {
			return
		}
		for {
			events, err := s.db.Events(ctx, sequence, thread, 512)
			if err != nil {
				return
			}
			for _, event := range events {
				sequence = event.Sequence
				if event.Kind == "domain" {
					if sendSSE(w, Object{"kind": "event", "sequence": sequence, "event": event.Body}) != nil {
						return
					}
				}
			}
			if len(events) < 512 {
				break
			}
		}
	}
}
