// Package requests answers retained request cards. It never creates cards or restores their producers.
package requests

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"sync"
	"time"

	"t3lite.local/server/internal/store"
)

type Object = map[string]any

type Config struct {
	BaseDir  string
	Store    *store.Store
	Settings func() Object
	// ResolveReference must read fresh. Neither its return value nor its error is published.
	ResolveReference func(context.Context, Object) (string, error)
	// DeliverFeedback receives only the approved, previously scrubbed card contents.
	// It must return false if the reporting integration refuses delivery. Nil means unavailable.
	DeliverFeedback func(context.Context, Object) (bool, error)
	Now             func() time.Time
}

type Service struct {
	config Config
	mu     sync.Mutex
	root   *os.Root
	key    []byte
	cipher cipher.AEAD
	closed bool
}

type Error struct{ Tag, Reason, Provider string }

func (e *Error) Error() string { return e.Tag + ": " + e.Reason }
func (e *Error) Wire() map[string]any {
	v := Object{"_tag": e.Tag, "reason": e.Reason}
	if e.Provider != "" {
		v["provider"] = e.Provider
	}
	return v
}
func secretError(reason string) error { return &Error{Tag: "SecretRequestError", Reason: reason} }
func feedbackError(reason string) error {
	return &Error{Tag: "AgentFeedbackRequestError", Reason: reason}
}
func text(v any) string { s, _ := v.(string); return s }
func obj(v any) Object  { m, _ := v.(map[string]any); return m }
func arr(v any) []any   { a, _ := v.([]any); return a }
func clone(v Object) Object {
	b, _ := json.Marshal(v)
	var out Object
	_ = json.Unmarshal(b, &out)
	return out
}
func find(p Object, key, id string) Object {
	for _, v := range arr(p[key]) {
		if m := obj(v); text(m["id"]) == id {
			return m
		}
	}
	return nil
}
func terminal(status string) bool {
	switch status {
	case "completed", "failed", "cancelled", "interrupted", "rolled_back":
		return true
	}
	return false
}
func (s *Service) now() time.Time { return s.config.Now().UTC() }

func New(c Config) (*Service, error) {
	if c.BaseDir == "" || c.Store == nil {
		return nil, errors.New("request answers require an isolated base directory and store")
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.Settings == nil {
		c.Settings = func() Object { return Object{} }
	}
	root, e := os.OpenRoot(c.BaseDir)
	if e != nil {
		return nil, e
	}
	failed := true
	defer func() {
		if failed {
			root.Close()
		}
	}()
	if e = root.MkdirAll("userdata/secrets/retained-answers", 0700); e != nil {
		return nil, e
	}
	if e = root.Chmod("userdata/secrets/retained-answers", 0700); e != nil {
		return nil, e
	}
	path := "userdata/secrets/retained-answers/master.key"
	key, e := root.ReadFile(path)
	if os.IsNotExist(e) {
		key = make([]byte, 32)
		if _, e = rand.Read(key); e != nil {
			return nil, e
		}
		partial := path + "." + rand.Text()
		if e = root.WriteFile(partial, key, 0600); e != nil {
			return nil, e
		}
		defer root.Remove(partial)
		if e = root.Link(partial, path); e != nil {
			if !os.IsExist(e) {
				return nil, e
			}
			key, e = root.ReadFile(path)
		}
	}
	if e != nil {
		return nil, e
	}
	if len(key) != 32 {
		return nil, errors.New("invalid retained answer vault key")
	}
	if e = root.Chmod(path, 0600); e != nil {
		return nil, e
	}
	block, e := aes.NewCipher(key)
	if e != nil {
		return nil, e
	}
	aead, e := cipher.NewGCM(block)
	if e != nil {
		return nil, e
	}
	failed = false
	return &Service{config: c, root: root, key: key, cipher: aead}, nil
}
func (s *Service) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	for i := range s.key {
		s.key[i] = 0
	}
	return s.root.Close()
}

func (s *Service) Dispatch(ctx context.Context, method string, p Object) (any, bool, error) {
	switch method {
	case "secrets.answerRequest":
		return nil, true, s.AnswerSecret(ctx, p)
	case "agentFeedback.answerRequest":
		return nil, true, s.AnswerFeedback(ctx, p)
	}
	return nil, false, nil
}
func Methods() []string { return []string{"agentFeedback.answerRequest", "secrets.answerRequest"} }

