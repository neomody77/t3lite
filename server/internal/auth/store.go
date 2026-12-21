package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

type Service struct {
	cfg             Config
	db              *sql.DB
	ownsDB          bool
	key             []byte
	secretsDir      string
	cookieName      string
	policy          string
	stateMu         sync.Mutex
	connections     map[string]map[uint64]*trackedConnection
	subscribers     map[uint64]chan struct{}
	nextLifecycleID uint64
	lifecycleClosed bool
}

type claims struct {
	Version   int      `json:"v"`
	Kind      string   `json:"kind"`
	SessionID string   `json:"sid"`
	Subject   string   `json:"sub,omitempty"`
	Scopes    []string `json:"scopes,omitempty"`
	Method    string   `json:"method,omitempty"`
	JKT       string   `json:"jkt,omitempty"`
	RTC       string   `json:"rtc,omitempty"`
	PeerLink  int      `json:"plk,omitempty"`
	Renewable int      `json:"rnw,omitempty"`
	Audience  string   `json:"aud,omitempty"`
	Nonce     string   `json:"nonce,omitempty"`
	IssuedAt  int64    `json:"iat"`
	ExpiresAt int64    `json:"exp"`
}

func New(cfg Config) (*Service, error) {
	if cfg.BaseDir == "" {
		return nil, errors.New("auth BaseDir is required")
	}
	base, err := filepath.Abs(cfg.BaseDir)
	if err != nil {
		return nil, err
	}
	cfg.BaseDir = base
	state := filepath.Join(base, "userdata")
	if err = os.MkdirAll(filepath.Join(state, "secrets"), 0700); err != nil {
		return nil, err
	}
	if err = os.Chmod(filepath.Join(state, "secrets"), 0700); err != nil {
		return nil, err
	}
	if cfg.EnvironmentID == "" {
		b, e := os.ReadFile(filepath.Join(state, "environment-id"))
		if e != nil {
			return nil, fmt.Errorf("auth environment identity: %w", e)
		}
		cfg.EnvironmentID = strings.TrimSpace(string(b))
	}
	if cfg.EnvironmentID == "" {
		return nil, errors.New("auth EnvironmentID is required")
	}
	if cfg.BaseURL != "" {
		cfg.BaseURL, err = CanonicalOrigin(cfg.BaseURL)
		if err != nil {
			return nil, errors.New("auth BaseURL must be a pure HTTP(S) origin")
		}
	}
	if cfg.DirectHTTPOrigin != "" {
		cfg.DirectHTTPOrigin, err = CanonicalOrigin(cfg.DirectHTTPOrigin)
		if err != nil || !strings.HasPrefix(cfg.DirectHTTPOrigin, "http://") {
			return nil, errors.New("auth DirectHTTPOrigin must be a pure HTTP origin")
		}
		direct, _ := url.Parse(cfg.DirectHTTPOrigin)
		if direct.Port() == "0" {
			return nil, errors.New("auth DirectHTTPOrigin must use a bound port")
		}
	}
	s := &Service{cfg: cfg, db: cfg.DB, secretsDir: filepath.Join(state, "secrets"), policy: "loopback-browser"}
	if cfg.Host != "" && !isLoopback(cfg.Host) {
		s.policy = "remote-reachable"
	}
	cookieID := state
	if s.policy == "remote-reachable" {
		cookieID = cfg.EnvironmentID
	}
	hash := sha256.Sum256([]byte(cookieID))
	if s.policy == "remote-reachable" {
		s.cookieName = fmt.Sprintf("t3_session_%x", hash[:6])
	} else {
		port := cfg.Port
		if port == 0 {
			if u, e := url.Parse(cfg.BaseURL); e == nil {
				port, _ = strconv.Atoi(u.Port())
			}
		}
		s.cookieName = fmt.Sprintf("t3_session_%d_%x", port, hash[:6])
	}
	if cfg.CookieName != "" {
		s.cookieName = cfg.CookieName
	}
	s.key, err = loadOrCreateKey(filepath.Join(s.secretsDir, "server-signing-key.bin"))
	if err != nil {
		return nil, err
	}
	if s.db == nil {
		dbURL := url.URL{Scheme: "file", Path: filepath.Join(state, "statev2.sqlite")}
		dbURL.RawQuery = url.Values{"_txlock": {"immediate"}, "_pragma": {"busy_timeout(5000)"}}.Encode()
		s.db, err = sql.Open("sqlite", dbURL.String())
		if err != nil {
			return nil, err
		}
		s.ownsDB = true
		s.db.SetMaxOpenConns(1)
	}
	if err = s.initSchema(); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}
