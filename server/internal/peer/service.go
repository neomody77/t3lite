// Package peer implements linked-environment management and read-only thread relays.
package peer

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"t3lite.local/server/internal/auth"
	"t3lite.local/server/internal/orchestration"
	"t3lite.local/server/internal/store"
)

type Object = map[string]any

const linkedOff = "Linked environments is off on this machine. Turn it on in Settings → Labs."
const redirectURI = "http://127.0.0.1/t3code-peer-link"
const expiryHeader = "T3-Link-Expires-At"

var Methods = []string{"peerLinks.list", "peerLinks.names", "peerLinks.link", "peerLinks.unlink", "peerLinks.subscribeThread", "peerLinks.threadHistoryPage", "peerLinks.threadItem", "peerLinks.pairClient", "peerLinks.pairLink", "peerLinks.answerRequest"}

type Config struct {
	BaseDir, EnvironmentID, Label string
	Engine                        *orchestration.Engine
	Auth                          *auth.Service
	Settings                      func() Object
	SubscribeSettings             func() (<-chan struct{}, func())
	Notify                        func(context.Context, string, Object) error
	HTTPClient                    *http.Client
	IsOwnLoopback                 func(string) bool
	ProbeTimeout                  time.Duration
	SilentStreamTimeout           time.Duration
}
type Service struct {
	cfg           Config
	db            *store.Store
	client        *http.Client
	secretDir     string
	cursorKey     []byte
	mu            sync.Mutex
	closed        bool
	streams       map[string]map[uint64]context.CancelFunc
	next          uint64
	answerMu      sync.Mutex
	answers       map[string]*sync.Mutex
	activeAnswers map[string]bool
}
type Error struct {
	Tag        string  `json:"_tag"`
	Reason     string  `json:"reason"`
	Message    string  `json:"message"`
	AnsweredAs string  `json:"answeredAs,omitempty"`
	Label      *string `json:"label,omitempty"`
}

func (e *Error) Error() string { return e.Message }
func (e *Error) Wire() Object {
	v := Object{"_tag": e.Tag, "reason": e.Reason}
	if e.Tag != "PeerLinkRequestError" {
		v["message"] = e.Message
	}
	if e.AnsweredAs != "" {
		v["answeredAs"] = e.AnsweredAs
	}
	if e.Tag == "PeerLinkThreadReadError" {
		v["label"] = e.Label
	}
	return v
}
func failure(reason, message string) *Error {
	return &Error{Tag: "PeerLinkError", Reason: reason, Message: message}
}
func readFailure(reason, label, message string) *Error {
	e := &Error{Tag: "PeerLinkThreadReadError", Reason: reason, Message: message}
	if label != "" {
		e.Label = &label
	}
	return e
}
func requestFailure(reason string) *Error {
	return &Error{Tag: "PeerLinkRequestError", Reason: reason, Message: map[string]string{"load_failed": "Could not load the link request.", "not_found": "This link request no longer exists.", "already_answered": "This link request was already answered.", "record_failed": "Could not update the link request."}[reason]}
}
func storageError() error {
	return failure("storage", "Linked environments could not be read or saved here. The server log has details.")
}

type Link struct {
	EnvironmentID string     `json:"environmentId"`
	Label         string     `json:"label"`
	URLs          []string   `json:"urls"`
	Access        string     `json:"access"`
	LinkedAt      time.Time  `json:"linkedAt"`
	ExpiresAt     time.Time  `json:"expiresAt"`
	LastReachedAt *time.Time `json:"lastReachedAt"`
	LastError     *string    `json:"lastError"`
}
type CreateInput struct {
	URL                   string   `json:"url"`
	AlternateURLs         []string `json:"alternateUrls,omitempty"`
	PairingCode           string   `json:"pairingCode"`
	Access                string   `json:"access"`
	ExpectedEnvironmentID string   `json:"expectedEnvironmentId,omitempty"`
	ExpectedLabel         string   `json:"expectedLabel,omitempty"`
}
type storedLink struct {
	Link
	SecretName string `json:"secretName"`
	Fenced     bool   `json:"fenced"`
	Secure     bool   `json:"secure"`
}
type descriptor struct {
	EnvironmentID string          `json:"environmentId"`
	Label         string          `json:"label"`
	Protocol      int             `json:"orchestrationProtocolVersion"`
	ServerVersion string          `json:"serverVersion"`
	Platform      Object          `json:"platform"`
	Capabilities  map[string]bool `json:"capabilities"`
}
type resolved struct {
	link          storedLink
	origin, token string
	peer          descriptor
}

