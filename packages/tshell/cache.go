package tshell

import (
	"container/list"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	maxMemoryCacheBytes    = 64 * 1024 * 1024
	maxDiskCacheBytes      = 192 * 1024 * 1024
	maxCacheEntryBytes     = 32 * 1024 * 1024
	maxHTMLCacheEntryBytes = 2 * 1024 * 1024
)

type cachedAsset struct {
	key             string
	contentType     string
	contentEncoding string
	acceptEncoding  string
	etag            string
	lastModified    string
	immutable       bool
	updatedAt       int64
	body            []byte
}

type diskCacheMeta struct {
	Key             string `json:"key"`
	ContentType     string `json:"contentType,omitempty"`
	ContentEncoding string `json:"contentEncoding,omitempty"`
	AcceptEncoding  string `json:"acceptEncoding,omitempty"`
	ETag            string `json:"etag,omitempty"`
	LastModified    string `json:"lastModified,omitempty"`
	Immutable       bool   `json:"immutable,omitempty"`
	Size            int64  `json:"size"`
	UpdatedAt       int64  `json:"updatedAt"`
	LastAccess      int64  `json:"lastAccess"`
}

type diskEntry struct {
	hash string
	meta diskCacheMeta
}

type persistentCache struct {
	mu            sync.Mutex
	dir           string
	maxMemBytes   int64
	maxDiskBytes  int64
	maxEntryBytes int64

	memTotal   int64
	memEntries map[string]*list.Element
	memLRU     *list.List

	diskTotal int64
	diskIndex map[string]*diskEntry
}

func newPersistentCache(dir string, maxMem, maxDisk, maxEntry int64) *persistentCache {
	c := &persistentCache{
		dir:           strings.TrimSpace(dir),
		maxMemBytes:   maxMem,
		maxDiskBytes:  maxDisk,
		maxEntryBytes: maxEntry,
		memEntries:    make(map[string]*list.Element),
		memLRU:        list.New(),
		diskIndex:     make(map[string]*diskEntry),
	}
	if c.dir != "" && c.maxDiskBytes > 0 {
		if err := os.MkdirAll(c.dir, 0o700); err != nil {
			c.dir = ""
		} else {
			c.loadDiskIndexLocked()
		}
	}
	return c
}

