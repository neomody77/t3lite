package assets

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"

	"t3lite.local/server/internal/store"
)

const (
	maxThreadExportAge          = 2 * time.Hour
	maxExportSubagentDepth      = 4
	maxExportSubagentThreads    = 64
	maxExportToolImageBytes     = 20 << 20
	maxExportToolImageDepth     = 8
	maxExportFileNameStemRunes  = 48
)

var (
	multiDashPattern = regexp.MustCompile(`-+`)
	storedExts       = map[string]bool{
		".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true,
		".mp4": true, ".mov": true, ".webm": true, ".mp3": true, ".m4a": true,
		".zip": true, ".gz": true, ".br": true, ".pdf": true,
	}
)

type exportAttachment struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	MimeType   string `json:"mimeType"`
	Type       string `json:"type"`
	SizeBytes  int64  `json:"sizeBytes"`
	ZipPath    string `json:"zipPath,omitempty"`
	Source     string `json:"source"`
	ThreadID   string `json:"threadId"`
	ItemID     string `json:"itemId,omitempty"`
	Index      int    `json:"index,omitempty"`
	Missing    bool   `json:"missing"`
	SHA256     string `json:"sha256,omitempty"`
}

type exportImageRef struct {
	ZipPath  string `json:"zipPath"`
	MimeType string `json:"mimeType"`
	Name     string `json:"name"`
}

type exportStats struct {
	Messages           int `json:"messages"`
	TurnItems          int `json:"turnItems"`
	Runs               int `json:"runs"`
	Subagents          int `json:"subagents"`
	SubagentThreads    int `json:"subagentThreads"`
	Attachments        int `json:"attachments"`
	ToolImages         int `json:"toolImages"`
	MissingAttachments int `json:"missingAttachments"`
}

type exportDoc struct {
	ExportVersion   int                 `json:"exportVersion"`
	ExportedAt      string              `json:"exportedAt"`
	ThreadID        string              `json:"threadId"`
	Title           string              `json:"title"`
	Project         Object              `json:"project,omitempty"`
	Stats           exportStats         `json:"stats"`
	Projection      Object              `json:"projection"`
	SubagentThreads map[string]Object   `json:"subagentThreads"`
	Attachments     []exportAttachment  `json:"attachments"`
}

func isBidiControl(r rune) bool {
	return r == 0x061c || r == 0x200e || r == 0x200f || (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069)
}

func sanitizeExportStem(raw string, maxRunes int) string {
	var b strings.Builder
	for _, r := range raw {
		if unicode.IsControl(r) || unicode.IsSpace(r) || isBidiControl(r) {
			b.WriteByte('-')
			continue
		}
		switch r {
		case '/', '\\', ':', '*', '?', '"', '<', '>', '|', '#', '%':
			b.WriteByte('-')
		default:
			b.WriteRune(r)
		}
	}
	s := multiDashPattern.ReplaceAllString(b.String(), "-")
	s = strings.Trim(s, "-. ")
	runes := []rune(s)
	if len(runes) > maxRunes {
		s = strings.Trim(string(runes[:maxRunes]), "-. ")
	}
	return s
}

func shortExportID(threadID string) string {
	var b strings.Builder
	for _, r := range threadID {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			if b.Len() >= 8 {
				break
			}
		}
	}
	if b.Len() == 0 {
		return "export"
	}
	return b.String()
}

func exportFileName(title, threadID string) string {
	stem := sanitizeExportStem(title, maxExportFileNameStemRunes)
	if stem == "" {
		stem = "thread"
	}
	return stem + "-" + shortExportID(threadID) + ".zip"
}

func sanitizeZipBaseName(name string) string {
	base := filepath.Base(strings.ReplaceAll(strings.TrimSpace(name), "\\", "/"))
	var b strings.Builder
	for _, r := range base {
		if unicode.IsControl(r) || isBidiControl(r) {
			b.WriteByte('_')
			continue
		}
		switch r {
		case '/', '\\', ':', '*', '?', '"', '<', '>', '|', '#', '%':
			b.WriteByte('_')
		default:
			b.WriteRune(r)
		}
	}
	s := strings.TrimSpace(strings.Trim(b.String(), "."))
	runes := []rune(s)
	if len(runes) > 96 {
		ext := filepath.Ext(s)
		extRunes := []rune(ext)
		if len(extRunes) > 12 {
			ext = ""
			extRunes = nil
		}
		keep := 96 - len(extRunes)
		if keep < 1 {
			keep = 96
		}
		s = string(runes[:keep]) + string(extRunes)
	}
	if s == "" {
		return "file"
	}
	return s
}

func (s *Service) sweepOldExports(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := s.now().Add(-maxThreadExportAge)
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, "export-") || (!strings.HasSuffix(name, ".zip") && !strings.HasSuffix(name, ".part")) {
			continue
		}
		info, err := entry.Info()
		if err != nil || info.ModTime().After(cutoff) {
			continue
		}
		_ = os.Remove(filepath.Join(dir, name))
	}
}

func (s *Service) exportProject(ctx context.Context, projectID string) Object {
	if projectID == "" || s.cfg.Engine == nil {
		return nil
	}
	var result Object
	_ = s.cfg.Engine.Store.View(ctx, func(tx *store.Tx) error {
		p, err := tx.Get("project", projectID)
		if err != nil {
			return err
		}
		result = Object{
			"id":            text(p["id"]),
			"title":         text(p["title"]),
			"workspaceRoot": text(p["workspaceRoot"]),
		}
		return nil
	})
	return result
}

func (s *Service) collectChildThreadIDs(projection Object) []string {
	seen := map[string]bool{}
	var out []string
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	for _, raw := range arr(projection["turnItems"]) {
		it := obj(raw)
		if text(it["type"]) == "subagent" {
			add(text(it["childThreadId"]))
		}
	}
	for _, raw := range arr(projection["subagents"]) {
		sub := obj(raw)
		add(text(sub["childThreadId"]))
	}
	return out
}

func zipMethodForPath(zipPath string) uint16 {
	if storedExts[strings.ToLower(filepath.Ext(zipPath))] {
		return zip.Store
	}
	return zip.Deflate
}

func writeZipBytes(zw *zip.Writer, zipPath string, data []byte) error {
	hdr := &zip.FileHeader{
		Name:     zipPath,
		Method:   zipMethodForPath(zipPath),
		Modified: time.Now().UTC(),
	}
	w, err := zw.CreateHeader(hdr)
	if err != nil {
		return err
	}
	_, err = w.Write(data)
	return err
}

func writeZipFile(zw *zip.Writer, zipPath string, src *os.File) (int64, string, error) {
	hdr := &zip.FileHeader{
		Name:     zipPath,
		Method:   zipMethodForPath(zipPath),
		Modified: time.Now().UTC(),
	}
	w, err := zw.CreateHeader(hdr)
	if err != nil {
		return 0, "", err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(w, h), src)
	if err != nil {
		return 0, "", err
	}
	return n, hex.EncodeToString(h.Sum(nil)), nil
}

type exportCollector struct {
	svc              *Service
	zw               *zip.Writer
	msgAttByID       map[string]exportAttachment
	toolImgByHash    map[string]exportAttachment
	itemImages       map[string][]exportImageRef // key: threadID + "\x00" + itemID
	usedZipPaths     map[string]bool
	attachments      []exportAttachment
	msgAttSeq        int
	toolImgSeq       int
	toolImgCount     int
	missingAttCount  int
}

func newExportCollector(svc *Service, zw *zip.Writer) *exportCollector {
	return &exportCollector{
		svc:           svc,
		zw:            zw,
		msgAttByID:    map[string]exportAttachment{},
		toolImgByHash: map[string]exportAttachment{},
		itemImages:    map[string][]exportImageRef{},
		usedZipPaths:  map[string]bool{},
		attachments:   []exportAttachment{},
	}
}

