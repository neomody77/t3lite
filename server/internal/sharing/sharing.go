// Package sharing owns guest state in thread projections. Guest credentials are
// issued and checked by auth and never become environment sessions.
package sharing

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"t3lite.local/server/internal/assets"
	"t3lite.local/server/internal/auth"
	"t3lite.local/server/internal/orchestration"
	"t3lite.local/server/internal/sharing/lifecycle"
	"t3lite.local/server/internal/store"
)

type Object = map[string]any

func text(v any) string { s, _ := v.(string); return s }
func obj(v any) Object  { x, _ := v.(map[string]any); return x }
func arr(v any) []any   { x, _ := v.([]any); return x }
func num(v any) int64 {
	switch x := v.(type) {
	case float64:
		return int64(x)
	case int:
		return int64(x)
	case int64:
		return x
	}
	return 0
}
func now() string { return time.Now().UTC().Format(time.RFC3339Nano) }

type Config struct {
	BaseDir   string
	PublicURL string
	Engine    *orchestration.Engine
	Auth      *auth.Service
	Assets    *assets.Service
	Settings  func() Object
}
type Service struct {
	cfg    Config
	Auth   *auth.Service
	Assets *assets.Service
	mu     sync.Mutex
	// Only image paths in assistant replies actually delivered to this share qualify.
	sent       map[string]map[string]string
	historyKey []byte
}
type Error struct{ Value Object }