func cacheFileHash(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

func (c *persistentCache) metaPath(hash string) string {
	return filepath.Join(c.dir, hash+".meta.json")
}

func (c *persistentCache) bodyPath(hash string) string {
	return filepath.Join(c.dir, hash+".body")
}

func (c *persistentCache) loadDiskIndexLocked() {
	entries, err := os.ReadDir(c.dir)
	if err != nil {
		return
	}
	validHashes := make(map[string]bool)
	var staleFiles []string

	for _, de := range entries {
		if de.IsDir() {
			continue
		}
		name := de.Name()
		if strings.HasPrefix(name, ".tmp-") {
			staleFiles = append(staleFiles, filepath.Join(c.dir, name))
			continue
		}
		if !strings.HasSuffix(name, ".meta.json") {
			continue
		}
		hash := strings.TrimSuffix(name, ".meta.json")
		metaFile := filepath.Join(c.dir, name)
		data, err := os.ReadFile(metaFile)
		if err != nil {
			staleFiles = append(staleFiles, metaFile)
			continue
		}
		var meta diskCacheMeta
		if err := json.Unmarshal(data, &meta); err != nil || meta.Key == "" || meta.Size < 0 || meta.Size > c.maxEntryBytes {
			staleFiles = append(staleFiles, metaFile, c.bodyPath(hash))
			continue
		}
		bodyInfo, err := os.Stat(c.bodyPath(hash))
		if err != nil || bodyInfo.IsDir() || bodyInfo.Size() != meta.Size {
			staleFiles = append(staleFiles, metaFile, c.bodyPath(hash))
			continue
		}
		if cacheFileHash(meta.Key) != hash {
			staleFiles = append(staleFiles, metaFile, c.bodyPath(hash))
			continue
		}
		if existing, ok := c.diskIndex[meta.Key]; ok {
			c.diskTotal -= existing.meta.Size
		}
		c.diskIndex[meta.Key] = &diskEntry{hash: hash, meta: meta}
		c.diskTotal += meta.Size
		validHashes[hash] = true
	}

	for _, de := range entries {
		if de.IsDir() {
			continue
		}
		name := de.Name()
		if strings.HasSuffix(name, ".body") {
			hash := strings.TrimSuffix(name, ".body")
			if !validHashes[hash] {
				staleFiles = append(staleFiles, filepath.Join(c.dir, name))
			}
		} else if !strings.HasSuffix(name, ".meta.json") && !strings.HasPrefix(name, ".tmp-") {
			staleFiles = append(staleFiles, filepath.Join(c.dir, name))
		}
	}

	for _, path := range staleFiles {
		_ = os.Remove(path)
	}
	c.evictDiskLocked()
}

func (c *persistentCache) get(key string) (cachedAsset, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if el, ok := c.memEntries[key]; ok {
		c.memLRU.MoveToFront(el)
		entry := el.Value.(cachedAsset)
		if de, exists := c.diskIndex[key]; exists {
			de.meta.LastAccess = time.Now().UnixMilli()
		}
		return entry, true
	}

	de, ok := c.diskIndex[key]
	if !ok || c.dir == "" {
		return cachedAsset{}, false
	}
	body, err := os.ReadFile(c.bodyPath(de.hash))
	if err != nil || int64(len(body)) != de.meta.Size {
		c.removeDiskEntryLocked(key)
		return cachedAsset{}, false
	}
	de.meta.LastAccess = time.Now().UnixMilli()
	entry := cachedAsset{
		key:             de.meta.Key,
		contentType:     de.meta.ContentType,
		contentEncoding: de.meta.ContentEncoding,
		acceptEncoding:  de.meta.AcceptEncoding,
		etag:            de.meta.ETag,
		lastModified:    de.meta.LastModified,
		immutable:       de.meta.Immutable,
		updatedAt:       de.meta.UpdatedAt,
		body:            body,
	}
	if int64(len(body)) <= c.maxMemBytes/2 {
		c.putMemLocked(entry)
	}
	return entry, true
}

func (c *persistentCache) put(entry cachedAsset) {
	size := int64(len(entry.body))
	if size > c.maxEntryBytes {
		return
	}
	now := time.Now().UnixMilli()
	if entry.updatedAt == 0 {
		entry.updatedAt = now
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if size <= c.maxMemBytes {
		c.putMemLocked(entry)
	} else {
		c.deleteMemLocked(entry.key)
	}

	if c.dir == "" || c.maxDiskBytes <= 0 || size > c.maxDiskBytes {
		return
	}
	hash := cacheFileHash(entry.key)
	meta := diskCacheMeta{
		Key:             entry.key,
		ContentType:     entry.contentType,
		ContentEncoding: entry.contentEncoding,
		AcceptEncoding:  entry.acceptEncoding,
		ETag:            entry.etag,
		LastModified:    entry.lastModified,
		Immutable:       entry.immutable,
		Size:            size,
		UpdatedAt:       entry.updatedAt,
		LastAccess:      now,
	}
	if err := writeAtomicBytes(c.dir, ".tmp-body-*", c.bodyPath(hash), entry.body); err != nil {
		return
	}
	metaBytes, err := json.Marshal(meta)
	if err != nil {
		_ = os.Remove(c.bodyPath(hash))
		return
	}
	if err := writeAtomicBytes(c.dir, ".tmp-meta-*", c.metaPath(hash), metaBytes); err != nil {
		_ = os.Remove(c.bodyPath(hash))
		return
	}
	if prev, ok := c.diskIndex[entry.key]; ok {
		c.diskTotal -= prev.meta.Size
	}
	c.diskIndex[entry.key] = &diskEntry{hash: hash, meta: meta}
	c.diskTotal += size
	c.evictDiskLocked()
}

func (c *persistentCache) touchUpdatedAt(key, etag, lastModified string) {
	now := time.Now().UnixMilli()
	c.mu.Lock()
	defer c.mu.Unlock()

	if el, ok := c.memEntries[key]; ok {
		entry := el.Value.(cachedAsset)
		entry.updatedAt = now
		if etag != "" {
			entry.etag = etag
		}
		if lastModified != "" {
			entry.lastModified = lastModified
		}
		el.Value = entry
		c.memLRU.MoveToFront(el)
	}

	de, ok := c.diskIndex[key]
	if !ok || c.dir == "" {
		return
	}
	de.meta.UpdatedAt = now
	de.meta.LastAccess = now
	if etag != "" {
		de.meta.ETag = etag
	}
	if lastModified != "" {
		de.meta.LastModified = lastModified
	}
	if metaBytes, err := json.Marshal(de.meta); err == nil {
		_ = writeAtomicBytes(c.dir, ".tmp-meta-*", c.metaPath(de.hash), metaBytes)
	}
}

func (c *persistentCache) clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.memEntries)
	c.memLRU.Init()
	c.memTotal = 0
	clear(c.diskIndex)
	c.diskTotal = 0
	if c.dir != "" {
		_ = removeDirContents(c.dir)
	}
}

