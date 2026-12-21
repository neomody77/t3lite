package assets

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

func (s *Service) IsInternalPath(path string) bool {
	real, e := canonical(path)
	if e != nil {
		return true
	}
	state, e := canonical(filepath.Join(s.cfg.BaseDir, "userdata"))
	if e != nil {
		return true
	}
	secrets, e := canonical(filepath.Join(state, "secrets"))
	if e == nil && within(secrets, real) {
		return true
	}
	return (filepath.Dir(real) == state && strings.Contains(filepath.Base(real), ".sqlite")) || within("/dev/fd", real)
}

// OpenExactFile retains the validated descriptor; it never opens a replacement symlink.
func OpenExactFile(path string) (*os.File, os.FileInfo, error) { return openExact(path, 0, 0) }

func (s *Service) toolOutputImage(ctx context.Context, r Object) (string, string, error) {
	if s.cfg.Engine == nil {
		return "", "", os.ErrNotExist
	}
	index := number(r["index"])
	if index < 0 || index >= 8 {
		return "", "", os.ErrNotExist
	}
	snap, e := s.cfg.Engine.GetThread(ctx, text(r["threadId"]))
	if e != nil {
		return "", "", e
	}
	var output any
	for _, v := range arr(obj(snap["projection"])["turnItems"]) {
		it := obj(v)
		if it["id"] == r["itemId"] && it["type"] == "dynamic_tool" {
			output = it["output"]
			break
		}
	}
	blocks := arr(output)
	if blocks == nil {
		blocks = arr(obj(output)["content"])
	}
	if blocks == nil {
		blocks = []any{output}
	}
	found := int64(0)
	for _, v := range blocks {
		block := obj(v)
		if block["type"] != "image" {
			continue
		}
		mt, data := text(block["mimeType"]), text(block["data"])
		if source := obj(block["source"]); source != nil {
			if source["type"] != "base64" {
				continue
			}
			mt, data = text(source["media_type"]), text(source["data"])
		}
		mt = strings.ToLower(mt)
		ext := imageExtension(mt)
		if ext == "" {
			continue
		}
		if found != index {
			found++
			continue
		}
		if len(data) > 14_000_000 {
			return "", "", errors.New("tool image too large")
		}
		bytes, e := base64.StdEncoding.DecodeString(data)
		if e != nil || len(bytes) == 0 || len(bytes) > 10<<20 || !MatchesImage(mt, bytes) {
			return "", "", errors.New("invalid tool image")
		}
		digest := sha256.Sum256(bytes)
		id := "tool-" + hex.EncodeToString(digest[:])
		path, e := s.storeBytes(id, ext, strings.NewReader(string(bytes)), int64(len(bytes)))
		return path, mt, e
	}
	return "", "", os.ErrNotExist
}