func (e *Error) Error() string {
	if s := text(e.Value["message"]); s != "" {
		return s
	}
	return text(e.Value["reason"])
}
func (e *Error) Wire() map[string]any         { return e.Value }
func (e *Error) MarshalJSON() ([]byte, error) { return json.Marshal(e.Value) }
func createError(reason string) error {
	return &Error{Object{"_tag": "GuestShareCreateError", "reason": reason}}
}
func guestError(reason string) error {
	messages := map[string]string{"invalid": "This guest link is not valid.", "inactive": "This guest link is no longer active.", "unavailable": "This item is not available.", "stale_page": "This page is for an older guest link. Reload it to continue.", "empty": "Write a message or attach a file.", "busy": "Wait for the owner to answer your earlier messages.", "files_busy": "Wait for the owner to answer your earlier messages before you attach more files.", "too_many_files": "Attach up to 4 files to a message.", "too_large": "Attached files can total up to 10 MB per message.", "unsupported_file": "This file cannot be attached. Images must be PNG, JPEG, GIF, or WebP.", "rejected": "The owner's server rejected this request."}
	return &Error{Object{"reason": reason, "message": messages[reason]}}
}
func New(cfg Config) (*Service, error) {
	if cfg.Engine == nil || cfg.Engine.Store == nil {
		return nil, errors.New("sharing Engine is required")
	}
	if cfg.PublicURL != "" {
		u, e := url.Parse(cfg.PublicURL)
		if e != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil {
			return nil, errors.New("invalid guest public URL")
		}
	}
	if cfg.Settings == nil {
		cfg.Settings = cfg.Engine.Settings
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	s := &Service{cfg: cfg, Auth: cfg.Auth, Assets: cfg.Assets, sent: map[string]map[string]string{}, historyKey: key}
	cfg.Engine.ReleaseGuestAttachments = s.releaseGuestAttachments
	return s, nil
}
func (s *Service) GuestSharingEnabled(ctx context.Context) bool {
	return s.cfg.Settings != nil && s.cfg.Settings()["guestSharingEnabled"] == true
}
func (s *Service) GuestPublicHost(ctx context.Context) (string, error) {
	u, e := url.Parse(s.cfg.PublicURL)
	if e != nil || u.Host == "" {
		return "", errors.New("guest public host unavailable")
	}
	return u.Host, nil
}
func (s *Service) LookupGuestShare(ctx context.Context, id string) (*auth.GuestShare, error) {
	var out *auth.GuestShare
	err := s.cfg.Engine.Store.View(ctx, func(tx *store.Tx) error {
		ps, e := tx.ListThreadHeaders()
		if e != nil {
			return e
		}
		for _, p := range ps {
			t := obj(p["thread"])
			share := obj(t["guestShare"])
			if text(share["id"]) != id {
				continue
			}
			expiry, e := time.Parse(time.RFC3339Nano, text(share["expiresAt"]))
			if e != nil {
				return e
			}
			out = &auth.GuestShare{ThreadID: text(t["id"]), ID: id, Host: text(share["host"]), ExpiresAt: expiry, GuestName: text(share["guestName"]), Archived: t["archivedAt"] != nil, Deleted: t["deletedAt"] != nil}
			return nil
		}
		return store.ErrNotFound
	})
	return out, err
}
func (s *Service) active(ctx context.Context, t Object, id string) bool {
	share := obj(t["guestShare"])
	expiry, e := time.Parse(time.RFC3339Nano, text(share["expiresAt"]))
	host, he := s.GuestPublicHost(ctx)
	return e == nil && he == nil && s.GuestSharingEnabled(ctx) && text(share["id"]) == id && share["host"] == host && expiry.After(time.Now()) && t["archivedAt"] == nil && t["deletedAt"] == nil
}
func emit(tx *store.Tx, id, kind string, payload Object) error {
	_, e := tx.Emit(id, "domain", Object{"id": assets.UUID(), "threadId": id, "occurredAt": now(), "type": kind, "payload": payload})
	return e
}
func persist(tx *store.Tx, p Object) error {
	t := obj(p["thread"])
	t["updatedAt"] = now()
	p["updatedAt"] = t["updatedAt"]
	if e := emit(tx, text(t["id"]), "thread.guest-share-updated", t); e != nil {
		return e
	}
	return tx.Put("thread", text(t["id"]), p)
}
func (s *Service) RedeemGuestShare(ctx context.Context, threadID, shareID, name string) error {
	_, e := s.cfg.Engine.Store.Update(ctx, "", nil, func(tx *store.Tx) (any, error) {
		p, e := tx.Get("thread", threadID)
		if e != nil {
			return nil, e
		}
		t := obj(p["thread"])
		if !s.active(ctx, t, shareID) {
			return nil, guestError("inactive")
		}
		share := obj(t["guestShare"])
		if share["guestName"] == nil {
			share["guestName"] = name
		}
		return nil, persist(tx, p)
	})
	return e
}
func HasMethod(method string) bool              { return method == "guestShare.create" }
func (s *Service) HasMethod(method string) bool { return HasMethod(method) }
func (s *Service) Dispatch(ctx context.Context, method string, in Object) (any, error) {
	if method != "guestShare.create" {
		return nil, errors.New("unknown sharing method")
	}
	if s.Auth == nil {
		return nil, createError("connect_unavailable")
	}
	if e := s.Auth.CheckSession(auth.CurrentSession(ctx), "access:write", "orchestration:read"); e != nil {
		return nil, e
	}
	return s.Create(ctx, text(in["threadId"]))
}
func (s *Service) Create(ctx context.Context, id string) (Object, error) {
	if !s.GuestSharingEnabled(ctx) {
		return nil, createError("disabled")
	}
	host, e := s.GuestPublicHost(ctx)
	if e != nil || s.Auth == nil {
		return nil, createError("connect_unavailable")
	}
	shareID := strings.ReplaceAll(assets.UUID(), "-", "")
	var share Object
	_, e = s.cfg.Engine.Store.Update(ctx, "", nil, func(tx *store.Tx) (any, error) {
		p, e := tx.Get("thread", id)
		if e != nil {
			return nil, e
		}
		t := obj(p["thread"])
		if t["archivedAt"] != nil || t["deletedAt"] != nil {
			return nil, errors.New("thread unavailable")
		}
		for _, m := range arr(obj(t["guestShare"])["messages"]) {
			if obj(m)["status"] == "pending" {
				return nil, errors.New("pending guest messages must be resolved")
			}
		}
		share = Object{"id": shareID, "host": host, "createdAt": now(), "expiresAt": time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339Nano), "guestName": nil, "messages": []any{}}
		t["guestShare"] = share
		return nil, persist(tx, p)
	})
	if e != nil {
		return nil, createError("thread_unavailable")
	}
	token, e := s.Auth.CreateGuestInvite(ctx, shareID)
	if e != nil {
		return nil, createError("changed")
	}
	u, _ := url.Parse(s.cfg.PublicURL)
	return Object{"url": u.Scheme + "://" + host + "/guest#" + token, "share": share}, nil
}
func HandlesCommand(cmd Object) bool {
	switch text(cmd["type"]) {
	case "thread.guest-share.close", "thread.guest-message.dismiss":
		return true
	case "message.dispatch":
		return text(cmd["guestMessageId"]) != ""
	}
	return false
}
func (s *Service) HandlesCommand(cmd Object) bool { return HandlesCommand(cmd) }
func (s *Service) DispatchCommand(ctx context.Context, cmd Object) (any, error) {
	if !HandlesCommand(cmd) || text(cmd["commandId"]) == "" || text(cmd["threadId"]) == "" {
		return nil, errors.New("invalid guest command")
	}
	if s.Auth == nil {
		return nil, auth.RequireScopes(nil, "orchestration:operate")
	}
	if e := s.Auth.CheckSession(auth.CurrentSession(ctx), "orchestration:operate"); e != nil {
		return nil, e
	}
	var released []string
	result, e := s.cfg.Engine.Store.Update(ctx, text(cmd["commandId"]), cmd, func(tx *store.Tx) (any, error) {
		p, e := tx.Get("thread", text(cmd["threadId"]))
		if e != nil {
			return nil, e
		}
		t := obj(p["thread"])
		if t["deletedAt"] != nil {
			return nil, errors.New("thread deleted")
		}
		share := obj(t["guestShare"])
		if text(cmd["type"]) == "thread.guest-share.close" {
			if share == nil {
				return Object{"sequence": tx.Sequence()}, nil
			}
			released = lifecycle.Close(t)
		} else {
			var message Object
			for _, v := range arr(share["messages"]) {
				m := obj(v)
				if m["id"] == cmd["guestMessageId"] {
					message = m
					break
				}
			}
			if message == nil || message["status"] != "pending" {
				return nil, errors.New("guest message is not pending")
			}
			if cmd["type"] == "thread.guest-message.dismiss" {
				message["status"] = "dismissed"
				for _, a := range arr(message["attachments"]) {
					released = append(released, text(obj(a)["id"]))
				}
			} else {
				if e = s.enqueueGuest(tx, p, cmd, message, share); e != nil {
					return nil, e
				}
				message["status"] = "sent"
			}
			share["messages"] = trimResolved(arr(share["messages"]))
		}
		if e = persist(tx, p); e != nil {
			return nil, e
		}
		return Object{"sequence": tx.Sequence()}, nil
	})
	if e == nil {
		s.releaseGuestAttachments(released)
	}
	return result, e
}