func New(cfg Config) (*Service, error) {
	if cfg.BaseDir == "" || cfg.EnvironmentID == "" || cfg.Engine == nil || cfg.Engine.Store == nil || cfg.Auth == nil {
		return nil, errors.New("peer requires BaseDir, EnvironmentID, Engine and Auth")
	}
	base, err := filepath.Abs(cfg.BaseDir)
	if err != nil {
		return nil, err
	}
	cfg.BaseDir = base
	if cfg.Settings == nil {
		cfg.Settings = func() Object { return Object{} }
	}
	if cfg.Label == "" {
		cfg.Label = "T3Lite"
	}
	if cfg.IsOwnLoopback == nil {
		cfg.IsOwnLoopback = isLoopback
	}
	if cfg.ProbeTimeout <= 0 {
		cfg.ProbeTimeout = 10 * time.Second
	}
	if cfg.SilentStreamTimeout <= 0 {
		cfg.SilentStreamTimeout = 75 * time.Second
	}
	client := http.Client{}
	if cfg.HTTPClient != nil {
		client = *cfg.HTTPClient
	}
	client.Timeout = 0
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	s := &Service{cfg: cfg, db: cfg.Engine.Store, client: &client, secretDir: filepath.Join(base, "userdata", "secrets"), streams: map[string]map[uint64]context.CancelFunc{}, answers: map[string]*sync.Mutex{}}
	if err = os.MkdirAll(s.secretDir, 0700); err != nil {
		return nil, err
	}
	if err = os.Chmod(s.secretDir, 0700); err != nil {
		return nil, err
	}
	s.cursorKey, err = s.loadKey("peer-history-signing-key.bin")
	if err != nil {
		return nil, err
	}
	if _, err = s.ImportLegacy(context.Background()); err != nil {
		return nil, err
	}
	return s, nil
}
func (s *Service) Close() error {
	s.mu.Lock()
	s.closed = true
	callbacks := []context.CancelFunc{}
	for _, streams := range s.streams {
		for _, cancel := range streams {
			callbacks = append(callbacks, cancel)
		}
	}
	s.streams = map[string]map[uint64]context.CancelFunc{}
	s.mu.Unlock()
	for _, cancel := range callbacks {
		cancel()
	}
	return nil
}
func (s *Service) enabled() bool { return s.cfg.Settings()["linkedEnvironmentsEnabled"] == true }
func text(v any) string          { return orchestration.Text(v) }
func obj(v any) Object           { return orchestration.Obj(v) }
func arr(v any) []any            { return orchestration.Arr(v) }
func number(v any) int64 {
	switch x := v.(type) {
	case int:
		return int64(x)
	case int64:
		return x
	case float64:
		return int64(x)
	}
	return 0
}
func clone(v Object) Object {
	raw, _ := json.Marshal(v)
	var copy Object
	_ = json.Unmarshal(raw, &copy)
	return copy
}
func jsonValue(v any) []byte { raw, _ := json.Marshal(v); return raw }
func fromObject(v Object, out any) error {
	if json.Unmarshal(jsonValue(v), out) != nil {
		return failure("pairing_rejected", "The link request is not valid.")
	}
	return nil
}
func scopes(access string) ([]string, error) {
	switch access {
	case "read-only":
		return []string{"orchestration:read"}, nil
	case "approval-required", "auto-accept-edits", "auto":
		return []string{"orchestration:read", "orchestration:operate"}, nil
	case "full-access":
		return []string{"orchestration:read", "orchestration:operate", "settings:write", "source-control:write"}, nil
	}
	return nil, failure("pairing_rejected", "The requested link access is not valid.")
}
func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}
func (s *Service) guard(ctx context.Context, method string, p Object) error {
	session := auth.CurrentSession(ctx)
	required := []string{"access:write"}
	switch method {
	case "peerLinks.list":
		required = []string{"access:read"}
	case "peerLinks.names", "peerLinks.subscribeThread", "peerLinks.threadHistoryPage", "peerLinks.threadItem":
		required = []string{"orchestration:read"}
	case "peerLinks.pairLink":
		grant, err := scopes(text(p["access"]))
		if err != nil {
			return err
		}
		required = append(required, grant...)
	}
	return s.cfg.Auth.CheckSession(session, required...)
}
func (s *Service) Dispatch(ctx context.Context, method string, p Object) (any, error) {
	if !contains(Methods, method) || method == "peerLinks.subscribeThread" {
		return nil, fmt.Errorf("unknown peer RPC %s", method)
	}
	if err := s.guard(ctx, method, p); err != nil {
		return nil, err
	}
	switch method {
	case "peerLinks.list":
		links, err := s.List(ctx)
		return Object{"links": links}, err
	case "peerLinks.names":
		links, err := s.Names(ctx)
		return Object{"links": links}, err
	case "peerLinks.link":
		var in CreateInput
		if err := fromObject(p, &in); err != nil {
			return nil, err
		}
		return s.Link(ctx, in)
	case "peerLinks.unlink":
		return s.Unlink(ctx, text(p["environmentId"]))
	case "peerLinks.threadHistoryPage":
		return s.remoteRead(ctx, p, "history", Object{"cursor": p["cursor"]})
	case "peerLinks.threadItem":
		return s.remoteRead(ctx, p, "item", Object{"item": p["itemId"]})
	case "peerLinks.pairClient", "peerLinks.pairLink":
		return s.requestPairing(ctx, p, method == "peerLinks.pairLink")
	case "peerLinks.answerRequest":
		return nil, s.answerRequest(ctx, p)
	}
	return nil, errors.New("unreachable peer RPC")
}
func (s *Service) Subscribe(ctx context.Context, method string, p Object, send func(Object) error) error {
	if method != "peerLinks.subscribeThread" {
		return fmt.Errorf("unknown peer stream %s", method)
	}
	if err := s.guard(ctx, method, p); err != nil {
		return err
	}
	return s.relay(ctx, p, send)
}
func (s *Service) loadKey(name string) ([]byte, error) {
	p := filepath.Join(s.secretDir, name)
	key, err := os.ReadFile(p)
	if err == nil {
		if len(key) == 0 {
			return nil, errors.New("empty peer signing key")
		}
		return key, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	key = make([]byte, 32)
	if _, err = rand.Read(key); err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(s.secretDir, ".peer-key-*")
	if err != nil {
		return nil, err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(key)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return nil, err
	}
	if closeErr != nil {
		return nil, closeErr
	}
	if err = os.Link(tmp, p); errors.Is(err, os.ErrExist) {
		return os.ReadFile(p)
	}
	return key, err
}
func (s *Service) writeSecret(token string) (string, error) {
	name := "peer-link-" + hex.EncodeToString(randomBytes(16))
	f, err := os.OpenFile(filepath.Join(s.secretDir, name+".bin"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", err
	}
	_, err = f.WriteString(token)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		os.Remove(f.Name())
		return "", storageError()
	}
	return name, nil
}
func (s *Service) secretPath(name string) (string, error) {
	if !strings.HasPrefix(name, "peer-link-") || len(name) != 42 {
		return "", storageError()
	}
	if _, err := hex.DecodeString(strings.TrimPrefix(name, "peer-link-")); err != nil {
		return "", storageError()
	}
	return filepath.Join(s.secretDir, name+".bin"), nil
}
func randomBytes(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return b
}
func (s *Service) get(ctx context.Context, id string) (storedLink, error) {
	var result storedLink
	err := s.db.View(ctx, func(tx *store.Tx) error {
		record, err := tx.Get("peer-link", id)
		if err != nil {
			return err
		}
		return json.Unmarshal(jsonValue(record), &result)
	})
	if errors.Is(err, store.ErrNotFound) {
		return result, failure("unknown_link", "This environment is no longer linked to that one.")
	}
	if err != nil {
		return result, storageError()
	}
	if !result.Fenced {
		result.ExpiresAt = result.LinkedAt
	}
	return result, nil
}
func (s *Service) all(ctx context.Context) ([]storedLink, error) {
	out := []storedLink{}
	err := s.db.View(ctx, func(tx *store.Tx) error {
		rows, err := tx.List("peer-link")
		if err != nil {
			return err
		}
		for _, row := range rows {
			var v storedLink
			if err = json.Unmarshal(jsonValue(row), &v); err != nil {
				return err
			}
			if !v.Fenced {
				v.ExpiresAt = v.LinkedAt
			}
			out = append(out, v)
		}
		return nil
	})
	if err != nil {
		return nil, storageError()
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Label == out[j].Label {
			return out[i].EnvironmentID < out[j].EnvironmentID
		}
		return out[i].Label < out[j].Label
	})
	return out, nil
}
func (s *Service) update(ctx context.Context, id string, change func(*storedLink)) error {
	_, err := s.db.Update(ctx, "", nil, func(tx *store.Tx) (any, error) {
		row, err := tx.Get("peer-link", id)
		if err != nil {
			return nil, err
		}
		var v storedLink
		if err = json.Unmarshal(jsonValue(row), &v); err != nil {
			return nil, err
		}
		change(&v)
		return nil, tx.Put("peer-link", id, v)
	})
	return err
}
func (s *Service) recordOutcome(ctx context.Context, id string, err error) {
	_ = s.update(ctx, id, func(v *storedLink) {
		if err == nil {
			now := time.Now().UTC()
			v.LastReachedAt = &now
			v.LastError = nil
		} else {
			message := err.Error()
			v.LastError = &message
		}
	})
}
func (s *Service) recordExpiry(ctx context.Context, id, value string) {
	expiry, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return
	}
	_ = s.update(ctx, id, func(v *storedLink) {
		if expiry.After(v.ExpiresAt) {
			v.ExpiresAt = expiry
		}
	})
}
func (s *Service) Names(ctx context.Context) ([]Object, error) {
	rows, err := s.all(ctx)
	if err != nil {
		return nil, err
	}
	out := []Object{}
	for _, v := range rows {
		if v.ExpiresAt.After(time.Now()) {
			out = append(out, Object{"environmentId": v.EnvironmentID, "label": v.Label})
		}
	}
	return out, nil
}
func (s *Service) track(id string, cancel context.CancelFunc) func() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		cancel()
		return func() {}
	}
	s.next++
	key := s.next
	if s.streams[id] == nil {
		s.streams[id] = map[uint64]context.CancelFunc{}
	}
	s.streams[id][key] = cancel
	s.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			s.mu.Lock()
			delete(s.streams[id], key)
			if len(s.streams[id]) == 0 {
				delete(s.streams, id)
			}
			s.mu.Unlock()
		})
	}
}
func (s *Service) endStreams(id string) {
	s.mu.Lock()
	callbacks := []context.CancelFunc{}
	for _, cancel := range s.streams[id] {
		callbacks = append(callbacks, cancel)
	}
	s.mu.Unlock()
	for _, cancel := range callbacks {
		cancel()
	}
}
func (s *Service) signCursor(thread, session string, before int64) string {
	p := base64.RawURLEncoding.EncodeToString(jsonValue(Object{"thread": thread, "session": session, "before": before, "expires": time.Now().Add(time.Hour).Unix()}))
	mac := hmac.New(sha256.New, s.cursorKey)
	mac.Write([]byte(p))
	return p + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}
