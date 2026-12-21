// Package assets implements resource-bound file capabilities and attachment storage.
package assets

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
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"

	"t3lite.local/server/internal/auth"
	"t3lite.local/server/internal/orchestration"
	"t3lite.local/server/internal/store"
)

type Object = map[string]any

type Config struct {
	BaseDir string
	Engine  *orchestration.Engine
	Auth    *auth.Service
	Now     func() time.Time
}
type Service struct {
	cfg   Config
	Auth  *auth.Service
	dir   string
	key   []byte
	mu    sync.Mutex
	relay *relayBudget
}
type Error struct{ Value Object }

func (e *Error) Error() string {
	if s, ok := e.Value["message"].(string); ok {
		return s
	}
	return text(e.Value["_tag"])
}
func (e *Error) MarshalJSON() ([]byte, error) { return json.Marshal(e.Value) }
func (e *Error) Wire() map[string]any         { return e.Value }
func assetError(tag string, r Object) error   { return &Error{Object{"_tag": tag, "resource": r}} }
func persistError(message string) error {
	return &Error{Object{"_tag": "PersistChatAttachmentsError", "message": message}}
}
func text(v any) string { s, _ := v.(string); return s }
func obj(v any) Object  { x, _ := v.(map[string]any); return x }
func arr(v any) []any   { x, _ := v.([]any); return x }
func number(v any) int64 {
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
func (s *Service) now() time.Time {
	if s.cfg.Now != nil {
		return s.cfg.Now()
	}
	return time.Now()
}

func New(cfg Config) (*Service, error) {
	if cfg.BaseDir == "" {
		return nil, errors.New("assets BaseDir is required")
	}
	dir := filepath.Join(cfg.BaseDir, "userdata", "attachments")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	canonicalDir, err := canonical(dir)
	if err != nil {
		return nil, err
	}
	dir = canonicalDir
	secrets := filepath.Join(cfg.BaseDir, "userdata", "secrets")
	if err := os.MkdirAll(secrets, 0700); err != nil {
		return nil, err
	}
	keyPath := filepath.Join(secrets, "go-asset-signing-key.bin")
	key, err := os.ReadFile(keyPath)
	if errors.Is(err, os.ErrNotExist) {
		key = make([]byte, 32)
		if _, err = rand.Read(key); err != nil {
			return nil, err
		}
		f, e := os.OpenFile(keyPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if errors.Is(e, os.ErrExist) {
			key, err = os.ReadFile(keyPath)
		} else if e != nil {
			return nil, e
		} else {
			_, err = f.Write(key)
			if closeErr := f.Close(); err == nil {
				err = closeErr
			}
		}
	}
	if err != nil {
		return nil, err
	}
	if len(key) != 32 {
		return nil, errors.New("invalid asset signing key")
	}
	return &Service{cfg: cfg, Auth: cfg.Auth, dir: dir, key: key, relay: newRelayBudget()}, nil
}
func HasMethod(method string) bool {
	switch method {
	case "assets.createUrl", "assets.persistChatAttachments", "attachments.createUploadUrl", "attachments.delete":
		return true
	}
	return false
}
func (s *Service) HasMethod(method string) bool { return HasMethod(method) }
func RequiredScopes(method string, in Object) []string {
	if method == "assets.createUrl" {
		r := obj(in["resource"])
		switch text(r["_tag"]) {
		case "workspace-file", "media-file", "draft-workspace-file":
			return []string{"filesystem:read"}
		case "native-app-icon":
			if text(obj(r["app"])["_tag"]) == "app-path" {
				return []string{"filesystem:read"}
			}
		}
		return []string{"orchestration:read"}
	}
	return []string{"orchestration:operate"}
}
func (s *Service) Dispatch(ctx context.Context, method string, in Object) (any, error) {
	if s.Auth == nil {
		return nil, auth.RequireScopes(nil, RequiredScopes(method, in)...)
	}
	if err := s.Auth.CheckSession(auth.CurrentSession(ctx), RequiredScopes(method, in)...); err != nil {
		return nil, err
	}
	switch method {
	case "assets.createUrl":
		return s.CreateURL(ctx, obj(in["resource"]))
	case "attachments.createUploadUrl":
		return s.CreateUploadURL(in)
	case "assets.persistChatAttachments":
		return s.PersistChatAttachments(ctx, in)
	case "attachments.delete":
		id := text(in["attachmentId"])
		if !pendingUploadID.MatchString(id) {
			return nil, nil
		}
		return nil, s.DeleteAttachment(id)
	}
	return nil, errors.New("unknown asset method")
}

type claims struct {
	Scope    string `json:"scope,omitempty"`
	Kind     string `json:"kind"`
	Path     string `json:"path,omitempty"`
	Name     string `json:"name"`
	MIME     string `json:"mimeType"`
	ID       string `json:"attachmentId,omitempty"`
	Type     string `json:"type,omitempty"`
	Size     int64  `json:"sizeBytes"`
	Expires  int64  `json:"expiresAt"`
	Device   uint64 `json:"device,omitempty"`
	Inode    uint64 `json:"inode,omitempty"`
	Download bool   `json:"download,omitempty"`
}

func (s *Service) sign(c claims) (string, error) {
	b, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	p := base64.RawURLEncoding.EncodeToString(b)
	m := hmac.New(sha256.New, s.key)
	m.Write([]byte(p))
	return p + "." + base64.RawURLEncoding.EncodeToString(m.Sum(nil)), nil
}
func (s *Service) verify(token, kind string) (claims, error) {
	var c claims
	p := strings.Split(token, ".")
	if len(p) != 2 || len(token) > 12000 {
		return c, os.ErrNotExist
	}
	sig, e := base64.RawURLEncoding.DecodeString(p[1])
	if e != nil {
		return c, os.ErrNotExist
	}
	m := hmac.New(sha256.New, s.key)
	m.Write([]byte(p[0]))
	if !hmac.Equal(sig, m.Sum(nil)) {
		return c, os.ErrNotExist
	}
	b, e := base64.RawURLEncoding.DecodeString(p[0])
	if e != nil || json.Unmarshal(b, &c) != nil || c.Kind != kind || c.Expires <= s.now().UnixMilli() {
		return c, os.ErrNotExist
	}
	return c, nil
}
func identity(info os.FileInfo) (uint64, uint64) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0
	}
	return uint64(st.Dev), uint64(st.Ino)
}
func canonical(path string) (string, error) {
	p, e := filepath.Abs(path)
	if e != nil {
		return "", e
	}
	return filepath.EvalSymlinks(p)
}
func openExact(path string, device, inode uint64) (*os.File, os.FileInfo, error) {
	before, e := os.Lstat(path)
	if e != nil || !before.Mode().IsRegular() {
		return nil, nil, os.ErrNotExist
	}
	d, i := identity(before)
	if inode != 0 && (d != device || i != inode) {
		return nil, nil, os.ErrNotExist
	}
	fd, e := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if e != nil {
		return nil, nil, e
	}
	f := os.NewFile(uintptr(fd), path)
	info, e := f.Stat()
	if e != nil {
		f.Close()
		return nil, nil, e
	}
	real, re := canonical(path)
	after, ae := os.Lstat(path)
	if re != nil || ae != nil || real != path || !info.Mode().IsRegular() || !os.SameFile(info, before) || !os.SameFile(info, after) {
		f.Close()
		return nil, nil, os.ErrNotExist
	}
	return f, info, nil
}
func within(root, path string) bool {
	rel, e := filepath.Rel(root, path)
	return e == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}