func (c *exportCollector) uniqueZipPath(prefix, name string) string {
	candidate := "attachments/" + prefix + name
	if !c.usedZipPaths[candidate] {
		c.usedZipPaths[candidate] = true
		return candidate
	}
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for i := 2; ; i++ {
		alt := fmt.Sprintf("attachments/%s%s-%d%s", prefix, stem, i, ext)
		if !c.usedZipPaths[alt] {
			c.usedZipPaths[alt] = true
			return alt
		}
	}
}

func (c *exportCollector) collectMessageAttachment(threadID, itemID string, att Object) (exportAttachment, error) {
	id := text(att["id"])
	if id == "" {
		return exportAttachment{}, nil
	}
	if existing, ok := c.msgAttByID[id]; ok {
		return existing, nil
	}
	name := text(att["name"])
	if name == "" {
		name = id
	}
	mt := text(att["mimeType"])
	typ := text(att["type"])
	if typ == "" {
		if strings.HasPrefix(strings.ToLower(mt), "image/") {
			typ = "image"
		} else {
			typ = "file"
		}
	}
	entry := exportAttachment{
		ID:        id,
		Name:      name,
		MimeType:  mt,
		Type:      typ,
		SizeBytes: number(att["sizeBytes"]),
		Source:    "message_attachment",
		ThreadID:  threadID,
		ItemID:    itemID,
	}
	srcPath, err := c.svc.AttachmentPath(id)
	if err != nil {
		entry.Missing = true
		c.missingAttCount++
		c.msgAttByID[id] = entry
		c.attachments = append(c.attachments, entry)
		return entry, nil
	}
	f, _, err := openExact(srcPath, 0, 0)
	if err != nil {
		entry.Missing = true
		c.missingAttCount++
		c.msgAttByID[id] = entry
		c.attachments = append(c.attachments, entry)
		return entry, nil
	}
	defer f.Close()
	if entry.MimeType == "" {
		entry.MimeType = mimeFor(srcPath)
	}
	c.msgAttSeq++
	safeBase := sanitizeZipBaseName(name)
	if filepath.Ext(safeBase) == "" {
		if ext := filepath.Ext(srcPath); ext != "" {
			safeBase += ext
		}
	}
	zipPath := c.uniqueZipPath(fmt.Sprintf("%03d-", c.msgAttSeq), safeBase)
	written, sum, err := writeZipFile(c.zw, zipPath, f)
	if err != nil {
		return exportAttachment{}, err
	}
	entry.ZipPath = zipPath
	entry.SizeBytes = written
	entry.SHA256 = sum
	c.msgAttByID[id] = entry
	c.attachments = append(c.attachments, entry)
	return entry, nil
}

func decodeBase64Image(mimeType, data string) (string, []byte, string, bool) {
	mt := strings.ToLower(strings.TrimSpace(strings.Split(mimeType, ";")[0]))
	ext := imageExtension(mt)
	if ext == "" {
		return "", nil, "", false
	}
	trimmed := strings.TrimSpace(data)
	if trimmed == "" || len(trimmed) > (maxExportToolImageBytes*4)/3+64 {
		return "", nil, "", false
	}
	raw, err := base64.StdEncoding.DecodeString(trimmed)
	if err != nil || len(raw) == 0 || len(raw) > maxExportToolImageBytes {
		return "", nil, "", false
	}
	return mt, raw, ext, true
}

func extractInlineImageFromMap(m Object) (string, []byte, string, bool) {
	typ := text(m["type"])
	if typ == "image" {
		if src := obj(m["source"]); src != nil && text(src["type"]) == "base64" {
			return decodeBase64Image(text(src["media_type"]), text(src["data"]))
		}
		mt := text(m["mimeType"])
		if mt == "" {
			mt = text(m["mediaType"])
		}
		return decodeBase64Image(mt, text(m["data"]))
	}
	if typ == "image_url" {
		urlStr := text(obj(m["image_url"])["url"])
		if urlStr == "" {
			urlStr = text(m["url"])
		}
		if strings.HasPrefix(strings.ToLower(urlStr), "data:image/") {
			idx := strings.Index(urlStr, ";base64,")
			if idx > 5 {
				mt := urlStr[5:idx]
				data := urlStr[idx+len(";base64,"):]
				return decodeBase64Image(mt, data)
			}
		}
	}
	return "", nil, "", false
}

func (c *exportCollector) storeToolImage(threadID, itemID string, idx int, mt string, raw []byte, ext string) (exportAttachment, error) {
	sum := sha256.Sum256(raw)
	hashHex := hex.EncodeToString(sum[:])
	if existing, ok := c.toolImgByHash[hashHex]; ok {
		ref := exportImageRef{ZipPath: existing.ZipPath, MimeType: existing.MimeType, Name: existing.Name}
		key := threadID + "\x00" + itemID
		c.itemImages[key] = append(c.itemImages[key], ref)
		return existing, nil
	}
	c.toolImgSeq++
	c.toolImgCount++
	name := fmt.Sprintf("tool-%03d-%s%s", c.toolImgSeq, hashHex[:8], ext)
	zipPath := c.uniqueZipPath("", name)
	if err := writeZipBytes(c.zw, zipPath, raw); err != nil {
		return exportAttachment{}, err
	}
	entry := exportAttachment{
		ID:        "tool-" + hashHex[:16],
		Name:      name,
		MimeType:  mt,
		Type:      "image",
		SizeBytes: int64(len(raw)),
		ZipPath:   zipPath,
		Source:    "tool_output_image",
		ThreadID:  threadID,
		ItemID:    itemID,
		Index:     idx,
		SHA256:    hashHex,
	}
	c.toolImgByHash[hashHex] = entry
	c.attachments = append(c.attachments, entry)
	key := threadID + "\x00" + itemID
	c.itemImages[key] = append(c.itemImages[key], exportImageRef{
		ZipPath:  zipPath,
		MimeType: mt,
		Name:     name,
	})
	return entry, nil
}

// sanitizeToolOutputForDisplay walks dynamic tool outputs, extracts inline base64
// images into the archive, and returns a scrubbed copy suitable for Markdown/HTML.
func (c *exportCollector) sanitizeToolOutputForDisplay(threadID, itemID string, val any, depth int, imgIdx *int, extract bool) (any, error) {
	if depth > maxExportToolImageDepth || val == nil {
		return val, nil
	}
	switch x := val.(type) {
	case string:
		if strings.HasPrefix(strings.ToLower(x), "data:image/") {
			if idx := strings.Index(x, ";base64,"); idx > 5 {
				mt := x[5:idx]
				data := x[idx+len(";base64,"):]
				if extract {
					if normMT, raw, ext, ok := decodeBase64Image(mt, data); ok {
						entry, err := c.storeToolImage(threadID, itemID, *imgIdx, normMT, raw, ext)
						if err != nil {
							return nil, err
						}
						*imgIdx++
						return fmt.Sprintf("[image: %s]", entry.ZipPath), nil
					}
				} else if len(data) > 1024 {
					return fmt.Sprintf("[inline image omitted (%d bytes)]", len(data)), nil
				}
			}
		}
		if len(x) > 512 && strings.ContainsAny(x, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/") {
			// Guard against bare large base64 blobs embedded inside tool outputs in HTML/MD.
			if len(x) > 16384 && looksLikeBase64(x) {
				return fmt.Sprintf("[binary/base64 omitted (%d chars)]", len(x)), nil
			}
		}
		return x, nil
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			cleaned, err := c.sanitizeToolOutputForDisplay(threadID, itemID, item, depth+1, imgIdx, extract)
			if err != nil {
				return nil, err
			}
			out[i] = cleaned
		}
		return out, nil
	case map[string]any:
		if extract {
			if mt, raw, ext, ok := extractInlineImageFromMap(x); ok {
				entry, err := c.storeToolImage(threadID, itemID, *imgIdx, mt, raw, ext)
				if err != nil {
					return nil, err
				}
				*imgIdx++
				return Object{
					"type":     "image",
					"mimeType": mt,
					"zipPath":  entry.ZipPath,
					"note":     fmt.Sprintf("[image: %s]", entry.ZipPath),
				}, nil
			}
		}
		out := make(Object, len(x))
		for k, v := range x {
			if !extract && (k == "data" || k == "b64_json") {
				if str, ok := v.(string); ok && len(str) > 1024 {
					out[k] = fmt.Sprintf("[omitted (%d chars)]", len(str))
					continue
				}
			}
			cleaned, err := c.sanitizeToolOutputForDisplay(threadID, itemID, v, depth+1, imgIdx, extract)
			if err != nil {
				return nil, err
			}
			out[k] = cleaned
		}
		return out, nil
	default:
		return val, nil
	}
}