func (s *Service) load(ctx context.Context, threadID, itemID, kind string) (Object, Object, error) {
	var projection Object
	e := s.config.Store.View(ctx, func(tx *store.Tx) error { var e error; projection, e = tx.Get("thread", threadID); return e })
	fail := secretError
	if kind == "feedback_request" {
		fail = feedbackError
	}
	if e != nil {
		return nil, nil, fail("load_failed")
	}
	item := find(projection, "turnItems", itemID)
	if item == nil || item["type"] != kind || text(item["threadId"]) != threadID || text(item["runId"]) == "" || text(item["nodeId"]) == "" {
		return nil, nil, fail("not_found")
	}
	return projection, item, nil
}
func (s *Service) ref(thread, item, field string) string {
	m := hmac.New(sha256.New, s.key)
	_, _ = m.Write([]byte(thread + "\x00" + item))
	if field != "" {
		_, _ = m.Write([]byte("\x00" + field))
	}
	return "secret-ref:" + hex.EncodeToString(m.Sum(nil))[:32]
}
func vaultPath(ref string) string {
	return "userdata/secrets/retained-answers/" + ref[len("secret-ref:"):] + ".bin"
}
func validRef(ref string) bool {
	if len(ref) != len("secret-ref:")+32 || ref[:len("secret-ref:")] != "secret-ref:" {
		return false
	}
	decoded, e := hex.DecodeString(ref[len("secret-ref:"):])
	return e == nil && hex.EncodeToString(decoded) == ref[len("secret-ref:"):]
}
func (s *Service) save(ref, project, value string) error {
	if _, e := s.root.Lstat(vaultPath(ref)); e == nil {
		return nil
	} else if !os.IsNotExist(e) {
		return secretError("store_failed")
	}
	raw, _ := json.Marshal(Object{"projectId": project, "value": value, "savedAt": s.now().UnixMilli()})
	nonce := make([]byte, s.cipher.NonceSize())
	if _, e := rand.Read(nonce); e != nil {
		return secretError("store_failed")
	}
	encrypted := s.cipher.Seal(nonce, nonce, raw, []byte(ref))
	partial := vaultPath(ref) + "." + rand.Text()
	if e := s.root.WriteFile(partial, encrypted, 0600); e != nil {
		return secretError("store_failed")
	}
	defer s.root.Remove(partial)
	if e := s.root.Link(partial, vaultPath(ref)); e != nil && !os.IsExist(e) {
		return secretError("store_failed")
	}
	return nil
}
func (s *Service) remove(ref string) error {
	e := s.root.Remove(vaultPath(ref))
	if os.IsNotExist(e) {
		return nil
	}
	return e
}
func (s *Service) read(ref, project string) (string, error) {
	if !validRef(ref) {
		return "", secretError("invalid_ref")
	}
	b, e := s.root.ReadFile(vaultPath(ref))
	if os.IsNotExist(e) {
		return "", secretError("ref_unavailable")
	}
	if e != nil {
		return "", secretError("read_failed")
	}
	size := s.cipher.NonceSize()
	if len(b) < size {
		return "", secretError("read_failed")
	}
	plain, e := s.cipher.Open(nil, b[:size], b[size:], []byte(ref))
	if e != nil {
		return "", secretError("read_failed")
	}
	var saved struct {
		ProjectID string `json:"projectId"`
		Value     string `json:"value"`
		SavedAt   int64  `json:"savedAt"`
	}
	if json.Unmarshal(plain, &saved) != nil || saved.ProjectID != project {
		return "", secretError("ref_unavailable")
	}
	if s.now().UnixMilli()-saved.SavedAt > int64(24*time.Hour/time.Millisecond) {
		_ = s.remove(ref)
		return "", secretError("ref_expired")
	}
	return saved.Value, nil
}

// Consume checks the project and deletes the encrypted copy before releasing its one-use value.
func (s *Service) Consume(ctx context.Context, ref, projectID string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if s.closed {
		return "", secretError("read_failed")
	}
	value, e := s.read(ref, projectID)
	if e != nil {
		return "", e
	}
	if e = s.root.Remove(vaultPath(ref)); e != nil {
		return "", secretError("consume_failed")
	}
	return value, nil
}

// SavedRefs is for the originating request consumer. An empty field name represents a single-value card.
func (s *Service) SavedRefs(ctx context.Context, threadID, itemID string) (map[string]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, secretError("read_failed")
	}
	projection, item, e := s.load(ctx, threadID, itemID, "secret_request")
	if e != nil {
		return nil, e
	}
	if item["secretStatus"] != "saved" {
		return nil, secretError("ref_unavailable")
	}
	fields := []string{""}
	if list, ok := item["fields"]; ok {
		fields = nil
		for _, v := range arr(list) {
			fields = append(fields, text(obj(v)["name"]))
		}
	}
	refs := map[string]string{}
	for _, field := range fields {
		ref := s.ref(threadID, itemID, field)
		if _, e := s.read(ref, text(obj(projection["thread"])["projectId"])); e != nil {
			return nil, e
		}
		refs[field] = ref
	}
	return refs, nil
}

func (s *Service) settle(tx *store.Tx, p, item Object, status string, feedback bool) error {
	at := s.now().Format(time.RFC3339Nano)
	item["updatedAt"] = at
	item["completedAt"] = at
	item["status"] = "cancelled"
	if feedback {
		item["feedbackStatus"] = status
		if status == "sent" {
			item["status"] = "completed"
		}
		delete(item, "conversationTrace")
	} else {
		item["secretStatus"] = status
		if status == "saved" {
			item["status"] = "completed"
		}
	}
	for i, v := range arr(p["turnItems"]) {
		if text(obj(v)["id"]) == text(item["id"]) {
			arr(p["turnItems"])[i] = item
		}
	}
	for _, value := range arr(p["visibleTurnItems"]) {
		row := obj(value)
		if text(row["sourceItemId"]) == text(item["id"]) && text(row["sourceThreadId"]) == text(item["threadId"]) {
			row["item"] = item
		}
	}
	threadID := text(item["threadId"])
	if !feedback && status == "saved" && obj(p["thread"])["snoozedUntil"] != nil {
		thread := obj(p["thread"])
		thread["snoozedUntil"] = nil
		thread["snoozedAt"] = nil
		thread["updatedAt"] = at
		if _, e := tx.Emit(threadID, "domain", Object{"id": rand.Text(), "threadId": threadID, "occurredAt": at, "type": "thread.unsnoozed", "payload": thread}); e != nil {
			return e
		}
	}
	if _, e := tx.Emit(threadID, "domain", Object{"id": rand.Text(), "threadId": threadID, "occurredAt": at, "type": "turn-item.updated", "payload": item}); e != nil {
		return e
	}
	p["updatedAt"] = at
	return tx.Put("thread", threadID, p)
}
func (s *Service) feedbackMode() string {
	mode := text(obj(s.config.Settings()["agentFeedback"])["mode"])
	if mode == "auto" || mode == "on-request" {
		return mode
	}
	return "off"
}