func (s *Service) workspace(ctx context.Context, id string) (string, error) {
	if s.cfg.Engine == nil {
		return "", store.ErrNotFound
	}
	var root string
	err := s.cfg.Engine.Store.View(ctx, func(tx *store.Tx) error {
		p, e := tx.Get("thread", id)
		if e != nil {
			return e
		}
		t := obj(p["thread"])
		if t["deletedAt"] != nil {
			return store.ErrNotFound
		}
		root = text(t["worktreePath"])
		if root != "" {
			return nil
		}
		project, e := tx.Get("project", text(t["projectId"]))
		if e == nil {
			root = text(project["workspaceRoot"])
		}
		return e
	})
	if err != nil || root == "" {
		return "", store.ErrNotFound
	}
	return canonical(root)
}
func expandHome(path string) string {
	if strings.HasPrefix(path, "~/") {
		if home, e := os.UserHomeDir(); e == nil {
			return filepath.Join(home, path[2:])
		}
	}
	return path
}
func mimeFor(path string) string {
	m := mime.TypeByExtension(strings.ToLower(filepath.Ext(path)))
	if m == "" {
		return "application/octet-stream"
	}
	return strings.Split(m, ";")[0]
}
func previewable(m string) bool {
	return strings.HasPrefix(m, "image/") || strings.HasPrefix(m, "video/") || strings.HasPrefix(m, "audio/") || m == "text/html" || m == "application/pdf" || m == "text/css" || m == "application/javascript" || m == "text/javascript"
}
func (s *Service) CreateURL(ctx context.Context, r Object) (Object, error) {
	tag := text(r["_tag"])
	path, name, mt := "", "", ""
	download := text(r["disposition"]) == "attachment"
	switch tag {
	case "attachment":
		p, e := s.AttachmentPath(text(r["attachmentId"]))
		if e != nil {
			return nil, assetError("AssetAttachmentNotFoundError", r)
		}
		path = p
		name = text(r["fileName"])
		mt = mimeFor(path)
		if text(r["disposition"]) != "inline" && !strings.HasPrefix(mt, "image/") && !strings.HasPrefix(mt, "video/") {
			download = true
		}
	case "workspace-file", "media-file", "draft-workspace-file":
		requested := expandHome(text(r["path"]))
		if requested == "" || len(requested) > 1024 || strings.ContainsAny(requested, "\x00\\") {
			return nil, assetError("AssetWorkspacePathValidationError", r)
		}
		root := ""
		if tag == "draft-workspace-file" {
			root = text(r["cwd"])
		} else {
			root, _ = s.workspace(ctx, text(r["threadId"]))
		}
		if tag == "workspace-file" && root == "" {
			return nil, assetError("AssetWorkspaceContextNotFoundError", r)
		}
		if !filepath.IsAbs(requested) {
			if root == "" {
				return nil, assetError("AssetWorkspaceContextNotFoundError", r)
			}
			path = filepath.Join(root, requested)
		} else {
			path = requested
		}
		real, e := canonical(path)
		if e != nil {
			return nil, assetError("AssetWorkspaceAssetNotFoundError", r)
		}
		if tag == "workspace-file" || (tag == "draft-workspace-file" && !filepath.IsAbs(requested)) {
			root, e = canonical(root)
			if e != nil || !within(root, real) {
				return nil, assetError("AssetWorkspacePathValidationError", r)
			}
		}
		path = real
		mt = mimeFor(path)
		if !download && !previewable(mt) {
			return nil, assetError("AssetPreviewTypeValidationError", r)
		}
	case "tool-output-image":
		p, m, e := s.toolOutputImage(ctx, r)
		if e != nil {
			return nil, assetError("AssetWorkspaceAssetNotFoundError", r)
		}
		path, mt = p, m
	case "thread-export":
		p, exportName, e := s.buildThreadExport(ctx, text(r["threadId"]))
		if e != nil {
			if errors.Is(e, store.ErrNotFound) {
				return nil, assetError("AssetWorkspaceAssetNotFoundError", r)
			}
			return nil, &Error{Object{"_tag": "AssetWorkspaceAssetInspectionError", "resource": r, "cause": e.Error()}}
		}
		path, name, mt, download = p, exportName, "application/zip", true
	case "project-favicon":
		if s.cfg.Engine == nil {
			return nil, assetError("AssetProjectFaviconNotFoundError", r)
		}
		_ = s.cfg.Engine.Store.View(ctx, func(tx *store.Tx) error {
			ps, e := tx.List("project")
			if e != nil {
				return e
			}
			for _, p := range ps {
				if text(p["workspaceRoot"]) == text(r["cwd"]) && p["deletedAt"] == nil {
					fp := text(p["faviconPath"])
					if fp != "" {
						path = filepath.Join(text(p["workspaceRoot"]), fp)
					}
				}
			}
			return nil
		})
		if path == "" {
			return nil, assetError("AssetProjectFaviconNotFoundError", r)
		}
		mt = mimeFor(path)
	default:
		return nil, assetError("AssetWorkspaceAssetNotFoundError", r)
	}
	real, e := canonical(path)
	if e != nil || s.IsInternalPath(real) {
		return nil, assetError("AssetWorkspaceAssetNotFoundError", r)
	}
	if tag == "project-favicon" && !strings.HasPrefix(mt, "image/") {
		return nil, assetError("AssetProjectFaviconNotFoundError", r)
	}
	f, info, e := openExact(real, 0, 0)
	if e != nil {
		return nil, assetError("AssetWorkspaceAssetNotFoundError", r)
	}
	defer f.Close()
	d, i := identity(info)
	if name == "" {
		name = filepath.Base(real)
	}
	name = strings.ReplaceAll(filepath.Base(strings.ReplaceAll(name, "\\", "/")), "\x00", "")
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "\r\n") {
		return nil, assetError("AssetWorkspacePathValidationError", r)
	}
	c := claims{Kind: "asset", Scope: RequiredScopes("assets.createUrl", Object{"resource": r})[0], Path: real, Name: name, MIME: mt, Size: info.Size(), Device: d, Inode: i, Download: download, Expires: s.now().Add(time.Hour).UnixMilli()}
	if tag == "attachment" {
		c.ID = text(r["attachmentId"])
	}
	token, e := s.sign(c)
	if e != nil {
		return nil, e
	}
	result := Object{"relativeUrl": "/api/assets/" + token + "/" + url.PathEscape(name), "expiresAt": c.Expires, "fileRevision": fmt.Sprintf("%d:%d:%d:%d", d, i, info.Size(), info.ModTime().UnixNano())}
	if tag == "workspace-file" || tag == "media-file" || tag == "draft-workspace-file" {
		result["sourcePath"] = real
	}
	if strings.HasPrefix(mt, "image/") {
		if cfg, _, e := image.DecodeConfig(io.LimitReader(f, 2<<20)); e == nil {
			result["imageDimensions"] = Object{"width": cfg.Width, "height": cfg.Height}
		}
	}
	return result, nil
}

var idPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)
var extPattern = regexp.MustCompile(`^\.[a-z0-9]{1,10}$`)

func ThreadSegment(threadID string) string {
	segment := regexp.MustCompile(`[^a-z0-9_-]+`).ReplaceAllString(strings.ToLower(strings.TrimSpace(threadID)), "-")
	segment = regexp.MustCompile(`-+`).ReplaceAllString(segment, "-")
	segment = strings.Trim(segment, "-_")
	if len(segment) > 80 {
		segment = segment[:80]
	}
	segment = strings.TrimRight(segment, "-_")
	if segment == "pending" {
		return "_pending"
	}
	return segment
}
func validID(id string) bool { return idPattern.MatchString(id) }
func extension(name string) string {
	e := strings.ToLower(filepath.Ext(name))
	if !extPattern.MatchString(e) || e == ".part" {
		return ".bin"
	}
	return e
}
func imageExtension(mt string) string {
	switch mt {
	case "image/png":
		return ".png"
	case "image/jpeg":
		return ".jpg"
	case "image/gif":
		return ".gif"
	case "image/webp":
		return ".webp"
	}
	return ""
}
func UUID() string {
	b := make([]byte, 16)
	if _, e := rand.Read(b); e != nil {
		panic(e)
	}
	b[6] = (b[6] & 15) | 64
	b[8] = (b[8] & 63) | 128
	h := hex.EncodeToString(b)
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

func validDisplayName(name string) bool {
	// The wire limit counts JavaScript UTF-16 code units, not filesystem bytes.
	units := 0
	for _, r := range name {
		units += utf16.RuneLen(r)
		if units > 255 || r == 0 || r == '\r' || r == '\n' {
			return false
		}
	}
	return units > 0
}

func (s *Service) CreateUploadURL(in Object) (Object, error) {
	typ := text(in["type"])
	if typ == "" {
		typ = "image"
	}
	name, mt, size := text(in["name"]), text(in["mimeType"]), number(in["sizeBytes"])
	if !validDisplayName(name) || mt == "" || len(mt) > 100 || strings.ContainsAny(mt, "\r\n") || size < 1 || size > 50<<20 || (typ != "image" && typ != "file") || (typ == "image" && (size > 10<<20 || imageExtension(mt) == "")) {
		return nil, &Error{Object{"_tag": "AttachmentUploadSigningKeyError", "cause": "Invalid attachment metadata"}}
	}
	id := "pending-" + UUID()
	if typ == "file" {
		id += "-" + strings.TrimPrefix(extension(name), ".")
	}
	c := claims{Kind: "upload", ID: id, Type: typ, Name: name, MIME: mt, Size: size, Expires: s.now().Add(10 * time.Minute).UnixMilli()}
	token, e := s.sign(c)
	if e != nil {
		return nil, e
	}
	return Object{"attachmentId": id, "relativeUrl": "/api/attachments/upload/" + token, "expiresAt": c.Expires}, nil
}
func (s *Service) AttachmentPath(id string) (string, error) {
	if !validID(id) {
		return "", os.ErrNotExist
	}
	entries, e := os.ReadDir(s.dir)
	if e != nil {
		return "", e
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, id+".") {
			continue
		}
		ext := strings.TrimPrefix(name, id)
		if !extPattern.MatchString(ext) || ext == ".part" {
			continue
		}
		path := filepath.Join(s.dir, name)
		real, e := canonical(path)
		if e != nil || real != path {
			continue
		}
		f, _, e := openExact(real, 0, 0)
		if e == nil {
			f.Close()
			return real, nil
		}
	}
	return "", os.ErrNotExist
}