func (c *persistentCache) putMemLocked(entry cachedAsset) {
	size := int64(len(entry.body))
	if existing, ok := c.memEntries[entry.key]; ok {
		c.memTotal -= int64(len(existing.Value.(cachedAsset).body))
		existing.Value = entry
		c.memTotal += size
		c.memLRU.MoveToFront(existing)
	} else {
		el := c.memLRU.PushFront(entry)
		c.memEntries[entry.key] = el
		c.memTotal += size
	}
	for c.memTotal > c.maxMemBytes && c.memLRU.Len() > 0 {
		back := c.memLRU.Back()
		c.memLRU.Remove(back)
		old := back.Value.(cachedAsset)
		delete(c.memEntries, old.key)
		c.memTotal -= int64(len(old.body))
	}
}

func (c *persistentCache) deleteMemLocked(key string) {
	if existing, ok := c.memEntries[key]; ok {
		c.memTotal -= int64(len(existing.Value.(cachedAsset).body))
		c.memLRU.Remove(existing)
		delete(c.memEntries, key)
	}
}

func (c *persistentCache) removeDiskEntryLocked(key string) {
	de, ok := c.diskIndex[key]
	if !ok {
		return
	}
	c.diskTotal -= de.meta.Size
	delete(c.diskIndex, key)
	if c.dir != "" {
		_ = os.Remove(c.metaPath(de.hash))
		_ = os.Remove(c.bodyPath(de.hash))
	}
}

func (c *persistentCache) evictDiskLocked() {
	if c.diskTotal <= c.maxDiskBytes || len(c.diskIndex) == 0 {
		return
	}
	type candidate struct {
		key        string
		lastAccess int64
	}
	candidates := make([]candidate, 0, len(c.diskIndex))
	for k, de := range c.diskIndex {
		candidates = append(candidates, candidate{key: k, lastAccess: de.meta.LastAccess})
	}
	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].lastAccess < candidates[j].lastAccess
	})
	for _, cand := range candidates {
		if c.diskTotal <= c.maxDiskBytes {
			break
		}
		c.removeDiskEntryLocked(cand.key)
	}
}

func writeAtomicBytes(dir, tempPattern, dest string, data []byte) error {
	tmp, err := os.CreateTemp(dir, tempPattern)
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmpName, dest); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func removeDirContents(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	var errs []error
	for _, entry := range entries {
		if err := os.RemoveAll(filepath.Join(dir, entry.Name())); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func RemoveCacheDir(dir string) error {
	trimmed := strings.TrimSpace(dir)
	if trimmed == "" {
		return nil
	}
	err := os.RemoveAll(trimmed)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