func looksLikeBase64(s string) bool {
	sample := s
	if len(sample) > 512 {
		sample = sample[:512]
	}
	for i := 0; i < len(sample); i++ {
		ch := sample[i]
		ok := (ch >= 'A' && ch <= 'Z') || (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') || ch == '+' || ch == '/' || ch == '=' || ch == '\n' || ch == '\r'
		if !ok {
			return false
		}
	}
	return true
}

func cloneMapShallow(src Object) Object {
	if src == nil {
		return nil
	}
	out := make(Object, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

func (c *exportCollector) collectProjection(threadID string, projection Object) (Object, error) {
	// 1) Message attachments across messages[] and turnItems[].
	for _, raw := range arr(projection["messages"]) {
		msg := obj(raw)
		for _, rawAtt := range arr(msg["attachments"]) {
			if att := obj(rawAtt); att != nil {
				if _, err := c.collectMessageAttachment(threadID, text(msg["id"]), att); err != nil {
					return nil, err
				}
			}
		}
	}
	rawItems := arr(projection["turnItems"])
	viewerItems := make([]any, 0, len(rawItems))
	for _, raw := range rawItems {
		it := obj(raw)
		if it == nil {
			continue
		}
		itemID := text(it["id"])
		itemType := text(it["type"])
		vItem := cloneMapShallow(it)
		if atts := arr(it["attachments"]); len(atts) > 0 {
			resolvedAtts := make([]any, 0, len(atts))
			for _, rawAtt := range atts {
				att := obj(rawAtt)
				if att == nil {
					continue
				}
				entry, err := c.collectMessageAttachment(threadID, itemID, att)
				if err != nil {
					return nil, err
				}
				ra := cloneMapShallow(att)
				if entry.ZipPath != "" {
					ra["zipPath"] = entry.ZipPath
				}
				if entry.Missing {
					ra["missing"] = true
				}
				resolvedAtts = append(resolvedAtts, ra)
			}
			vItem["attachments"] = resolvedAtts
		}
		if itemType == "dynamic_tool" {
			imgIdx := 0
			cleanedOut, err := c.sanitizeToolOutputForDisplay(threadID, itemID, it["output"], 0, &imgIdx, true)
			if err != nil {
				return nil, err
			}
			vItem["output"] = cleanedOut
			// Also scrub giant base64 strings if present in input.
			dummy := 0
			cleanedIn, err := c.sanitizeToolOutputForDisplay(threadID, itemID, it["input"], 0, &dummy, false)
			if err != nil {
				return nil, err
			}
			vItem["input"] = cleanedIn
			if imgs := c.itemImages[threadID+"\x00"+itemID]; len(imgs) > 0 {
				vItem["exportedImages"] = imgs
			}
		}
		viewerItems = append(viewerItems, vItem)
	}

	// Build viewer-safe messages with zipPath/missing populated.
	rawMsgs := arr(projection["messages"])
	viewerMsgs := make([]any, 0, len(rawMsgs))
	for _, raw := range rawMsgs {
		msg := obj(raw)
		if msg == nil {
			continue
		}
		vm := cloneMapShallow(msg)
		if atts := arr(msg["attachments"]); len(atts) > 0 {
			resolved := make([]any, 0, len(atts))
			for _, rawAtt := range atts {
				att := obj(rawAtt)
				if att == nil {
					continue
				}
				ra := cloneMapShallow(att)
				if entry, ok := c.msgAttByID[text(att["id"])]; ok {
					if entry.ZipPath != "" {
						ra["zipPath"] = entry.ZipPath
					}
					if entry.Missing {
						ra["missing"] = true
					}
				}
				resolved = append(resolved, ra)
			}
			vm["attachments"] = resolved
		}
		viewerMsgs = append(viewerMsgs, vm)
	}

	return Object{
		"thread":          projection["thread"],
		"updatedAt":       projection["updatedAt"],
		"messages":        viewerMsgs,
		"turnItems":       viewerItems,
		"runs":            projection["runs"],
		"plans":           projection["plans"],
		"checkpoints":     projection["checkpoints"],
		"subagents":       projection["subagents"],
		"contextHandoffs": projection["contextHandoffs"],
	}, nil
}

func sortTurnItems(items []any) []Object {
	out := make([]Object, 0, len(items))
	for _, raw := range items {
		if it := obj(raw); it != nil {
			out = append(out, it)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		oi, oj := number(out[i]["ordinal"]), number(out[j]["ordinal"])
		if oi != oj && oi != 0 && oj != 0 {
			return oi < oj
		}
		ti, tj := text(out[i]["startedAt"]), text(out[j]["startedAt"])
		if ti == "" {
			ti = text(out[i]["updatedAt"])
		}
		if tj == "" {
			tj = text(out[j]["updatedAt"])
		}
		if ti != tj && ti != "" && tj != "" {
			return ti < tj
		}
		return oi < oj
	})
	return out
}

func formatJSONPretty(v any) string {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

func renderAttachmentMarkdown(att Object, msgAttByID map[string]exportAttachment) string {
	name := text(att["name"])
	if name == "" {
		name = text(att["id"])
	}
	zipPath := text(att["zipPath"])
	missing := att["missing"] == true
	if zipPath == "" {
		if entry, ok := msgAttByID[text(att["id"])]; ok {
			zipPath = entry.ZipPath
			missing = entry.Missing
		}
	}
	if missing || zipPath == "" {
		return fmt.Sprintf("- *(missing attachment: %s)*\n", name)
	}
	mt := strings.ToLower(text(att["mimeType"]))
	if text(att["type"]) == "image" || strings.HasPrefix(mt, "image/") {
		return fmt.Sprintf("![%s](%s)\n", name, zipPath)
	}
	return fmt.Sprintf("- [%s](%s)\n", name, zipPath)
}

func renderThreadMarkdown(b *strings.Builder, headingPrefix string, viewerProj Object, msgAttByID map[string]exportAttachment, toolImages map[string][]exportImageRef, threadID string) {
	items := sortTurnItems(arr(viewerProj["turnItems"]))
	coveredMsgIDs := map[string]bool{}
	for _, it := range items {
		if mid := text(it["messageId"]); mid != "" {
			coveredMsgIDs[mid] = true
		}
	}
	for _, it := range items {
		typ := text(it["type"])
		ts := text(it["startedAt"])
		if ts == "" {
			ts = text(it["completedAt"])
		}
		if ts == "" {
			ts = text(it["updatedAt"])
		}
		suffix := ""
		if ts != "" {
			suffix = " · " + ts
		}
		switch typ {
		case "user_message":
			fmt.Fprintf(b, "%s User%s\n\n", headingPrefix, suffix)
			if t := text(it["text"]); t != "" {
				b.WriteString(t)
				b.WriteString("\n\n")
			}
			for _, rawAtt := range arr(it["attachments"]) {
				if att := obj(rawAtt); att != nil {
					b.WriteString(renderAttachmentMarkdown(att, msgAttByID))
				}
			}
			if len(arr(it["attachments"])) > 0 {
				b.WriteString("\n")
			}
		case "assistant_message":
			fmt.Fprintf(b, "%s Assistant%s\n\n", headingPrefix, suffix)
			if t := text(it["text"]); t != "" {
				b.WriteString(t)
				b.WriteString("\n\n")
			}
		case "reasoning":
			fmt.Fprintf(b, "%s Thinking%s\n\n", headingPrefix, suffix)
			if t := text(it["text"]); t != "" {
				b.WriteString("<details><summary>Reasoning</summary>\n\n")
				b.WriteString(t)
				b.WriteString("\n\n</details>\n\n")
			}
		case "dynamic_tool":
			name := text(it["toolName"])
			if name == "" {
				name = text(it["title"])
			}
			if name == "" {
				name = "tool"
			}
			status := text(it["status"])
			if status != "" {
				fmt.Fprintf(b, "%s Tool: %s (%s)%s\n\n", headingPrefix, name, status, suffix)
			} else {
				fmt.Fprintf(b, "%s Tool: %s%s\n\n", headingPrefix, name, suffix)
			}
			if it["input"] != nil {
				b.WriteString("Input:\n\n```json\n")
				b.WriteString(formatJSONPretty(it["input"]))
				b.WriteString("\n```\n\n")
			}
			if it["output"] != nil {
				b.WriteString("Output:\n\n```json\n")
				b.WriteString(formatJSONPretty(it["output"]))
				b.WriteString("\n```\n\n")
			}
			if imgs := toolImages[threadID+"\x00"+text(it["id"])]; len(imgs) > 0 {
				for _, img := range imgs {
					fmt.Fprintf(b, "![%s](%s)\n", img.Name, img.ZipPath)
				}
				b.WriteString("\n")
			}
		case "command_execution":
			exitInfo := ""
			if it["exitCode"] != nil {
				exitInfo = fmt.Sprintf(" (exit %d)", number(it["exitCode"]))
			}
			fmt.Fprintf(b, "%s Command%s%s\n\n", headingPrefix, exitInfo, suffix)
			if in := text(it["input"]); in != "" {
				b.WriteString("```sh\n" + in + "\n```\n\n")
			}
			if out := text(it["output"]); out != "" {
				b.WriteString("```\n" + out + "\n```\n\n")
			}
		case "file_change":
			label := text(it["fileName"])
			if label == "" {
				label = "file change"
			}
			fmt.Fprintf(b, "%s File Change: %s%s\n\n", headingPrefix, label, suffix)
			if d := text(it["diffStr"]); d != "" {
				b.WriteString("```diff\n" + d + "\n```\n\n")
			}
		case "web_search":
			fmt.Fprintf(b, "%s Web Search%s\n\n", headingPrefix, suffix)
			b.WriteString("```json\n" + formatJSONPretty(it) + "\n```\n\n")
		case "subagent":
			title := text(it["title"])
			if title == "" {
				title = text(it["subagentId"])
			}
			if title == "" {
				title = "subagent"
			}
			fmt.Fprintf(b, "%s Subagent: %s (%s)%s\n\n", headingPrefix, title, text(it["status"]), suffix)
			if p := text(it["prompt"]); p != "" {
				b.WriteString("Prompt:\n\n" + p + "\n\n")
			}
			if steps := arr(it["activitySteps"]); len(steps) > 0 {
				b.WriteString("Activity:\n")
				for _, rs := range steps {
					step := obj(rs)
					fmt.Fprintf(b, "- [%s] %s\n", text(step["status"]), text(step["label"]))
				}
				b.WriteString("\n")
			}
			if res := it["result"]; res != nil {
				b.WriteString("Result:\n\n```json\n" + formatJSONPretty(res) + "\n```\n\n")
			}
			if childID := text(it["childThreadId"]); childID != "" {
				fmt.Fprintf(b, "Child thread: `%s`\n\n", childID)
			}
		case "handoff":
			fmt.Fprintf(b, "%s Handoff%s\n\n", headingPrefix, suffix)
			fmt.Fprintf(b, "- Strategy: `%s`\n- To: `%s` / `%s`\n\n", text(it["strategy"]), text(it["toProviderInstanceId"]), text(it["toModel"]))
		case "checkpoint":
			fmt.Fprintf(b, "%s Checkpoint: %s%s\n\n", headingPrefix, text(it["checkpointId"]), suffix)
		case "approval_request", "user_input_request":
			fmt.Fprintf(b, "%s %s%s\n\n", headingPrefix, typ, suffix)
			if p := text(it["prompt"]); p != "" {
				b.WriteString(p + "\n\n")
			}
			if qs := it["questions"]; qs != nil {
				b.WriteString("```json\n" + formatJSONPretty(qs) + "\n```\n\n")
			}
		case "system_notice", "error", "notification", "run_interrupt_request", "run_interrupt_result":
			fmt.Fprintf(b, "%s %s%s\n\n", headingPrefix, typ, suffix)
			if msg := text(it["message"]); msg != "" {
				b.WriteString(msg + "\n\n")
			} else if f := obj(it["failure"]); f != nil && text(f["message"]) != "" {
				b.WriteString(text(f["message"]) + "\n\n")
			} else {
				b.WriteString("```json\n" + formatJSONPretty(it) + "\n```\n\n")
			}
		default:
			if typ == "" {
				typ = "event"
			}
			fmt.Fprintf(b, "%s %s%s\n\n", headingPrefix, typ, suffix)
			b.WriteString("```json\n" + formatJSONPretty(it) + "\n```\n\n")
		}
	}

	// Include any messages not referenced by turnItems.
	var orphans []Object
	for _, raw := range arr(viewerProj["messages"]) {
		m := obj(raw)
		if m != nil && !coveredMsgIDs[text(m["id"])] {
			orphans = append(orphans, m)
		}
	}
	if len(orphans) > 0 {
		fmt.Fprintf(b, "%s Additional Messages\n\n", headingPrefix)
		for _, m := range orphans {
			role := text(m["role"])
			if role == "" {
				role = "message"
			}
			fmt.Fprintf(b, "**%s** · %s\n\n%s\n\n", role, text(m["createdAt"]), text(m["text"]))
			for _, rawAtt := range arr(m["attachments"]) {
				if att := obj(rawAtt); att != nil {
					b.WriteString(renderAttachmentMarkdown(att, msgAttByID))
				}
			}
			if len(arr(m["attachments"])) > 0 {
				b.WriteString("\n")
			}
		}
	}

	if plans := arr(viewerProj["plans"]); len(plans) > 0 {
		fmt.Fprintf(b, "%s Plans\n\n", headingPrefix)
		for _, raw := range plans {
			b.WriteString("```json\n" + formatJSONPretty(raw) + "\n```\n\n")
		}
	}
}

func buildTranscriptMarkdown(doc exportDoc, viewerMain Object, viewerSubs map[string]Object, msgAttByID map[string]exportAttachment, toolImages map[string][]exportImageRef) []byte {
	var b strings.Builder
	title := doc.Title
	if title == "" {
		title = doc.ThreadID
	}
	fmt.Fprintf(&b, "# %s\n\n", title)
	fmt.Fprintf(&b, "- **Thread ID**: `%s`\n", doc.ThreadID)
	fmt.Fprintf(&b, "- **Exported at**: %s\n", doc.ExportedAt)
	if doc.Project != nil {
		if pt := text(doc.Project["title"]); pt != "" {
			fmt.Fprintf(&b, "- **Project**: %s (`%s`)\n", pt, text(doc.Project["workspaceRoot"]))
		}
	}
	fmt.Fprintf(&b, "- **Stats**: %d messages, %d turn items, %d attachments, %d tool images, %d subagent threads",
		doc.Stats.Messages, doc.Stats.TurnItems, doc.Stats.Attachments, doc.Stats.ToolImages, doc.Stats.SubagentThreads)
	if doc.Stats.MissingAttachments > 0 {
		fmt.Fprintf(&b, ", %d missing attachments", doc.Stats.MissingAttachments)
	}
	b.WriteString("\n\n---\n\n")
	renderThreadMarkdown(&b, "###", viewerMain, msgAttByID, toolImages, doc.ThreadID)

	if len(viewerSubs) > 0 {
		ids := make([]string, 0, len(viewerSubs))
		for id := range viewerSubs {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		b.WriteString("---\n\n## Subagent Transcripts\n\n")
		for _, id := range ids {
			sub := viewerSubs[id]
			subTitle := text(obj(sub["thread"])["title"])
			if subTitle == "" {
				subTitle = id
			}
			fmt.Fprintf(&b, "### Subagent: %s (`%s`)\n\n", subTitle, id)
			renderThreadMarkdown(&b, "####", sub, msgAttByID, toolImages, id)
		}
	}
	return []byte(b.String())
}

func buildOfflineViewerHTML(doc exportDoc, viewerMain Object, viewerSubs map[string]Object) ([]byte, error) {
	payload := Object{
		"exportVersion":   doc.ExportVersion,
		"exportedAt":      doc.ExportedAt,
		"threadId":        doc.ThreadID,
		"title":           doc.Title,
		"project":         doc.Project,
		"stats":           doc.Stats,
		"projection":      viewerMain,
		"subagentThreads": viewerSubs,
		"attachments":     doc.Attachments,
	}
	rawJSON, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	// Prevent any embedded "</script>" sequence from terminating the inline data tag.
	safeJSON := strings.ReplaceAll(string(rawJSON), "</", `<\/`)
	safeJSON = strings.ReplaceAll(safeJSON, "\u2028", `\u2028`)
	safeJSON = strings.ReplaceAll(safeJSON, "\u2029", `\u2029`)

	title := doc.Title
	if title == "" {
		title = doc.ThreadID
	}
	escapedTitle := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;").Replace(title)

	html := strings.Replace(offlineViewerTemplate, "{{TITLE}}", escapedTitle, 1)
	html = strings.Replace(html, "{{DATA_JSON}}", safeJSON, 1)
	return []byte(html), nil
}

func (s *Service) buildThreadExport(ctx context.Context, threadID string) (string, string, error) {
	threadID = strings.TrimSpace(threadID)
	if threadID == "" || s.cfg.Engine == nil {
		return "", "", store.ErrNotFound
	}
	snap, err := s.cfg.Engine.GetThread(ctx, threadID)
	if err != nil {
		return "", "", err
	}
	mainProj := obj(snap["projection"])
	if mainProj == nil {
		return "", "", store.ErrNotFound
	}
	threadObj := obj(mainProj["thread"])
	title := text(threadObj["title"])
	project := s.exportProject(ctx, text(threadObj["projectId"]))

	// Recursively load linked subagent child threads.
	subThreads := map[string]Object{}
	visited := map[string]bool{threadID: true}
	type queueItem struct {
		id    string
		depth int
	}
	queue := []queueItem{}
	for _, cid := range s.collectChildThreadIDs(mainProj) {
		if !visited[cid] {
			visited[cid] = true
			queue = append(queue, queueItem{id: cid, depth: 1})
		}
	}
	for len(queue) > 0 && len(subThreads) < maxExportSubagentThreads {
		curr := queue[0]
		queue = queue[1:]
		childSnap, err := s.cfg.Engine.GetThread(ctx, curr.id)
		if err != nil {
			continue
		}
		childProj := obj(childSnap["projection"])
		if childProj == nil {
			continue
		}
		subThreads[curr.id] = childProj
		if curr.depth < maxExportSubagentDepth {
			for _, cid := range s.collectChildThreadIDs(childProj) {
				if !visited[cid] {
					visited[cid] = true
					queue = append(queue, queueItem{id: cid, depth: curr.depth + 1})
				}
			}
		}
	}

	exportsDir := filepath.Join(s.cfg.BaseDir, "userdata", "exports")
	if err := os.MkdirAll(exportsDir, 0700); err != nil {
		return "", "", err
	}
	s.sweepOldExports(exportsDir)

	exportID := UUID()
	finalPath := filepath.Join(exportsDir, "export-"+exportID+".zip")
	partPath := finalPath + ".part"
	f, err := os.OpenFile(partPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", "", err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = f.Close()
			_ = os.Remove(partPath)
		}
	}()

	zw := zip.NewWriter(f)
	collector := newExportCollector(s, zw)

	viewerMain, err := collector.collectProjection(threadID, mainProj)
	if err != nil {
		return "", "", err
	}
	viewerSubs := map[string]Object{}
	subIDs := make([]string, 0, len(subThreads))
	for id := range subThreads {
		subIDs = append(subIDs, id)
	}
	sort.Strings(subIDs)
	for _, cid := range subIDs {
		vs, err := collector.collectProjection(cid, subThreads[cid])
		if err != nil {
			return "", "", err
		}
		viewerSubs[cid] = vs
	}

	stats := exportStats{
		Messages:           len(arr(mainProj["messages"])),
		TurnItems:          len(arr(mainProj["turnItems"])),
		Runs:               len(arr(mainProj["runs"])),
		Subagents:          len(arr(mainProj["subagents"])),
		SubagentThreads:    len(subThreads),
		Attachments:        len(collector.msgAttByID),
		ToolImages:         collector.toolImgCount,
		MissingAttachments: collector.missingAttCount,
	}
	doc := exportDoc{
		ExportVersion:   1,
		ExportedAt:      s.now().UTC().Format(time.RFC3339),
		ThreadID:        threadID,
		Title:           title,
		Project:         project,
		Stats:           stats,
		Projection:      mainProj,
		SubagentThreads: subThreads,
		Attachments:     collector.attachments,
	}

	threadJSON, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return "", "", err
	}
	if err := writeZipBytes(zw, "thread.json", threadJSON); err != nil {
		return "", "", err
	}
	transcriptMD := buildTranscriptMarkdown(doc, viewerMain, viewerSubs, collector.msgAttByID, collector.itemImages)
	if err := writeZipBytes(zw, "transcript.md", transcriptMD); err != nil {
		return "", "", err
	}
	viewerHTML, err := buildOfflineViewerHTML(doc, viewerMain, viewerSubs)
	if err != nil {
		return "", "", err
	}
	if err := writeZipBytes(zw, "index.html", viewerHTML); err != nil {
		return "", "", err
	}
	if err := zw.Close(); err != nil {
		return "", "", err
	}
	if err := f.Sync(); err != nil {
		return "", "", err
	}
	if err := f.Close(); err != nil {
		return "", "", err
	}
	if err := os.Rename(partPath, finalPath); err != nil {
		return "", "", err
	}
	cleanup = false
	return finalPath, exportFileName(title, threadID), nil
}

const offlineViewerTemplate = `<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width,initial-scale=1" />
<title>{{TITLE}} · Thread Export</title>
<style>
:root{color-scheme:light dark;--bg:#f7f7f8;--surface:#ffffff;--surface-2:#f0f1f3;--border:#e2e4e8;--text:#18181b;--muted:#5b606a;--accent:#2563eb;--user-bg:#eff6ff;--user-border:#bfdbfe;--code-bg:#111827;--code-fg:#e5e7eb;--ok:#15803d;--err:#b91c1c;--warn:#b45309;--diff-add:#dcfce7;--diff-del:#fee2e2}
@media (prefers-color-scheme:dark){:root:not([data-theme="light"]){--bg:#0f1115;--surface:#161920;--surface-2:#1f232d;--border:#2b3140;--text:#f1f5f9;--muted:#9aa4b2;--accent:#60a5fa;--user-bg:#172554;--user-border:#1e40af;--code-bg:#0a0c10;--code-fg:#e5e7eb;--diff-add:#052e16;--diff-del:#450a0a}}
:root[data-theme="dark"]{--bg:#0f1115;--surface:#161920;--surface-2:#1f232d;--border:#2b3140;--text:#f1f5f9;--muted:#9aa4b2;--accent:#60a5fa;--user-bg:#172554;--user-border:#1e40af;--code-bg:#0a0c10;--code-fg:#e5e7eb;--diff-add:#052e16;--diff-del:#450a0a}
:root[data-theme="light"]{--bg:#f7f7f8;--surface:#ffffff;--surface-2:#f0f1f3;--border:#e2e4e8;--text:#18181b;--muted:#5b606a;--accent:#2563eb;--user-bg:#eff6ff;--user-border:#bfdbfe;--code-bg:#111827;--code-fg:#e5e7eb;--diff-add:#dcfce7;--diff-del:#fee2e2}
*{box-sizing:border-box}
body{margin:0;background:var(--bg);color:var(--text);font:14px/1.6 -apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,sans-serif}
header{position:sticky;top:0;z-index:20;background:var(--surface);border-bottom:1px solid var(--border);padding:12px 20px}
.head-inner{max-width:960px;margin:0 auto;display:flex;flex-direction:column;gap:10px}
.head-top{display:flex;align-items:center;justify-content:space-between;gap:12px;flex-wrap:wrap}
h1{margin:0;font-size:17px;font-weight:650;word-break:break-word}
.meta{font-size:12px;color:var(--muted);display:flex;flex-wrap:wrap;gap:10px;align-items:center}
.meta a{color:var(--accent);text-decoration:none}
.controls{display:flex;flex-wrap:wrap;gap:8px;align-items:center}
input[type="search"]{flex:1;min-width:180px;padding:6px 10px;border:1px solid var(--border);border-radius:8px;background:var(--bg);color:var(--text);font:inherit;font-size:13px}
button,.chip{border:1px solid var(--border);background:var(--surface);color:var(--text);border-radius:8px;padding:5px 10px;font-size:12px;cursor:pointer}
.chip.active{background:var(--accent);color:#fff;border-color:var(--accent)}
main{max-width:960px;margin:0 auto;padding:20px;display:flex;flex-direction:column;gap:12px}
.card{background:var(--surface);border:1px solid var(--border);border-radius:12px;padding:12px 14px}
.card.user{background:var(--user-bg);border-color:var(--user-border)}
.card.error{border-color:var(--err)}
.card-head{display:flex;align-items:center;justify-content:space-between;gap:10px;font-size:12px;color:var(--muted);margin-bottom:6px;flex-wrap:wrap}
.role{font-weight:600;color:var(--text)}
.badge{padding:1px 7px;border-radius:999px;background:var(--surface-2);color:var(--muted);font-size:11px}
.badge.ok{color:var(--ok)}.badge.err{color:var(--err)}.badge.warn{color:var(--warn)}
details>summary{cursor:pointer;list-style:none;display:flex;align-items:center;gap:8px;font-size:13px;font-weight:500}
details>summary::-webkit-details-marker{display:none}
details>summary::before{content:"▸";color:var(--muted);font-size:11px;transition:transform .12s}
details[open]>summary::before{transform:rotate(90deg)}
.detail-body{margin-top:10px;display:flex;flex-direction:column;gap:8px}
pre{margin:0;padding:10px 12px;border-radius:8px;background:var(--code-bg);color:var(--code-fg);overflow:auto;font:12px/1.5 ui-monospace,SFMono-Regular,Menlo,monospace;white-space:pre-wrap;word-break:break-word}
code{font:12.5px ui-monospace,SFMono-Regular,Menlo,monospace;background:var(--surface-2);padding:1px 5px;border-radius:4px}
pre code{background:none;padding:0;color:inherit}
.code-wrap{position:relative;margin:8px 0}
.copy-btn{position:absolute;top:6px;right:6px;font-size:11px;padding:2px 7px;background:rgba(255,255,255,.12);color:#fff;border:1px solid rgba(255,255,255,.2)}
.prose p{margin:6px 0}.prose h1,.prose h2,.prose h3,.prose h4{margin:12px 0 6px}.prose blockquote{margin:8px 0;padding-left:12px;border-left:3px solid var(--border);color:var(--muted)}
.prose ul,.prose ol{margin:6px 0;padding-left:22px}
.prose table{border-collapse:collapse;width:100%;margin:8px 0;font-size:13px}.prose th,.prose td{border:1px solid var(--border);padding:6px 8px;text-align:left}
.media{display:flex;flex-wrap:wrap;gap:8px;margin-top:8px}
.media img{max-width:280px;max-height:220px;border-radius:8px;border:1px solid var(--border);cursor:zoom-in;object-fit:contain;background:var(--surface-2)}
.media video,.media audio{max-width:100%}
.diff-line-add{background:var(--diff-add);color:var(--text);display:block}
.diff-line-del{background:var(--diff-del);color:var(--text);display:block}
.sub-timeline{margin-top:10px;padding-left:12px;border-left:2px solid var(--border);display:flex;flex-direction:column;gap:8px}
.lightbox{position:fixed;inset:0;background:rgba(0,0,0,.85);display:none;align-items:center;justify-content:center;z-index:100;padding:24px;cursor:zoom-out}
.lightbox.open{display:flex}
.lightbox img{max-width:100%;max-height:100%;border-radius:8px}
.empty{text-align:center;color:var(--muted);padding:32px}
</style>
</head>
<body>
<header>
  <div class="head-inner">
    <div class="head-top">
      <div>
        <h1 id="title"></h1>
        <div class="meta" id="meta"></div>
      </div>
      <div style="display:flex;gap:6px">
        <button id="toggleAllBtn" type="button">展开全部</button>
        <button id="themeBtn" type="button">切换主题</button>
      </div>
    </div>
    <div class="controls">
      <input id="search" type="search" placeholder="搜索消息、工具、代码…" />
      <button class="chip" data-filter="conv">仅对话</button>
      <button class="chip active" data-filter="thinking">思考</button>
      <button class="chip active" data-filter="tools">工具</button>
      <button class="chip active" data-filter="subagents">Subagents</button>
      <button class="chip active" data-filter="system">系统/其他</button>
    </div>
  </div>
</header>
<main id="timeline"></main>
<div class="lightbox" id="lightbox"><img id="lightboxImg" alt="" /></div>
<script id="t3-export-data" type="application/json">{{DATA_JSON}}</script>
<script>
(() => {
  const DATA = JSON.parse(document.getElementById("t3-export-data").textContent);
  const esc = (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
  const safeHref = (url) => {
    const s = String(url ?? "").trim();
    if (/^(https?:|mailto:|attachments\/)/i.test(s)) return esc(s);
    return "#";
  };
  const inlineMd = (raw) => {
    const tokens = [];
    let s = esc(raw).replace(/\x60([^\x60]+)\x60/g, (_, code) => {
      const i = tokens.push("<code>" + code + "</code>") - 1;
      return "\u0000" + i + "\u0000";
    });
    s = s.replace(/!\[([^\]]*)\]\(([^)]+)\)/g, (_, alt, url) => '<img src="' + safeHref(url) + '" alt="' + alt + '" loading="lazy" />');
    s = s.replace(/\[([^\]]+)\]\(([^)]+)\)/g, (_, label, url) => '<a href="' + safeHref(url) + '" target="_blank" rel="noopener noreferrer">' + label + "</a>");
    s = s.replace(/\*\*([^*]+)\*\*/g, "<strong>$1</strong>");
    s = s.replace(/\*([^*]+)\*/g, "<em>$1</em>");
    return s.replace(/\u0000(\d+)\u0000/g, (_, i) => tokens[Number(i)]);
  };
  const renderMd = (text) => {
    const blocks = [];
    const src = String(text ?? "").replace(/\x60\x60\x60([\w+-]*)\n([\s\S]*?)\x60\x60\x60/g, (_, lang, code) => {
      const i = blocks.push('<div class="code-wrap"><button class="copy-btn" type="button">Copy</button><pre><code data-lang="' + esc(lang) + '">' + esc(code) + "</code></pre></div>") - 1;
      return "\n\u0001" + i + "\u0001\n";
    });
    const lines = src.split(/\r?\n/);
    const out = [];
    let listTag = null;
    const closeList = () => { if (listTag) { out.push("</" + listTag + ">"); listTag = null; } };
    for (let i = 0; i < lines.length; i++) {
      const line = lines[i];
      const ph = line.trim().match(/^\u0001(\d+)\u0001$/);
      if (ph) { closeList(); out.push(blocks[Number(ph[1])]); continue; }
      if (!line.trim()) { closeList(); continue; }
      const hm = line.match(/^(#{1,4})\s+(.*)$/);
      if (hm) { closeList(); out.push("<h" + hm[1].length + ">" + inlineMd(hm[2]) + "</h" + hm[1].length + ">"); continue; }
      if (/^>\s?/.test(line)) { closeList(); out.push("<blockquote>" + inlineMd(line.replace(/^>\s?/, "")) + "</blockquote>"); continue; }
      const ul = line.match(/^\s*[-*]\s+(.*)$/);
      if (ul) { if (listTag !== "ul") { closeList(); out.push("<ul>"); listTag = "ul"; } out.push("<li>" + inlineMd(ul[1]) + "</li>"); continue; }
      const ol = line.match(/^\s*\d+\.\s+(.*)$/);
      if (ol) { if (listTag !== "ol") { closeList(); out.push("<ol>"); listTag = "ol"; } out.push("<li>" + inlineMd(ol[1]) + "</li>"); continue; }
      if (line.includes("|") && i + 1 < lines.length && /^\s*\|?[:\-\s|]+\|?\s*$/.test(lines[i + 1])) {
        closeList();
        const rowCells = (r) => r.trim().replace(/^\||\|$/g, "").split("|").map((c) => c.trim());
        const head = rowCells(line);
        let tbl = "<table><thead><tr>" + head.map((c) => "<th>" + inlineMd(c) + "</th>").join("") + "</tr></thead><tbody>";
        i += 2;
        while (i < lines.length && lines[i].includes("|") && lines[i].trim()) {
          tbl += "<tr>" + rowCells(lines[i]).map((c) => "<td>" + inlineMd(c) + "</td>").join("") + "</tr>";
          i++;
        }
        i--;
        out.push(tbl + "</tbody></table>");
        continue;
      }
      closeList();
      out.push("<p>" + inlineMd(line) + "</p>");
    }
    closeList();
    return out.join("");
  };
  const renderDiff = (diff) => {
    return "<pre>" + String(diff ?? "").split(/\r?\n/).map((line) => {
      if (line.startsWith("+") && !line.startsWith("+++")) return '<span class="diff-line-add">' + esc(line) + "</span>";
      if (line.startsWith("-") && !line.startsWith("---")) return '<span class="diff-line-del">' + esc(line) + "</span>";
      return esc(line);
    }).join("\n") + "</pre>";
  };
  const fmtTime = (ts) => ts ? esc(String(ts).replace("T", " ").replace("Z", " UTC").slice(0, 23)) : "";
  const fmtJson = (v) => { try { return JSON.stringify(v, null, 2); } catch { return String(v); } };
  const attMap = new Map();
  for (const a of DATA.attachments || []) { if (a.id && a.source === "message_attachment") attMap.set(a.id, a); }
  const renderAttachments = (atts) => {
    if (!atts || !atts.length) return "";
    return '<div class="media">' + atts.map((a) => {
      const resolved = a.zipPath ? a : attMap.get(a.id) || a;
      const name = esc(resolved.name || resolved.id || "file");
      if (resolved.missing || !resolved.zipPath) return '<span class="badge warn">缺失附件: ' + name + "</span>";
      const mt = String(resolved.mimeType || "").toLowerCase();
      const src = esc(resolved.zipPath);
      if (resolved.type === "image" || mt.startsWith("image/")) return '<img src="' + src + '" alt="' + name + '" title="' + name + '" loading="lazy" />';
      if (mt.startsWith("video/")) return '<video controls src="' + src + '" preload="metadata"></video>';
      if (mt.startsWith("audio/")) return '<audio controls src="' + src + '"></audio>';
      return '<a class="chip" href="' + src + '" download>' + name + "</a>";
    }).join("") + "</div>";
  };
  const sortItems = (items) => [...(items || [])].sort((a, b) => {
    const oa = Number(a.ordinal || 0), ob = Number(b.ordinal || 0);
    if (oa && ob && oa !== ob) return oa - ob;
    const ta = a.startedAt || a.updatedAt || "", tb = b.startedAt || b.updatedAt || "";
    if (ta && tb && ta !== tb) return ta < tb ? -1 : 1;
    return oa - ob;
  });
  const categoryOf = (type) => {
    if (type === "user_message" || type === "assistant_message") return "conv";
    if (type === "reasoning") return "thinking";
    if (type === "dynamic_tool" || type === "command_execution" || type === "file_change" || type === "web_search") return "tools";
    if (type === "subagent") return "subagents";
    return "system";
  };
  const renderItem = (it, expandAll) => {
    const type = it.type || "event";
    const ts = fmtTime(it.startedAt || it.completedAt || it.updatedAt);
    const status = it.status ? '<span class="badge ' + (it.status === "failed" || it.status === "error" ? "err" : it.status === "completed" ? "ok" : "") + '">' + esc(it.status) + "</span>" : "";
    const openAttr = expandAll ? " open" : "";
    if (type === "user_message") {
      return '<section class="card user"><div class="card-head"><span class="role">User</span><span>' + ts + '</span></div><div class="prose">' + renderMd(it.text || "") + "</div>" + renderAttachments(it.attachments) + "</section>";
    }
    if (type === "assistant_message") {
      return '<section class="card"><div class="card-head"><span class="role">Assistant</span><span>' + ts + '</span></div><div class="prose">' + renderMd(it.text || "") + "</div></section>";
    }
    if (type === "reasoning") {
      return '<section class="card"><details' + openAttr + '><summary>Thinking <span class="badge">' + ts + '</span></summary><div class="detail-body prose">' + renderMd(it.text || "") + "</div></details></section>";
    }
    if (type === "dynamic_tool") {
      const imgs = (it.exportedImages || []).map((img) => '<img src="' + esc(img.zipPath) + '" alt="' + esc(img.name) + '" loading="lazy" />').join("");
      return '<section class="card"><details' + openAttr + '><summary>Tool: ' + esc(it.toolName || it.title || "tool") + " " + status + ' <span style="margin-left:auto;color:var(--muted);font-size:11px">' + ts + '</span></summary><div class="detail-body">' +
        (it.input != null ? '<div><div class="meta">Input</div><pre>' + esc(fmtJson(it.input)) + "</pre></div>" : "") +
        (it.output != null ? '<div><div class="meta">Output</div><pre>' + esc(fmtJson(it.output)) + "</pre></div>" : "") +
        (imgs ? '<div class="media">' + imgs + "</div>" : "") +
        "</div></details></section>";
    }
    if (type === "command_execution") {
      return '<section class="card"><details' + openAttr + '><summary>Command' + (it.exitCode != null ? ' <span class="badge">exit ' + esc(it.exitCode) + "</span>" : "") + ' <span style="margin-left:auto;color:var(--muted);font-size:11px">' + ts + '</span></summary><div class="detail-body">' +
        (it.input ? "<pre>" + esc(it.input) + "</pre>" : "") + (it.output ? "<pre>" + esc(it.output) + "</pre>" : "") + "</div></details></section>";
    }
    if (type === "file_change") {
      return '<section class="card"><details' + openAttr + '><summary>File Change: ' + esc(it.fileName || "") + ' <span style="margin-left:auto;color:var(--muted);font-size:11px">' + ts + '</span></summary><div class="detail-body">' + renderDiff(it.diffStr || "") + "</div></details></section>";
    }
    if (type === "subagent") {
      const child = it.childThreadId && DATA.subagentThreads && DATA.subagentThreads[it.childThreadId];
      const steps = (it.activitySteps || []).map((st) => "<li><span class=\"badge\">" + esc(st.status || "") + "</span> " + esc(st.label || "") + "</li>").join("");
      const childHtml = child ? '<div class="sub-timeline"><div class="meta">Child thread: ' + esc(it.childThreadId) + "</div>" + sortItems(child.turnItems).map((ci) => renderItem(ci, false)).join("") + "</div>" : "";
      return '<section class="card"><details' + openAttr + '><summary>Subagent: ' + esc(it.title || it.subagentId || "subagent") + " " + status + ' <span style="margin-left:auto;color:var(--muted);font-size:11px">' + ts + '</span></summary><div class="detail-body">' +
        (it.prompt ? '<div class="prose">' + renderMd(it.prompt) + "</div>" : "") +
        (steps ? "<ul>" + steps + "</ul>" : "") +
        (it.result != null ? "<pre>" + esc(fmtJson(it.result)) + "</pre>" : "") +
        childHtml + "</div></details></section>";
    }
    const isErr = type === "error";
    const summaryText = it.message || (it.failure && it.failure.message) || it.prompt || (type === "handoff" ? (it.strategy + " → " + it.toModel) : type === "checkpoint" ? (it.checkpointId || "") : "");
    return '<section class="card' + (isErr ? " error" : "") + '"><details' + openAttr + '><summary>' + esc(type) + " " + status + (summaryText ? ' <span class="badge">' + esc(String(summaryText).slice(0, 80)) + "</span>" : "") + ' <span style="margin-left:auto;color:var(--muted);font-size:11px">' + ts + '</span></summary><div class="detail-body">' +
      (summaryText ? '<div class="prose">' + renderMd(summaryText) + "</div>" : "") +
      "<pre>" + esc(fmtJson(it)) + "</pre></div></details></section>";
  };

  document.getElementById("title").textContent = DATA.title || DATA.threadId;
  const st = DATA.stats || {};
  const metaParts = [
    "ID: " + esc(DATA.threadId),
    "导出: " + fmtTime(DATA.exportedAt),
    DATA.project && DATA.project.title ? "项目: " + esc(DATA.project.title) : "",
    (st.messages || 0) + " 消息 · " + (st.turnItems || 0) + " 记录 · " + (st.attachments || 0) + " 附件 · " + (st.toolImages || 0) + " 工具图片" + (st.subagentThreads ? " · " + st.subagentThreads + " 子会话" : "") + (st.missingAttachments ? " · " + st.missingAttachments + " 缺失" : ""),
    '<a href="transcript.md" target="_blank">transcript.md</a>',
    '<a href="thread.json" target="_blank">thread.json</a>',
  ].filter(Boolean);
  document.getElementById("meta").innerHTML = metaParts.map((p) => "<span>" + p + "</span>").join("");

  const state = { query: "", filters: new Set(["conv", "thinking", "tools", "subagents", "system"]), expandAll: false };
  const timeline = document.getElementById("timeline");
  const allItems = sortItems(DATA.projection && DATA.projection.turnItems);
  const coveredMsgIds = new Set(allItems.map((it) => it.messageId).filter(Boolean));
  const orphanMsgs = ((DATA.projection && DATA.projection.messages) || [])
    .filter((m) => m.id && !coveredMsgIds.has(m.id))
    .map((m) => ({ ...m, type: m.role === "assistant" ? "assistant_message" : "user_message", startedAt: m.createdAt }));
  const merged = orphanMsgs.length ? sortItems(allItems.concat(orphanMsgs)) : allItems;

  const render = () => {
    const q = state.query.trim().toLowerCase();
    const visible = merged.filter((it) => {
      if (!state.filters.has(categoryOf(it.type))) return false;
      if (!q) return true;
      return JSON.stringify(it).toLowerCase().includes(q);
    });
    timeline.innerHTML = visible.length ? visible.map((it) => renderItem(it, state.expandAll)).join("") : '<div class="empty">没有匹配的记录</div>';
  };
  render();

  document.getElementById("search").addEventListener("input", (e) => { state.query = e.target.value; render(); });
  document.querySelectorAll(".chip[data-filter]").forEach((btn) => {
    btn.addEventListener("click", () => {
      const f = btn.dataset.filter;
      if (f === "conv") {
        state.filters = new Set(["conv"]);
      } else {
        state.filters.add("conv");
        if (state.filters.has(f)) state.filters.delete(f); else state.filters.add(f);
      }
      document.querySelectorAll(".chip[data-filter]").forEach((b) => {
        const bf = b.dataset.filter;
        b.classList.toggle("active", bf === "conv" ? state.filters.size === 1 && state.filters.has("conv") : state.filters.has(bf));
      });
      render();
    });
  });
  document.getElementById("toggleAllBtn").addEventListener("click", (e) => {
    state.expandAll = !state.expandAll;
    e.target.textContent = state.expandAll ? "折叠全部" : "展开全部";
    render();
  });
  document.getElementById("themeBtn").addEventListener("click", () => {
    const root = document.documentElement;
    const isDark = root.dataset.theme ? root.dataset.theme === "dark" : matchMedia("(prefers-color-scheme: dark)").matches;
    root.dataset.theme = isDark ? "light" : "dark";
  });
  const lightbox = document.getElementById("lightbox");
  const lightboxImg = document.getElementById("lightboxImg");
  timeline.addEventListener("click", (e) => {
    const btn = e.target.closest(".copy-btn");
    if (btn) {
      const code = btn.parentElement.querySelector("code");
      if (code && navigator.clipboard) {
        navigator.clipboard.writeText(code.textContent).then(() => { btn.textContent = "Copied"; setTimeout(() => { btn.textContent = "Copy"; }, 1200); });
      }
      return;
    }
    if (e.target.tagName === "IMG" && e.target.getAttribute("src")) {
      lightboxImg.src = e.target.getAttribute("src");
      lightbox.classList.add("open");
    }
  });
  lightbox.addEventListener("click", () => { lightbox.classList.remove("open"); lightboxImg.src = ""; });
})();
</script>
</body>
</html>`