func (s *Service) releaseGuestAttachments(ids []string) {
	if s.Assets == nil {
		return
	}
	for _, id := range ids {
		_ = s.Assets.DeleteAttachment(id)
	}
}

func trimResolved(messages []any) []any {
	budget := 20
	out := []any{}
	for i := len(messages) - 1; i >= 0; i-- {
		if obj(messages[i])["status"] != "pending" {
			if budget == 0 {
				continue
			}
			budget--
		}
		out = append(out, messages[i])
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}
func (s *Service) enqueueGuest(tx *store.Tx, p, cmd, message, share Object) error {
	t := obj(p["thread"])
	id, mid := text(t["id"]), text(cmd["messageId"])
	if mid == "" {
		return errors.New("messageId is required")
	}
	for _, v := range arr(p["messages"]) {
		if obj(v)["id"] == mid {
			return errors.New("messageId already exists")
		}
	}
	mode := text(obj(cmd["dispatchMode"])["type"])
	if mode == "steer_active" || mode == "restart_active" {
		return errors.New("guest messages start a turn")
	}
	selection := obj(t["modelSelection"])
	if v := obj(cmd["modelSelection"]); v != nil {
		selection = v
	}
	ordinal := len(arr(p["runs"])) + 1
	rid := fmt.Sprintf("run:thread:%s:ordinal:%d", id, ordinal)
	nid := "node:" + rid + ":root"
	stamp := now()
	name := text(message["guestName"])
	if name == "" {
		name = text(share["guestName"])
	}
	if name == "" {
		name = "Guest"
	}
	guest := Object{"guestMessageId": message["id"], "shareId": share["id"], "name": name, "text": message["text"]}
	messageContext := Object{"version": 1, "records": []any{}, "guest": guest}
	body := "Message from guest " + name + ", sent by the owner:\n\n" + text(message["text"])
	run := Object{"id": rid, "threadId": id, "ordinal": ordinal, "providerInstanceId": selection["instanceId"], "modelSelection": selection, "providerThreadId": nil, "userMessageId": mid, "rootNodeId": nid, "activeAttemptId": nil, "status": "queued", "queuePosition": ordinal, "requestedAt": stamp, "startedAt": nil, "completedAt": nil, "checkpointId": nil, "contextHandoffId": nil}
	if mode == "defer_start" {
		run["queueHeld"] = true
	}
	for _, key := range []string{"freshContext", "outputSchema"} {
		if v, ok := cmd[key]; ok {
			run[key] = v
		}
	}
	attachments := arr(message["attachments"])
	if attachments == nil {
		attachments = []any{}
	}
	msg := Object{"createdBy": "user", "creationSource": "web", "id": mid, "threadId": id, "runId": rid, "nodeId": nid, "role": "user", "text": body, "context": messageContext, "attachments": attachments, "streaming": false, "createdAt": stamp, "updatedAt": stamp}
	node := Object{"id": nid, "threadId": id, "runId": rid, "parentNodeId": nil, "rootNodeId": nid, "kind": "root_turn", "status": "pending", "countsForRun": true, "providerThreadId": nil, "providerTurnId": nil, "nativeItemRef": nil, "runtimeRequestId": nil, "checkpointScopeId": nil, "startedAt": stamp, "completedAt": nil}
	item := Object{"id": "item:" + mid, "threadId": id, "runId": rid, "nodeId": nid, "providerThreadId": nil, "providerTurnId": nil, "nativeItemRef": nil, "parentItemId": nil, "ordinal": len(arr(p["turnItems"])), "status": "completed", "title": nil, "startedAt": stamp, "completedAt": stamp, "updatedAt": stamp, "type": "user_message", "createdBy": "user", "creationSource": "web", "text": body, "context": messageContext, "attachments": attachments, "messageId": mid, "inputIntent": "turn_start"}
	for _, entry := range []struct {
		key, kind string
		value     Object
	}{{"runs", "run.created", run}, {"nodes", "node.updated", node}, {"messages", "message.updated", msg}, {"turnItems", "turn-item.updated", item}} {
		p[entry.key] = append(arr(p[entry.key]), entry.value)
		if e := emit(tx, id, entry.kind, entry.value); e != nil {
			return e
		}
	}
	orchestration.RebuildVisibleTurnItems(p)
	return tx.Enqueue(rid, "run", Object{"threadId": id, "runId": rid})
}
func (s *Service) submit(ctx context.Context, session *auth.GuestSession, shareID, body string, attachments []any) error {
	body = strings.TrimSpace(body)
	if shareID != session.ShareID {
		return guestError("stale_page")
	}
	if len(utf16.Encode([]rune(body))) > 4000 {
		return guestError("rejected")
	}
	if body == "" && len(attachments) == 0 {
		return guestError("empty")
	}
	_, e := s.cfg.Engine.Store.Update(ctx, "", nil, func(tx *store.Tx) (any, error) {
		p, e := tx.Get("thread", session.ThreadID)
		if e != nil {
			return nil, e
		}
		t := obj(p["thread"])
		if !s.active(ctx, t, session.ShareID) {
			return nil, guestError("inactive")
		}
		share := obj(t["guestShare"])
		pending := 0
		var bytes int64
		for _, v := range arr(share["messages"]) {
			m := obj(v)
			if m["status"] == "pending" {
				pending++
				for _, a := range arr(m["attachments"]) {
					bytes += num(obj(a)["sizeBytes"])
				}
			}
		}
		if pending >= 3 {
			return nil, guestError("busy")
		}
		for _, a := range attachments {
			bytes += num(obj(a)["sizeBytes"])
		}
		if bytes > 20<<20 {
			return nil, guestError("files_busy")
		}
		message := Object{"id": assets.UUID(), "guestName": session.GuestName, "text": body, "status": "pending", "submittedAt": now()}
		if len(attachments) > 0 {
			message["attachments"] = attachments
		}
		share["messages"] = trimResolved(append(arr(share["messages"]), message))
		if t["settledOverride"] == "settled" {
			t["settledOverride"] = nil
			t["settledAt"] = nil
			t["unsettledAt"] = now()
		}
		return nil, persist(tx, p)
	})
	return e
}
func (s *Service) Register(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/guest/messages", s.handleMessages)
	mux.HandleFunc("GET /api/guest/stream", s.handleStream)
	mux.HandleFunc("GET /api/guest/render", s.handleRender)
	mux.HandleFunc("GET /api/guest/item", s.handleItem)
	mux.HandleFunc("GET /api/guest/history", s.handleHistory)
	mux.HandleFunc("GET /api/guest/command-output", s.handleCommandOutput)
	mux.HandleFunc("GET /api/guest/attachment", s.handleAttachment)
	mux.HandleFunc("GET /api/guest/media", s.handleMedia)
}
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func writeError(w http.ResponseWriter, e error) {
	reason := "rejected"
	message := "The owner's server rejected this request."
	var ge *Error
	var ae *auth.GuestError
	if errors.As(e, &ge) {
		reason = text(ge.Value["reason"])
		message = text(ge.Value["message"])
	} else if errors.As(e, &ae) {
		reason = ae.Reason
		message = ae.Message
	}
	status := 409
	switch reason {
	case "invalid", "inactive", "unavailable":
		status = 403
	case "empty", "too_many_files", "too_large", "unsupported_file":
		status = 400
	}
	writeJSON(w, status, Object{"reason": reason, "message": message})
}
func (s *Service) authenticate(w http.ResponseWriter, r *http.Request) (*auth.GuestSession, bool) {
	if s.Auth == nil {
		writeError(w, guestError("inactive"))
		return nil, false
	}
	session, e := s.Auth.AuthenticateGuest(r)
	if e != nil {
		writeError(w, e)
		return nil, false
	}
	return session, true
}
func (s *Service) projection(ctx context.Context, session *auth.GuestSession) (Object, int64, error) {
	var p Object
	var sequence int64
	e := s.cfg.Engine.Store.View(ctx, func(tx *store.Tx) error {
		var e error
		p, e = tx.Get("thread", session.ThreadID)
		if e != nil {
			return e
		}
		if !s.active(ctx, obj(p["thread"]), session.ShareID) {
			return guestError("inactive")
		}
		sequence = tx.Sequence()
		return nil
	})
	if e == nil {
		store.RestoreUserMessageContexts(p)
	}
	return p, sequence, e
}
func (s *Service) handleMessages(w http.ResponseWriter, r *http.Request) {
	session, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 11<<20)
	attachments := []any{}
	committed := false
	defer func() {
		if !committed && s.Assets != nil {
			for _, a := range attachments {
				_ = s.Assets.DeleteAttachment(text(obj(a)["id"]))
			}
		}
	}()
	var shareID, body string
	mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mt == "multipart/form-data" {
		reader, e := r.MultipartReader()
		if e != nil {
			writeJSON(w, 400, Object{"reason": "invalid", "message": "The request was not valid."})
			return
		}
		var total int64
		files := 0
		for {
			part, e := reader.NextPart()
			if e == io.EOF {
				break
			}
			if e != nil {
				writeError(w, guestError("too_large"))
				return
			}
			name := part.FormName()
			if part.FileName() == "" {
				b, e := io.ReadAll(io.LimitReader(part, 20000))
				if e != nil {
					writeError(w, guestError("rejected"))
					return
				}
				switch name {
				case "shareId":
					shareID = string(b)
				case "text":
					body = string(b)
				}
				part.Close()
				continue
			}
			if name != "file" {
				part.Close()
				continue
			}
			files++
			if files > 4 {
				writeError(w, guestError("too_many_files"))
				return
			}
			bytes, e := io.ReadAll(io.LimitReader(part, (10<<20)+1))
			part.Close()
			total += int64(len(bytes))
			if e != nil || total > 10<<20 {
				writeError(w, guestError("too_large"))
				return
			}
			if s.Assets == nil {
				writeError(w, guestError("unavailable"))
				return
			}
			mimeType := strings.TrimSpace(strings.ToLower(strings.Split(part.Header.Get("Content-Type"), ";")[0]))
			if mimeType == "" || len(mimeType) > 100 {
				mimeType = "application/octet-stream"
			}
			if strings.HasPrefix(mimeType, "image/") && !assets.MatchesImage(mimeType, bytes) {
				writeError(w, guestError("unsupported_file"))
				return
			}
			fileName := safeName(part.FileName())
			ext := strings.ToLower(filepath.Ext(fileName))
			if !regexp.MustCompile(`^\.[a-z0-9]{1,10}$`).MatchString(ext) || ext == ".part" {
				ext = ".bin"
			}
			id := assets.ThreadSegment(session.ThreadID) + "-" + assets.UUID() + "-" + strings.TrimPrefix(ext, ".")
			a, e := s.Assets.StoreAttachment(id, fileName, mimeType, strings.NewReader(string(bytes)), int64(len(bytes)))
			if e != nil {
				writeError(w, guestError("unsupported_file"))
				return
			}
			attachments = append(attachments, a)
		}
	} else {
		var in struct {
			ShareID string `json:"shareId"`
			Text    string `json:"text"`
		}
		decoder := json.NewDecoder(r.Body)
		if decoder.Decode(&in) != nil {
			writeJSON(w, 400, Object{"reason": "invalid", "message": "The request was not valid."})
			return
		}
		var extra any
		if decoder.Decode(&extra) != io.EOF {
			writeJSON(w, 400, Object{"reason": "invalid", "message": "The request was not valid."})
			return
		}
		shareID, body = in.ShareID, in.Text
	}
	if shareID == "" || len(utf16.Encode([]rune(strings.TrimSpace(body)))) > 4000 {
		writeJSON(w, 400, Object{"reason": "invalid", "message": "The request was not valid."})
		return
	}
	if e := s.submit(r.Context(), session, shareID, body, attachments); e != nil {
		writeError(w, e)
		return
	}
	committed = true
	w.WriteHeader(http.StatusNoContent)
}
func scrub(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := Object{}
		for k, v := range x {
			if text(x["type"]) == "file_change" && (k == "diffStr" || k == "oldStr" || k == "newStr") {
				continue
			}
			out[k] = scrub(v)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, v := range x {
			out[i] = scrub(v)
		}
		return out
	}
	return v
}
func view(t Object, session *auth.GuestSession) Object {
	share := obj(t["guestShare"])
	name := text(obj(t["modelSelection"])["model"])
	if name == "" {
		name = "Unknown model"
	}
	return Object{"shareId": share["id"], "title": t["title"], "guestName": session.GuestName, "expiresAt": share["expiresAt"], "messages": share["messages"], "model": Object{"driver": nil, "name": name}}
}
func sse(w http.ResponseWriter, v any) error {
	b, e := json.Marshal(v)
	if e != nil {
		return e
	}
	if _, e = fmt.Fprintf(w, "data: %s\n\n", b); e != nil {
		return e
	}
	return http.NewResponseController(w).Flush()
}
func startSSE(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store, no-transform")
	w.Header().Set("X-Accel-Buffering", "no")
}
func (s *Service) remember(shareID string, items []any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sent[shareID] == nil {
		if len(s.sent) >= 256 {
			for id := range s.sent {
				delete(s.sent, id)
				break
			}
		}
		s.sent[shareID] = map[string]string{}
	}
	for _, v := range items {
		it := obj(v)
		if it["type"] == "assistant_message" {
			if len(s.sent[shareID]) >= 2000 {
				for id := range s.sent[shareID] {
					delete(s.sent[shareID], id)
					break
				}
			}
			s.sent[shareID][text(it["id"])] = text(it["text"])
		}
	}
}
func (s *Service) handleStream(w http.ResponseWriter, r *http.Request) {
	session, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	changes, unsubscribe := s.cfg.Engine.Store.Subscribe()
	defer unsubscribe()
	p, sequence, e := s.projection(r.Context(), session)
	if e != nil {
		writeError(w, e)
		return
	}
	share := obj(obj(p["thread"])["guestShare"])
	expiry, _ := time.Parse(time.RFC3339Nano, text(share["expiresAt"]))
	timer := time.NewTimer(time.Until(expiry))
	defer timer.Stop()
	tick := time.NewTicker(20 * time.Second)
	defer tick.Stop()
	startSSE(w)
	if sse(w, Object{"type": "view", "view": view(obj(p["thread"]), session)}) != nil {
		return
	}
	snapshot := s.openingSnapshot(p, sequence, session)
	s.remember(session.ShareID, snapshotItems(obj(snapshot["projection"])))
	if sse(w, Object{"type": "thread", "item": snapshot}) != nil {
		return
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case <-timer.C:
			_ = sse(w, Object{"type": "ended"})
			return
		case _, open := <-changes:
			if !open {
				return
			}
		case <-tick.C:
			if _, e = s.Auth.AuthenticateGuest(r); e != nil {
				return
			}
			if _, e = fmt.Fprint(w, ": ping\n\n"); e != nil {
				return
			}
			if http.NewResponseController(w).Flush() != nil {
				return
			}
		}
		if _, e = s.Auth.AuthenticateGuest(r); e != nil {
			_ = sse(w, Object{"type": "ended"})
			return
		}
		for {
			events, e := s.cfg.Engine.Store.Events(r.Context(), sequence, session.ThreadID, 512)
			if e != nil {
				return
			}
			for _, event := range events {
				kind := text(event.Body["type"])
				if kind == "thread.archived" || kind == "thread.deleted" || (kind == "thread.guest-share-updated" && !s.active(r.Context(), obj(event.Body["payload"]), session.ShareID)) {
					_ = sse(w, Object{"type": "ended"})
					return
				}
				sequence = event.Sequence
				if event.Body["type"] == "turn-item.updated" {
					s.remember(session.ShareID, []any{event.Body["payload"]})
				}
				if sse(w, Object{"type": "thread", "item": Object{"kind": "event", "sequence": sequence, "event": scrub(event.Body)}}) != nil {
					return
				}
				if event.Body["type"] == "thread.guest-share-updated" || event.Body["type"] == "thread.metadata-updated" || event.Body["type"] == "thread.model-selection-updated" {
					t := obj(event.Body["payload"])
					if sse(w, Object{"type": "view", "view": view(t, session)}) != nil {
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
func findItem(p Object, id string) Object {
	for _, v := range arr(p["turnItems"]) {
		it := obj(v)
		if text(it["id"]) == id {
			return it
		}
	}
	for _, v := range arr(p["visibleTurnItems"]) {
		it := obj(obj(v)["item"])
		if text(it["id"]) == id {
			return it
		}
	}
	return nil
}
func (s *Service) authorizedItem(w http.ResponseWriter, r *http.Request) (*auth.GuestSession, Object, bool) {
	session, ok := s.authenticate(w, r)
	if !ok {
		return nil, nil, false
	}
	p, _, e := s.projection(r.Context(), session)
	if e != nil {
		writeError(w, e)
		return nil, nil, false
	}
	it := findItem(p, r.URL.Query().Get("item"))
	if it == nil {
		writeError(w, guestError("unavailable"))
		return nil, nil, false
	}
	return session, it, true
}
func (s *Service) handleItem(w http.ResponseWriter, r *http.Request) {
	_, it, ok := s.authorizedItem(w, r)
	if !ok {
		return
	}
	writeJSON(w, 200, Object{"item": scrub(it)})
}
func (s *Service) handleHistory(w http.ResponseWriter, r *http.Request) {
	session, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	c, e := s.decodeCursor(r.URL.Query().Get("cursor"), session)
	if e != nil {
		writeError(w, guestError("unavailable"))
		return
	}
	p, sequence, e := s.projection(r.Context(), session)
	if e != nil {
		writeError(w, e)
		return
	}
	rows := projectedRows(p)
	end := 0
	for end < len(rows) && num(obj(rows[end])["position"]) < c.Before {
		end++
	}
	start := end - 100
	if start < 0 {
		start = 0
	}
	selected := rows[start:end]
	var next any
	if start > 0 {
		next = s.cursor(session, num(obj(rows[start])["position"]))
	}
	s.remember(session.ShareID, rowItems(selected))
	writeJSON(w, 200, Object{"snapshotSequence": sequence, "items": scrub(selected), "nextCursor": next, "hasMoreHistory": start > 0})
}
func (s *Service) handleRender(w http.ResponseWriter, r *http.Request) {
	_, it, ok := s.authorizedItem(w, r)
	if !ok {
		return
	}
	render := htmlReference(it["output"], 0)
	id := text(render["attachmentId"])
	tool := text(it["toolName"])
	if it["type"] != "dynamic_tool" || !strings.HasPrefix(id, assets.ThreadSegment(text(it["threadId"]))+"-") || id == "" || !(strings.Contains(tool, "html_render") || tool == "execute") || s.Assets == nil {
		writeError(w, guestError("unavailable"))
		return
	}
	if e := s.Assets.ServeAttachment(w, r, id, text(render["title"]), "text/html", false); e != nil {
		writeError(w, guestError("unavailable"))
	}
}
func (s *Service) handleAttachment(w http.ResponseWriter, r *http.Request) {
	session, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	p, _, e := s.projection(r.Context(), session)
	if e != nil {
		writeError(w, e)
		return
	}
	id := r.URL.Query().Get("id")
	var found Object
	scan := func(messages []any) {
		for _, v := range messages {
			m := obj(v)
			if m["status"] == "dismissed" {
				continue
			}
			for _, a := range arr(m["attachments"]) {
				if text(obj(a)["id"]) == id {
					found = obj(a)
				}
			}
		}
	}
	scan(arr(obj(obj(p["thread"])["guestShare"])["messages"]))
	scan(arr(p["messages"]))
	for _, v := range arr(p["visibleTurnItems"]) {
		scan([]any{obj(v)["item"]})
	}
	if found == nil || s.Assets == nil {
		writeError(w, guestError("unavailable"))
		return
	}
	mt := text(found["mimeType"])
	download := mt != "image/png" && mt != "image/jpeg" && mt != "image/gif" && mt != "image/webp"
	if e = s.Assets.ServeAttachment(w, r, id, text(found["name"]), mt, download); e != nil {
		writeError(w, guestError("unavailable"))
	}
}

var markdownImages = regexp.MustCompile(`!\[[^\]]*\]\(<?([^\s)>]+)>?(?:\s+[^)]*)?\)`)
var markdownAngleImages = regexp.MustCompile(`!\[[^\]]*\]\(<([^>]+)>\)`)
var htmlImages = regexp.MustCompile(`(?i)<img\b[^>]*\bsrc\s*=\s*["']([^"']+)["']`)

func (s *Service) handleMedia(w http.ResponseWriter, r *http.Request) {
	session, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	path := r.URL.Query().Get("path")
	if !filepath.IsAbs(path) || strings.HasPrefix(path, "//") || s.Assets == nil || s.Assets.IsInternalPath(path) {
		writeError(w, guestError("unavailable"))
		return
	}
	mt := mime.TypeByExtension(filepath.Ext(path))
	mt = strings.Split(mt, ";")[0]
	if mt != "image/png" && mt != "image/jpeg" && mt != "image/gif" && mt != "image/webp" {
		writeError(w, guestError("unavailable"))
		return
	}
	allowed := false
	s.mu.Lock()
	for _, body := range s.sent[session.ShareID] {
		for _, pattern := range []*regexp.Regexp{markdownImages, markdownAngleImages, htmlImages} {
			for _, match := range pattern.FindAllStringSubmatch(body, -1) {
				source := match[1]
				if u, e := url.Parse(source); e == nil && (u.Scheme == "file" || u.Scheme == "") && u.Host == "" {
					source = u.Path
				}
				if source == path {
					allowed = true
				}
			}
		}
	}
	s.mu.Unlock()
	if !allowed {
		writeError(w, guestError("unavailable"))
		return
	}
	f, info, e := assets.OpenExactFile(path)
	if e != nil {
		writeError(w, guestError("unavailable"))
		return
	}
	defer f.Close()
	head := make([]byte, 16)
	n, _ := f.ReadAt(head, 0)
	if !assets.MatchesImage(mt, head[:n]) {
		writeError(w, guestError("unavailable"))
		return
	}
	assets.ServeFile(w, r, f, info, filepath.Base(path), mt, false)
}
func (s *Service) handleCommandOutput(w http.ResponseWriter, r *http.Request) {
	session, it, ok := s.authorizedItem(w, r)
	if !ok {
		return
	}
	if it["type"] != "command_execution" {
		writeError(w, guestError("unavailable"))
		return
	}
	changes, unsubscribe := s.cfg.Engine.Store.Subscribe()
	defer unsubscribe()
	startSSE(w)
	tick := time.NewTicker(20 * time.Second)
	defer tick.Stop()
	previous := ""
	first := true
	for {
		p, _, e := s.projection(r.Context(), session)
		if e != nil {
			return
		}
		current := findItem(p, text(it["id"]))
		if current == nil {
			return
		}
		body := text(current["output"])
		if body == "" {
			body = text(current["aggregatedOutput"])
		}
		running := current["status"] == "running" || current["status"] == "in_progress"
		truncated := false
		if len(body) > 256<<10 {
			body = body[len(body)-(256<<10):]
			truncated = true
		}
		if first || body != previous || !running {
			if sse(w, Object{"kind": "replace", "text": body, "truncated": truncated, "running": running}) != nil {
				return
			}
			previous = body
			first = false
		}
		if !running {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case _, open := <-changes:
			if !open {
				return
			}
		case <-tick.C:
			if _, e = s.Auth.AuthenticateGuest(r); e != nil {
				return
			}
			if _, e = fmt.Fprint(w, ": ping\n\n"); e != nil {
				return
			}
			if http.NewResponseController(w).Flush() != nil {
				return
			}
		}
	}
}