var pendingUploadID = regexp.MustCompile(`^pending-[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}(-[a-z0-9]{1,10})?$`)

func (s *Service) ClaimAttachment(threadID, id string) (string, func() error, error) {
	match := pendingUploadID.FindStringSubmatch(id)
	if match == nil {
		return id, nil, nil
	}
	segment := ThreadSegment(threadID)
	if segment == "" {
		return "", nil, errors.New("invalid attachment thread")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	source, err := s.AttachmentPath(id)
	if err != nil {
		return "", nil, errors.New("attachment is no longer available; attach it again")
	}
	// Uploads are immutable. A second name in the same directory survives draft cleanup.
	claimed := segment + "-" + UUID() + match[1]
	path := filepath.Join(s.dir, claimed+filepath.Ext(source))
	if err := os.Link(source, path); err != nil {
		return "", nil, errors.New("could not persist attachment")
	}
	return claimed, func() error { return os.Remove(path) }, nil
}

func (s *Service) DeleteAttachment(id string) error {
	if !validID(id) {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p, e := s.AttachmentPath(id)
	if errors.Is(e, os.ErrNotExist) {
		return nil
	}
	if e != nil {
		return e
	}
	return os.Remove(p)
}
func sameBytes(a, b string) bool {
	fa, e := os.Open(a)
	if e != nil {
		return false
	}
	defer fa.Close()
	fb, e := os.Open(b)
	if e != nil {
		return false
	}
	defer fb.Close()
	ha, hb := sha256.New(), sha256.New()
	_, ea := io.Copy(ha, fa)
	_, eb := io.Copy(hb, fb)
	return ea == nil && eb == nil && hmac.Equal(ha.Sum(nil), hb.Sum(nil))
}
func (s *Service) storeBytes(id, ext string, body io.Reader, size int64) (string, error) {
	return s.storeChecked(id, ext, body, size, nil)
}
func (s *Service) storeChecked(id, ext string, body io.Reader, size int64, beforeCommit func() error) (string, error) {
	if !validID(id) || !extPattern.MatchString(ext) || size < 1 || size > 50<<20 {
		return "", errors.New("invalid attachment")
	}
	root, e := os.OpenRoot(s.dir)
	if e != nil {
		return "", e
	}
	defer root.Close()
	part := id + "." + UUID() + ".part"
	f, e := root.OpenFile(part, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if e != nil {
		return "", e
	}
	defer root.Remove(part)
	n, e := io.Copy(f, io.LimitReader(body, size+1))
	if e == nil {
		e = f.Sync()
	}
	ce := f.Close()
	if e == nil {
		e = ce
	}
	if e != nil {
		return "", e
	}
	if n != size {
		return "", errors.New("body size does not match signed upload size")
	}
	path := filepath.Join(s.dir, id+ext)
	partPath := filepath.Join(s.dir, part)
	s.mu.Lock()
	defer s.mu.Unlock()
	if beforeCommit != nil {
		if err := beforeCommit(); err != nil {
			return "", err
		}
	}
	if e = os.Link(partPath, path); e != nil {
		if errors.Is(e, os.ErrExist) && sameBytes(partPath, path) {
			return path, nil
		}
		return "", errors.New("attachment already uploaded")
	}
	return path, nil
}
func (s *Service) StoreAttachment(id, name, mt string, body io.Reader, size int64) (Object, error) {
	typ := "file"
	ext := extension(name)
	if ie := imageExtension(mt); ie != "" {
		typ = "image"
		ext = ie
	}
	p, e := s.storeBytes(id, ext, body, size)
	if e != nil {
		return nil, e
	}
	if typ == "image" {
		f, e := os.Open(p)
		if e != nil {
			return nil, e
		}
		head := make([]byte, 16)
		n, _ := f.Read(head)
		f.Close()
		if !MatchesImage(mt, head[:n]) {
			os.Remove(p)
			return nil, errors.New("image bytes do not match type")
		}
	}
	return Object{"type": typ, "id": id, "name": name, "mimeType": mt, "sizeBytes": size}, nil
}
func MatchesImage(mt string, b []byte) bool {
	switch mt {
	case "image/png":
		return len(b) >= 8 && string(b[:8]) == "\x89PNG\r\n\x1a\n"
	case "image/jpeg":
		return len(b) >= 3 && b[0] == 255 && b[1] == 216 && b[2] == 255
	case "image/gif":
		return len(b) >= 6 && (string(b[:6]) == "GIF87a" || string(b[:6]) == "GIF89a")
	case "image/webp":
		return len(b) >= 12 && string(b[:4]) == "RIFF" && string(b[8:12]) == "WEBP"
	}
	return false
}
func (s *Service) PersistChatAttachments(ctx context.Context, in Object) (Object, error) {
	threadID, messageID := text(in["threadId"]), text(in["messageId"])
	if threadID == "" || messageID == "" || len(arr(in["attachments"])) > 100 {
		return nil, persistError("Invalid attachment input")
	}
	if s.cfg.Engine == nil {
		return nil, persistError("Thread not found")
	}
	if _, e := s.cfg.Engine.GetThread(ctx, threadID); e != nil {
		return nil, persistError("Thread not found")
	}
	out := []any{}
	var total int64
	for index, v := range arr(in["attachments"]) {
		a := obj(v)
		mt := text(a["mimeType"])
		data := text(a["dataUrl"])
		prefix := "data:" + mt + ";base64,"
		if text(a["type"]) != "image" || imageExtension(mt) == "" || !strings.HasPrefix(data, prefix) {
			return nil, persistError("Invalid image data URL")
		}
		bytes, e := base64.StdEncoding.DecodeString(strings.TrimPrefix(data, prefix))
		total += int64(len(bytes))
		if e != nil || len(bytes) == 0 || int64(len(bytes)) != number(a["sizeBytes"]) || len(bytes) > 10<<20 || total > 80<<20 || !MatchesImage(mt, bytes) {
			return nil, persistError("Invalid image data or size")
		}
		digest := sha256.Sum256(bytes)
		stable := fmt.Sprintf("%s:%d:%x", messageID, index, digest)
		encoded, _ := json.Marshal([]string{threadID, stable})
		hash := sha256.Sum256(encoded)
		h := hex.EncodeToString(hash[:16])
		uuid := h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
		segment := ThreadSegment(threadID)
		if segment == "" {
			return nil, persistError("Invalid thread id")
		}
		id := segment + "-" + uuid
		stored, e := s.StoreAttachment(id, text(a["name"]), mt, strings.NewReader(string(bytes)), int64(len(bytes)))
		if e != nil {
			return nil, persistError(e.Error())
		}
		if source, ok := a["source"]; ok {
			stored["source"] = source
		}
		out = append(out, stored)
	}
	return Object{"attachments": out}, nil
}

func (s *Service) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/assets/", s.serveAsset)
	mux.HandleFunc("POST /api/attachments/upload/", s.serveUpload)
}

// ServeDirect dispatches only signed capabilities. The caller supplies the live session
// check so an upload can be rejected even after the final byte has been received.
func (s *Service) ServeDirect(w http.ResponseWriter, r *http.Request, check func(string) error) {
	switch {
	case check == nil:
		w.WriteHeader(http.StatusForbidden)
	case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/api/assets/"):
		s.asset(w, r, check)
	case r.Method == "POST" && strings.HasPrefix(r.URL.Path, "/api/attachments/upload/"):
		s.upload(w, r, check)
	default:
		http.NotFound(w, r)
	}
}
func (s *Service) serveAsset(w http.ResponseWriter, r *http.Request) { s.asset(w, r, nil) }
func (s *Service) asset(w http.ResponseWriter, r *http.Request, check func(string) error) {
	suffix := strings.TrimPrefix(r.URL.Path, "/api/assets/")
	parts := strings.Split(suffix, "/")
	if len(parts) != 2 {
		http.NotFound(w, r)
		return
	}
	c, e := s.verify(parts[0], "asset")
	if e != nil || parts[1] != c.Name || strings.ContainsAny(parts[1], "/\\\x00") {
		http.NotFound(w, r)
		return
	}
	if check != nil {
		scope := c.Scope
		if scope == "" {
			scope = "filesystem:read"
		}
		if check(scope) != nil {
			w.WriteHeader(http.StatusForbidden)
			return
		}
	}
	f, info, e := openExact(c.Path, c.Device, c.Inode)
	if e != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	if check == nil && r.Method == http.MethodGet && s.relay.browserRelay(r) {
		if !s.relay.acquire(w) {
			return
		}
		defer s.relay.active.Add(-1)
		w = relayWriter{w, r.Context(), s.relay}
	}
	// Resume only write-once attachments, never mutable workspace files.
	if check != nil && c.ID != "" && info.Size() == c.Size {
		mac := hmac.New(sha256.New, s.key)
		fmt.Fprintf(mac, "attachment-revision:%s:%d:%d:%d:%d", c.ID, c.Device, c.Inode, c.Size, info.ModTime().UnixNano())
		w.Header().Set("X-T3lite-Revision", base64.RawURLEncoding.EncodeToString(mac.Sum(nil)))
	}
	ServeFile(w, r, f, info, c.Name, c.MIME, c.Download)
}
func ServeFile(w http.ResponseWriter, r *http.Request, f *os.File, info os.FileInfo, name, mt string, download bool) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Type", mt)
	if mt == "text/html" {
		w.Header().Set("Content-Security-Policy", "sandbox allow-scripts allow-forms allow-popups allow-downloads")
	}
	if strings.Contains(mt, "/xml") || strings.Contains(mt, "+xml") {
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
	}
	if download {
		w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
		if mt == "text/html" || strings.Contains(mt, "/xml") || strings.Contains(mt, "+xml") || !regexp.MustCompile(`^[\w!#$&^.+-]+/[\w!#$&^.+-]+$`).MatchString(mt) {
			w.Header().Set("Content-Type", "application/octet-stream")
		}
	}
	disposition := "inline"
	if download {
		disposition = "attachment"
	}
	w.Header().Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": name}))
	http.ServeContent(w, r, name, info.ModTime(), f)
}
func (s *Service) ServeAttachment(w http.ResponseWriter, r *http.Request, id, name, mt string, download bool) error {
	path, e := s.AttachmentPath(id)
	if e != nil {
		return e
	}
	f, info, e := openExact(path, 0, 0)
	if e != nil {
		return e
	}
	defer f.Close()
	if name == "" {
		name = filepath.Base(path)
	}
	if mt == "" {
		mt = mimeFor(path)
	}
	ServeFile(w, r, f, info, name, mt, download)
	return nil
}
func (s *Service) serveUpload(w http.ResponseWriter, r *http.Request) { s.upload(w, r, nil) }
func (s *Service) upload(w http.ResponseWriter, r *http.Request, check func(string) error) {
	c, e := s.verify(strings.TrimPrefix(r.URL.Path, "/api/attachments/upload/"), "upload")
	if e != nil || !validID(c.ID) || c.Size < 1 || c.Size > 50<<20 {
		http.NotFound(w, r)
		return
	}
	if r.ContentLength >= 0 && r.ContentLength != c.Size {
		http.Error(w, "Content-Length must match the upload size.", 400)
		return
	}
	ext := extension(c.Name)
	if c.Type == "image" {
		ext = imageExtension(c.MIME)
		if ext == "" {
			http.NotFound(w, r)
			return
		}
	}
	var beforeCommit func() error
	if check != nil {
		beforeCommit = func() error {
			if c.Expires <= s.now().UnixMilli() {
				return os.ErrPermission
			}
			return check("orchestration:operate")
		}
		if beforeCommit() != nil {
			w.WriteHeader(http.StatusForbidden)
			return
		}
	}
	var body io.Reader = r.Body
	if check == nil && s.relay.browserRelay(r) {
		if !s.relay.acquire(w) {
			return
		}
		defer s.relay.active.Add(-1)
		body = relayReader{body, r.Context(), s.relay}
		beforeCommit = r.Context().Err
	}
	_, e = s.storeChecked(c.ID, ext, body, c.Size, beforeCommit)
	if e != nil {
		status := 400
		if e.Error() == "attachment already uploaded" {
			status = 409
		}
		if check != nil {
			w.WriteHeader(status)
			return
		}
		http.Error(w, e.Error(), status)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