func (s *Service) Close() error {
	s.closeLifecycle()
	if s.ownsDB {
		return s.db.Close()
	}
	return nil
}
func isLoopback(host string) bool {
	host = strings.Trim(host, "[]")
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
func loadOrCreateKey(path string) ([]byte, error) {
	key, err := os.ReadFile(path)
	if err == nil {
		if len(key) == 0 {
			return nil, errors.New("empty server signing key")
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
	if err = publishFile(path, key); err != nil {
		if errors.Is(err, os.ErrExist) {
			return os.ReadFile(path)
		}
		return nil, err
	}
	return key, nil
}
func publishFile(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".auth-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Link(tmp, path)
}
func (s *Service) initSchema() error {
	_, err := s.db.Exec(`PRAGMA busy_timeout=5000;
 CREATE TABLE IF NOT EXISTS auth_sessions (session_id TEXT PRIMARY KEY,subject TEXT NOT NULL,scopes TEXT NOT NULL,method TEXT NOT NULL,client_label TEXT,client_ip_address TEXT,client_user_agent TEXT,client_device_type TEXT NOT NULL DEFAULT 'unknown',client_os TEXT,client_browser TEXT,issued_at TEXT NOT NULL,expires_at TEXT NOT NULL,last_connected_at TEXT,revoked_at TEXT,proof_key_thumbprint TEXT);
 CREATE TABLE IF NOT EXISTS auth_pairing_links (id TEXT PRIMARY KEY,credential TEXT NOT NULL UNIQUE,method TEXT NOT NULL,scopes TEXT NOT NULL,subject TEXT NOT NULL,label TEXT,created_at TEXT NOT NULL,expires_at TEXT NOT NULL,consumed_at TEXT,revoked_at TEXT,proof_key_thumbprint TEXT,requires_connect_approval INTEGER NOT NULL DEFAULT 0,requested_client_json TEXT);
 CREATE TABLE IF NOT EXISTS auth_connect_devices (proof_key_thumbprint TEXT PRIMARY KEY,client_json TEXT,approved_at TEXT NOT NULL);`)
	if err != nil {
		return err
	}
	for _, col := range []struct{ table, name, decl string }{{"auth_sessions", "proof_key_thumbprint", "TEXT"}, {"auth_pairing_links", "proof_key_thumbprint", "TEXT"}, {"auth_pairing_links", "requires_connect_approval", "INTEGER NOT NULL DEFAULT 0"}, {"auth_pairing_links", "requested_client_json", "TEXT"}} {
		rows, e := s.db.Query("PRAGMA table_info(" + col.table + ")")
		if e != nil {
			return e
		}
		found := false
		for rows.Next() {
			var cid, notnull, pk int
			var name, typ string
			var def any
			if e = rows.Scan(&cid, &name, &typ, &notnull, &def, &pk); e != nil {
				rows.Close()
				return e
			}
			found = found || name == col.name
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			return e
		}
		if !found {
			if _, e = s.db.Exec("ALTER TABLE " + col.table + " ADD COLUMN " + col.name + " " + col.decl); e != nil {
				return e
			}
		}
	}
	return nil
}
func timestamp(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }
func uuid() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	b[6] = (b[6] & 15) | 64
	b[8] = (b[8] & 63) | 128
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
func jsonString(v any) string { b, _ := json.Marshal(v); return string(b) }
func (s *Service) sign(c claims) string {
	b, _ := json.Marshal(c)
	payload := base64.RawURLEncoding.EncodeToString(b)
	mac := hmac.New(sha256.New, s.key)
	mac.Write([]byte(payload))
	return payload + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}
func (s *Service) decode(token, kind string) (*claims, error) {
	if len(token) > 32768 {
		return nil, invalid(false)
	}
	parts := strings.Split(token, ".")
	if len(parts) != 2 {
		return nil, invalid(false)
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, invalid(false)
	}
	mac := hmac.New(sha256.New, s.key)
	mac.Write([]byte(parts[0]))
	if !hmac.Equal(signature, mac.Sum(nil)) {
		return nil, invalid(false)
	}
	body, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, invalid(false)
	}
	var c claims
	if json.Unmarshal(body, &c) != nil || (c.Version != 1 && c.Version != 2) || c.Kind != kind || c.SessionID == "" || c.ExpiresAt <= c.IssuedAt {
		return nil, invalid(false)
	}
	return &c, nil
}

const sessionColumns = `session_id,subject,scopes,method,COALESCE(client_label,''),COALESCE(client_ip_address,''),COALESCE(client_user_agent,''),client_device_type,COALESCE(client_os,''),COALESCE(client_browser,''),issued_at,expires_at,last_connected_at,revoked_at,COALESCE(proof_key_thumbprint,'')`

type scanner interface{ Scan(...any) error }

func scanSession(row scanner) (*Session, error) {
	v := &Session{}
	var scopes, issued, expires string
	var connected, revoked sql.NullString
	if err := row.Scan(&v.SessionID, &v.Subject, &scopes, &v.Method, &v.Client.Label, &v.Client.IPAddress, &v.Client.UserAgent, &v.Client.DeviceType, &v.Client.OS, &v.Client.Browser, &issued, &expires, &connected, &revoked, &v.ProofKeyThumbprint); err != nil {
		return nil, err
	}
	if revoked.Valid {
		return nil, invalid(false)
	}
	if err := json.Unmarshal([]byte(scopes), &v.Scopes); err != nil {
		return nil, err
	}
	var err error
	if v.IssuedAt, err = time.Parse(time.RFC3339Nano, issued); err != nil {
		return nil, err
	}
	if v.ExpiresAt, err = time.Parse(time.RFC3339Nano, expires); err != nil {
		return nil, err
	}
	if connected.Valid {
		t, e := time.Parse(time.RFC3339Nano, connected.String)
		if e != nil {
			return nil, e
		}
		v.LastConnectedAt = &t
	}
	return v, nil
}
func (s *Service) lookupSession(id string) (*Session, error) {
	v, err := scanSession(s.db.QueryRow("SELECT "+sessionColumns+" FROM auth_sessions WHERE session_id=?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, invalid(false)
	}
	if err != nil {
		return nil, err
	}
	if !v.ExpiresAt.After(time.Now()) {
		return nil, invalid(false)
	}
	return v, nil
}
func (s *Service) verifySession(token string, allowExpiredToken bool) (*Session, *claims, error) {
	c, err := s.decode(token, "session")
	if err != nil {
		return nil, nil, err
	}
	if !allowExpiredToken && c.ExpiresAt <= time.Now().UnixMilli() {
		return nil, nil, invalid(false)
	}
	v, err := s.lookupSession(c.SessionID)
	if err != nil {
		return nil, nil, err
	}
	if v.Subject != c.Subject || v.Method != c.Method || v.ProofKeyThumbprint != c.JKT {
		return nil, nil, invalid(false)
	}
	if (v.Method == "dpop-access-token") != (c.JKT != "") {
		return nil, nil, invalid(false)
	}
	for _, scope := range c.Scopes {
		if !contains(v.Scopes, scope) {
			return nil, nil, invalid(false)
		}
	}
	v.Scopes = append([]string{}, c.Scopes...)
	v.ExpiresAt = time.UnixMilli(c.ExpiresAt).UTC()
	v.RuntimeModeCeiling = c.RTC
	v.PeerLink = c.PeerLink == 1
	return v, c, nil
}
func (s *Service) Issue(in IssueInput) (*IssuedSession, error) {
	scopes := in.Scopes
	if scopes == nil {
		scopes = StandardScopes()
	}
	if err := validateScopes(scopes); err != nil {
		return nil, err
	}
	ttl := in.TTL
	if ttl == 0 {
		ttl = 30 * 24 * time.Hour
	}
	if ttl <= 0 {
		return nil, invalidRequest("invalid_command")
	}
	subject := in.Subject
	if subject == "" {
		subject = "cli"
	}
	if subject == "mcp-client" || strings.HasPrefix(subject, "mcp-approval:") {
		return nil, invalidRequest("invalid_command")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	v, _, token, err := s.issueTx(tx, subject, scopes, "bearer-access-token", Client{Label: in.Label, DeviceType: "bot"}, "", ttl, false)
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	s.notifyChanges()
	return &IssuedSession{SessionID: v.SessionID, Token: token, Method: v.Method, Scopes: append([]string{}, v.Scopes...), Subject: v.Subject, Client: v.Client, ExpiresAt: v.ExpiresAt}, nil
}
func (s *Service) issueTx(tx *sql.Tx, subject string, scopes []string, method string, client Client, jkt string, ttl time.Duration, renewable bool) (*Session, *claims, string, error) {
	now := time.Now().UTC().Truncate(time.Millisecond)
	v := &Session{SessionID: uuid(), Subject: subject, Scopes: scopes, Method: method, Client: client, IssuedAt: now, ExpiresAt: now.Add(ttl), ProofKeyThumbprint: jkt}
	c := &claims{Version: 1, Kind: "session", SessionID: v.SessionID, Subject: subject, Scopes: scopes, Method: method, JKT: jkt, IssuedAt: now.UnixMilli(), ExpiresAt: v.ExpiresAt.UnixMilli()}
	if renewable {
		c.Renewable = 1
		v.ExpiresAt = now.Add(30 * 24 * time.Hour)
	}
	_, err := tx.Exec(`INSERT INTO auth_sessions(session_id,subject,scopes,method,client_label,client_ip_address,client_user_agent,client_device_type,client_os,client_browser,issued_at,expires_at,proof_key_thumbprint) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`, v.SessionID, subject, jsonString(scopes), method, nullString(client.Label), nullString(client.IPAddress), nullString(client.UserAgent), client.DeviceType, nullString(client.OS), nullString(client.Browser), timestamp(now), timestamp(v.ExpiresAt), nullString(jkt))
	if err != nil {
		return nil, nil, "", err
	}
	return v, c, s.sign(*c), nil
}
func nullString(s string) any {
	if s == "" {
		return nil
	}
	return s
}
func (s *Service) Revoke(id string) (bool, error) {
	r, e := s.db.Exec(`UPDATE auth_sessions SET revoked_at=? WHERE session_id=? AND revoked_at IS NULL`, timestamp(time.Now()), id)
	if e != nil {
		return false, e
	}
	n, e := r.RowsAffected()
	if e == nil && n > 0 {
		s.closeConnections([]string{id})
		s.notifyChanges()
	}
	return n > 0, e
}
func (s *Service) RevokeOthers(currentID string) (int64, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	now := timestamp(time.Now())
	rows, err := tx.Query(`UPDATE auth_sessions SET revoked_at=? WHERE session_id<>? AND revoked_at IS NULL AND expires_at>? RETURNING session_id`, now, currentID, now)
	if err != nil {
		return 0, err
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return 0, err
	}
	if _, err = tx.Exec(`UPDATE auth_pairing_links SET revoked_at=? WHERE revoked_at IS NULL AND consumed_at IS NULL AND (proof_key_thumbprint IS NULL OR proof_key_thumbprint<>COALESCE((SELECT proof_key_thumbprint FROM auth_sessions WHERE session_id=?),''))`, now, currentID); err != nil {
		return 0, err
	}
	if _, err = tx.Exec(`DELETE FROM auth_connect_devices WHERE proof_key_thumbprint<>COALESCE((SELECT proof_key_thumbprint FROM auth_sessions WHERE session_id=?),'')`, currentID); err != nil {
		return 0, err
	}
	if err = tx.Commit(); err != nil {
		return 0, err
	}
	s.closeConnections(ids)
	s.notifyChanges()
	return int64(len(ids)), nil
}
func (s *Service) List() ([]Session, error) {
	rows, err := s.db.Query("SELECT "+sessionColumns+" FROM auth_sessions WHERE revoked_at IS NULL AND expires_at>? ORDER BY issued_at DESC", timestamp(time.Now()))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Session{}
	for rows.Next() {
		v, e := scanSession(rows)
		if e != nil {
			return nil, e
		}
		v.Connected = s.connected(v.SessionID)
		out = append(out, *v)
	}
	return out, rows.Err()
}
func (s *Service) CreatePairing(in PairingInput) (*PairingCredential, error) {
	scopes := in.Scopes
	if scopes == nil {
		scopes = StandardScopes()
	}
	subject := in.Subject
	if subject == "" {
		subject = "one-time-token"
	}
	if in.RequiresConnectApproval && in.ProofKeyThumbprint == "" {
		return nil, invalidRequest("invalid_command")
	}
	prefix := ""
	if in.Access != "" {
		var err error
		scopes, err = accessScopes(in.Access)
		if err != nil {
			return nil, err
		}
		subject = "mcp-approval:" + in.Access
		prefix = map[string]string{"read-only": "READ-", "approval-required": "SUPERVISED-", "auto-accept-edits": "EDITS-", "auto": "AUTO-", "full-access": "FULL-"}[in.Access]
	}
	if in.Purpose != "" {
		if in.Purpose != "peer-link" || in.Access == "" {
			return nil, invalidRequest("invalid_command")
		}
		subject = "mcp-approval:peer-link:" + in.Access
		prefix = ""
	}
	if err := validateScopes(scopes); err != nil {
		return nil, err
	}
	ttl := in.TTL
	if ttl == 0 {
		ttl = 5 * time.Minute
	}
	if ttl <= 0 {
		return nil, invalidRequest("invalid_command")
	}
	const alphabet = "23456789ABCDEFGHJKLMNPQRSTUVWXYZ"
	code := make([]byte, 12)
	for i := range code {
		for {
			var b [1]byte
			if _, e := rand.Read(b[:]); e != nil {
				return nil, e
			}
			if int(b[0]) < 256-256%len(alphabet) {
				code[i] = alphabet[int(b[0])%len(alphabet)]
				break
			}
		}
	}
	now := time.Now().UTC()
	v := &PairingCredential{ID: uuid(), Credential: prefix + string(code), Label: in.Label, ExpiresAt: now.Add(ttl), Access: in.Access, Purpose: in.Purpose}
	_, err := s.db.Exec(`INSERT INTO auth_pairing_links(id,credential,method,scopes,subject,label,created_at,expires_at,proof_key_thumbprint,requires_connect_approval) VALUES(?,?,'one-time-token',?,?,?,?,?,?,?)`, v.ID, v.Credential, jsonString(scopes), subject, nullString(in.Label), timestamp(now), timestamp(v.ExpiresAt), nullString(in.ProofKeyThumbprint), in.RequiresConnectApproval)
	if err == nil {
		s.notifyChanges()
	}
	return v, err
}
func (s *Service) RevokePairing(id string) (bool, error) {
	r, e := s.db.Exec(`UPDATE auth_pairing_links SET revoked_at=? WHERE id=? AND revoked_at IS NULL AND consumed_at IS NULL`, timestamp(time.Now()), id)
	if e != nil {
		return false, e
	}
	n, e := r.RowsAffected()
	if e == nil && n > 0 {
		s.notifyChanges()
	}
	return n > 0, e
}
func (s *Service) ListPairings() ([]PairingLink, error) {
	rows, err := s.db.Query(`SELECT id,subject,scopes,COALESCE(label,''),created_at,expires_at,COALESCE(proof_key_thumbprint,''),requires_connect_approval,requested_client_json FROM auth_pairing_links p WHERE revoked_at IS NULL AND consumed_at IS NULL AND expires_at>? AND subject NOT LIKE 'mcp-approval:%' AND (requires_connect_approval=0 OR NOT EXISTS(SELECT 1 FROM auth_connect_devices d WHERE d.proof_key_thumbprint=p.proof_key_thumbprint)) ORDER BY created_at DESC`, timestamp(time.Now()))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PairingLink{}
	for rows.Next() {
		var v PairingLink
		var scopes, created, expires, jkt string
		var approval int
		var client sql.NullString
		if err = rows.Scan(&v.ID, &v.Subject, &scopes, &v.Label, &created, &expires, &jkt, &approval, &client); err != nil {
			return nil, err
		}
		if approval != 0 && jkt != "" {
			v.ConnectDeviceRequest = &ConnectDeviceRequest{VerificationCode: verificationCode(jkt)}
			if client.Valid {
				if err = json.Unmarshal([]byte(client.String), &v.ConnectDeviceRequest.Client); err != nil {
					return nil, err
				}
			}
		}
		if err = json.Unmarshal([]byte(scopes), &v.Permissions); err != nil {
			return nil, err
		}
		v.Scopes = legacyScopes(v.Permissions)
		if v.CreatedAt, err = time.Parse(time.RFC3339Nano, created); err != nil {
			return nil, err
		}
		if v.ExpiresAt, err = time.Parse(time.RFC3339Nano, expires); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
