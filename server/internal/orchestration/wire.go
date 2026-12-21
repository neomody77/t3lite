package orchestration

import (
	"encoding/json"
	"math"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"t3lite.local/server/internal/provider/drivers"
)

const (
	MaxWireCheckpointFiles = 200
	MaxDetailStringBytes   = 32_768
	MaxDynamicValueBytes   = 16_384
	MaxOnDemandBytes       = 256 * 1024
	TruncationMarker       = "\n… output truncated for transport"

	maxParsedToolBytes    = 16_384
	maxMetadataToolBytes  = 8_192
	maxToolIDLength       = 256
	maxToolThreads        = 100
	maxToolContentBlocks  = 32
	maxToolEnvelopeDepth  = 4
	maxToolEnvelopeNodes  = 128
	sendToUserMaxLength   = 4_000
	htmlRenderMaxTitleLen = 200
	htmlRenderMinHeight   = 80
	htmlRenderMaxHeight   = 2000
	maxMeasuredHeights    = 24
	mcpAppOutputKey       = "t3McpApp"
	mcpAppResourceScheme  = "ui://"
	maxMcpDomains         = 32
	maxMcpDomainLength    = 256
	maxMcpNameLength      = 256
	maxMcpResourceURILen  = 4096
	maxToolOutputImages   = 8
	maxImageBase64Len     = ((50*1024*1024 + 2) / 3) * 4
)

var (
	failureHintRe    = regexp.MustCompile(`(?i)enoent|no such|no files found|not found|commandnotfound|not recognized|cannot (?:find path|be found)|exit`)
	failureDirectRe  = regexp.MustCompile(`(?i)file not found|no files found|enoent|no such file|commandnotfoundexception|command not found|is not recognized as the name of a cmdlet|a parameter cannot be found that matches parameter name`)
	cannotFindPathRe = regexp.MustCompile(`(?i)cannot find path`)
	doesNotExistRe   = regexp.MustCompile(`(?i)because it does not exist`)
	notRecognizedRe  = regexp.MustCompile(`(?i)is not recognized`)
	theTermRe        = regexp.MustCompile(`(?i)the term '`)
	exitedCodeRe     = regexp.MustCompile(`(?i)exit(?:ed)? with exit code\s+[1-9]\d*`)
	exitCodeRe       = regexp.MustCompile(`(?i)exit code\s*[:\s]\s*[1-9]\d*\b`)
	mcpDomainRe      = regexp.MustCompile(`(?i)^(?:https?|wss?):\/\/(?:\*\.)?[a-z0-9-]+(?:\.[a-z0-9-]+)*(?::\d{1,5})?$`)
)

func shallowCloneObject(src Object) Object {
	if src == nil {
		return Object{}
	}
	dst := make(Object, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func cloneAny(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(Object, len(x))
		for k, val := range x {
			out[k] = cloneAny(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = cloneAny(val)
		}
		return out
	case []Object:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = cloneAny(val)
		}
		return out
	default:
		return v
	}
}

func utf16Units(s string) int {
	return len(utf16.Encode([]rune(s)))
}

func truncateDetail(value string, maxBytes int) string {
	if len(value) <= maxBytes {
		return value
	}
	budget := maxBytes - len(TruncationMarker)
	if budget < 0 {
		budget = 0
	}
	cut := budget
	if cut > len(value) {
		cut = len(value)
	}
	for cut > 0 && !utf8.RuneStart(value[cut]) {
		cut--
	}
	if cut > 0 {
		r, size := utf8.DecodeRuneInString(value[cut:])
		if r == utf8.RuneError && size == 1 {
			// Should not happen since we stopped at RuneStart, keep safe boundary.
		} else if cut+size > budget {
			// Rune extends past budget, cut before it.
		}
	}
	prefix := value[:cut]
	// Ensure valid UTF-8 prefix does not end with a partial rune.
	for len(prefix) > 0 {
		r, size := utf8.DecodeLastRuneInString(prefix)
		if r == utf8.RuneError && size == 1 {
			prefix = prefix[:len(prefix)-1]
			continue
		}
		break
	}
	prefix = strings.TrimSuffix(prefix, "\uFFFD")
	return prefix + TruncationMarker
}

func jsonByteLength(v any) int {
	raw, err := json.Marshal(v)
	if err != nil {
		return 0
	}
	return len(raw)
}

func summarizeDynamicValue(value any) any {
	var serialized string
	if s, ok := value.(string); ok && utf16Units(s) > MaxDynamicValueBytes {
		serialized = s
	} else {
		raw, err := json.Marshal(value)
		if err != nil {
			serialized = "Unserializable tool output"
		} else if len(raw) <= MaxDynamicValueBytes {
			return value
		} else if s, ok := value.(string); ok {
			serialized = s
		} else {
			serialized = string(raw)
		}
	}

	started := false
	pendingSpace := false
	var b strings.Builder
	units := 0
	for _, r := range serialized {
		if !started {
			if unicode.IsSpace(r) {
				continue
			}
			started = true
		}
		if r == '\n' {
			break
		}
		if unicode.IsSpace(r) {
			pendingSpace = true
			continue
		}
		if pendingSpace {
			b.WriteByte(' ')
			units++
			pendingSpace = false
		}
		b.WriteRune(r)
		if r > 0xFFFF {
			units += 2
		} else {
			units++
		}
		if units > 160 {
			break
		}
	}
	if !started {
		return Object{"summary": "Large tool output", "truncated": true}
	}
	firstLine := b.String()
	if units <= 160 {
		return Object{"summary": firstLine, "truncated": true}
	}
	clipped := clipUTF16Safe(firstLine, 159)
	clipped = strings.TrimRightFunc(clipped, unicode.IsSpace)
	return Object{"summary": clipped + "…", "truncated": true}
}

func clipUTF16Safe(s string, maxUnits int) string {
	units := 0
	for i, r := range s {
		cost := 1
		if r > 0xFFFF {
			cost = 2
		}
		if units+cost > maxUnits {
			return s[:i]
		}
		units += cost
	}
	return s
}

func hasDynamicValue(value any) bool {
	if value == nil {
		return false
	}
	switch v := value.(type) {
	case string:
		return strings.TrimSpace(v) != ""
	case []any:
		return len(v) > 0
	case []Object:
		return len(v) > 0
	case map[string]any:
		return len(v) > 0
	default:
		return true
	}
}

type toolResultReadBudget struct {
	remainingBytes int
	remainingNodes int
	exceeded       bool
}

type toolResultEnvelope struct {
	data   Object
	failed bool
}

func readToolResultEnvelope(value any, budget *toolResultReadBudget, depth int) toolResultEnvelope {
	nodes := budget.remainingNodes
	budget.remainingNodes--
	if depth > maxToolEnvelopeDepth || nodes <= 0 {
		budget.exceeded = true
		return toolResultEnvelope{}
	}
	if value == nil {
		return toolResultEnvelope{}
	}
	switch v := value.(type) {
	case string:
		if utf16Units(v) > budget.remainingBytes || len(v) > budget.remainingBytes {
			budget.exceeded = true
			return toolResultEnvelope{}
		}
		budget.remainingBytes -= len(v)
		var parsed any
		if err := json.Unmarshal([]byte(v), &parsed); err != nil {
			return toolResultEnvelope{}
		}
		return readToolResultEnvelope(parsed, budget, depth+1)
	case []any:
		if len(v) > maxToolContentBlocks {
			budget.exceeded = true
			return toolResultEnvelope{}
		}
		var data Object
		failed := false
		for _, block := range v {
			var inner any
			if m, ok := block.(map[string]any); ok {
				textVal := m["text"]
				if textMap, ok := textVal.(map[string]any); ok {
					if nested, exists := textMap["text"]; exists {
						inner = nested
					} else {
						inner = textMap
					}
				} else {
					inner = textVal
				}
			}
			res := readToolResultEnvelope(inner, budget, depth+1)
			if data == nil && res.data != nil {
				data = res.data
			}
			if res.failed {
				failed = true
			}
			if budget.exceeded {
				break
			}
		}
		return toolResultEnvelope{data: data, failed: failed}
	case map[string]any:
		failed := v["isError"] == true ||
			v["is_error"] == true ||
			v["_tag"] == "OrchestratorMcpFailure" ||
			v["error"] != nil
		var content any
		hasContent := false
		if sc, ok := v["structuredContent"]; ok && sc != nil {
			content = sc
			hasContent = true
		} else if c, ok := v["content"]; ok && c != nil {
			content = c
			hasContent = true
		} else if term, ok := v["output"].(string); ok {
			const marker = "\nCommand output:\n"
			if idx := strings.Index(term, marker); idx >= 0 {
				content = term[idx+len(marker):]
				hasContent = true
			}
		}
		if hasContent {
			nested := readToolResultEnvelope(content, budget, depth+1)
			return toolResultEnvelope{data: nested.data, failed: failed || nested.failed}
		}
		return toolResultEnvelope{data: v, failed: failed}
	default:
		return toolResultEnvelope{}
	}
}

func boundedToolID(value any) (string, bool) {
	s, ok := value.(string)
	if !ok || utf16Units(s) > maxToolIDLength || strings.TrimSpace(s) == "" {
		return "", false
	}
	return s, true
}

func finiteNumber(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, !math.IsNaN(n) && !math.IsInf(n, 0)
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	default:
		return 0, false
	}
}

func safeInteger(v any) (int64, bool) {
	switch n := v.(type) {
	case int:
		return int64(n), true
	case int64:
		return n, true
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) || math.Trunc(n) != n {
			return 0, false
		}
		if math.Abs(n) > 9007199254740991 {
			return 0, false
		}
		return int64(n), true
	default:
		return 0, false
	}
}

func clampHtmlRenderHeight(h float64) int {
	r := int(math.Round(h))
	if r < htmlRenderMinHeight {
		return htmlRenderMinHeight
	}
	if r > htmlRenderMaxHeight {
		return htmlRenderMaxHeight
	}
	return r
}

func readHtmlRenderReference(value any) Object {
	m, ok := value.(map[string]any)
	if !ok || m == nil {
		return nil
	}
	attID, ok1 := m["attachmentId"].(string)
	title, ok2 := m["title"].(string)
	height, ok3 := finiteNumber(m["height"])
	if !ok1 || !ok2 || !ok3 || attID == "" || utf16Units(attID) > 256 {
		return nil
	}
	trimmedTitle := clipUTF16Safe(strings.TrimSpace(title), htmlRenderMaxTitleLen)
	if trimmedTitle == "" {
		trimmedTitle = "HTML"
	}
	out := Object{
		"attachmentId": attID,
		"title":        trimmedTitle,
		"height":       clampHtmlRenderHeight(height),
	}
	if rawHeights, ok := m["heights"].([]any); ok && len(rawHeights) > 0 && len(rawHeights) <= maxMeasuredHeights {
		type pair struct {
			w int
			h int
		}
		pairs := make([]pair, 0, len(rawHeights))
		valid := true
		for _, entry := range rawHeights {
			arr, ok := entry.([]any)
			if !ok || len(arr) != 2 {
				valid = false
				break
			}
			w, okW := safeInteger(arr[0])
			h, okH := finiteNumber(arr[1])
			if !okW || !okH || w < 1 || w > 10_000 {
				valid = false
				break
			}
			pairs = append(pairs, pair{w: int(w), h: clampHtmlRenderHeight(h)})
		}
		if valid {
			sort.Slice(pairs, func(i, j int) bool { return pairs[i].w < pairs[j].w })
			encoded := make([]any, len(pairs))
			for i, p := range pairs {
				encoded[i] = []any{p.w, p.h}
			}
			out["heights"] = encoded
		}
	}
	return out
}

func readMcpAppReference(value any) Object {
	m, ok := value.(map[string]any)
	if !ok || m == nil {
		return nil
	}
	boundedName := func(v any) (string, bool) {
		s, ok := v.(string)
		return s, ok && strings.TrimSpace(s) != "" && utf16Units(s) <= maxMcpNameLength
	}
	attID, ok1 := boundedName(m["attachmentId"])
	server, ok2 := boundedName(m["server"])
	tool, ok3 := boundedName(m["tool"])
	uri, ok4 := m["resourceUri"].(string)
	if !ok1 || !ok2 || !ok3 || !ok4 || utf16Units(uri) > maxMcpResourceURILen || !strings.HasPrefix(uri, mcpAppResourceScheme) {
		return nil
	}
	out := Object{
		"attachmentId": attID,
		"server":       server,
		"tool":         tool,
		"resourceUri":  uri,
	}
	if rawCsp, ok := m["csp"].(map[string]any); ok && rawCsp != nil {
		csp := Object{}
		for _, key := range []string{"connectDomains", "resourceDomains", "frameDomains", "baseUriDomains"} {
			if rawDomains, ok := rawCsp[key].([]any); ok {
				domains := make([]any, 0, len(rawDomains))
				for _, d := range rawDomains {
					if s, ok := d.(string); ok && utf16Units(s) <= maxMcpDomainLength && mcpDomainRe.MatchString(s) {
						domains = append(domains, s)
						if len(domains) >= maxMcpDomains {
							break
						}
					}
				}
				if len(domains) > 0 {
					csp[key] = domains
				}
			}
		}
		if len(csp) > 0 {
			out["csp"] = csp
		}
	}
	if rawPerms, ok := m["permissions"].(map[string]any); ok && rawPerms != nil {
		perms := Object{}
		for _, key := range []string{"camera", "microphone", "geolocation", "clipboardWrite"} {
			if sub, ok := rawPerms[key].(map[string]any); ok && sub != nil {
				perms[key] = Object{}
			}
		}
		if len(perms) > 0 {
			out["permissions"] = perms
		}
	}
	if border, ok := m["prefersBorder"].(bool); ok {
		out["prefersBorder"] = border
	}
	return out
}

func compactDynamicToolOutput(value any) (Object, bool) {
	budget := &toolResultReadBudget{
		remainingBytes: maxParsedToolBytes,
		remainingNodes: maxToolEnvelopeNodes,
	}
	result := readToolResultEnvelope(value, budget, 0)
	output := Object{}
	if result.failed {
		output["isError"] = true
	}
	if !budget.exceeded && result.data != nil {
		data := result.data
		for _, key := range []string{"threadId", "messageId", "taskId", "scheduledTaskId"} {
			if id, ok := boundedToolID(data[key]); ok {
				output[key] = id
			}
		}
		if data["status"] == "rolled_back" {
			output["status"] = "rolled_back"
		}
		for _, key := range []string{"linkedCount", "unlinkedCount"} {
			if n, ok := safeInteger(data[key]); ok {
				output[key] = n
			}
		}
		if sent, ok := data["sentMessage"].(string); ok && strings.TrimSpace(sent) != "" && utf16Units(sent) <= sendToUserMaxLength {
			output["sentMessage"] = sent
		}
		if hr := readHtmlRenderReference(data["htmlRender"]); hr != nil {
			output["htmlRender"] = hr
		}
		if app := readMcpAppReference(data[mcpAppOutputKey]); app != nil {
			output[mcpAppOutputKey] = app
		}
		if nested, ok := data["thread"].(map[string]any); ok && nested != nil {
			if tid, ok := boundedToolID(nested["threadId"]); ok {
				output["thread"] = Object{"threadId": tid}
			}
		}
		if rawThreads, ok := data["threads"].([]any); ok {
			complete := len(rawThreads) <= maxToolThreads
			threads := make([]any, 0, len(rawThreads))
			if complete {
				for _, entry := range rawThreads {
					m, ok := entry.(map[string]any)
					if !ok || m == nil {
						complete = false
						break
					}
					tid, hasTid := boundedToolID(m["threadId"])
					rolledBack := m["status"] == "rolled_back"
					if !hasTid && !rolledBack {
						complete = false
						break
					}
					row := Object{}
					if hasTid {
						row["threadId"] = tid
					}
					if rolledBack {
						row["status"] = "rolled_back"
					}
					threads = append(threads, row)
				}
			}
			if complete {
				output["threads"] = threads
			} else {
				delete(output, "threadId")
				delete(output, "status")
			}
		}
	}
	if jsonByteLength(output) > maxMetadataToolBytes {
		delete(output, "threads")
		delete(output, "threadId")
		delete(output, "status")
	}
	if app, ok := output[mcpAppOutputKey].(Object); ok && app["csp"] != nil && jsonByteLength(output) > maxMetadataToolBytes {
		trimmedApp := shallowCloneObject(app)
		delete(trimmedApp, "csp")
		output[mcpAppOutputKey] = trimmedApp
	}
	if jsonByteLength(output) > maxMetadataToolBytes {
		delete(output, mcpAppOutputKey)
	}
	if len(output) == 0 {
		return nil, false
	}
	return output, true
}

func toolOutputIndicatesFailure(text string) bool {
	if !failureHintRe.MatchString(text) {
		return false
	}
	return failureDirectRe.MatchString(text) ||
		(cannotFindPathRe.MatchString(text) && doesNotExistRe.MatchString(text)) ||
		(notRecognizedRe.MatchString(text) && theTermRe.MatchString(text)) ||
		exitedCodeRe.MatchString(text) ||
		exitCodeRe.MatchString(text)
}

func commandIndicatesFailure(item Object) bool {
	if exitCode, ok := item["exitCode"]; ok && exitCode != nil {
		if code, ok := safeInteger(exitCode); ok {
			return code != 0
		}
	}
	if item["outputIndicatesFailure"] == true {
		return true
	}
	if output, ok := item["output"].(string); ok && output != "" {
		return toolOutputIndicatesFailure(clipUTF16Safe(output, 32_768))
	}
	return false
}

func capCheckpointFilesForWire(value Object) Object {
	if value == nil {
		return nil
	}
	files := Arr(value["files"])
	if len(files) <= MaxWireCheckpointFiles || value["filesTotal"] != nil {
		return value
	}
	var additions, deletions int64
	for _, entry := range files {
		f := Obj(entry)
		if a, ok := safeInteger(f["additions"]); ok {
			additions += a
		}
		if d, ok := safeInteger(f["deletions"]); ok {
			deletions += d
		}
	}
	capped := shallowCloneObject(value)
	capped["files"] = files[:MaxWireCheckpointFiles]
	capped["filesTotal"] = Object{
		"count":     len(files),
		"additions": additions,
		"deletions": deletions,
	}
	return capped
}

func ProjectTurnItemForWire(item Object) Object {
	if item == nil {
		return nil
	}
	switch Text(item["type"]) {
	case "checkpoint":
		return capCheckpointFilesForWire(item)
	case "handoff":
		out := shallowCloneObject(item)
		delete(out, "summary")
		return out
	case "command_execution":
		rawOutput, _ := item["output"].(string)
		failed := commandIndicatesFailure(item)
		out := shallowCloneObject(item)
		delete(out, "output")
		if failed {
			out["outputIndicatesFailure"] = true
		}
		if strings.TrimSpace(rawOutput) != "" {
			out["outputOmitted"] = true
		}
		return out
	case "file_change":
		diffStr, hasDiff := item["diffStr"].(string)
		out := shallowCloneObject(item)
		delete(out, "diffStr")
		delete(out, "oldStr")
		delete(out, "newStr")
		if Text(item["status"]) == "failed" && hasDiff && strings.TrimSpace(diffStr) != "" {
			out["diffStr"] = truncateDetail(diffStr, MaxDetailStringBytes)
		}
		return out
	case "subagent":
		out := shallowCloneObject(item)
		if prompt, ok := item["prompt"].(string); ok {
			out["prompt"] = truncateDetail(prompt, MaxDetailStringBytes)
		} else {
			out["prompt"] = ""
		}
		if progress, ok := item["progress"].(string); ok {
			out["progress"] = truncateDetail(progress, MaxDetailStringBytes)
		} else {
			delete(out, "progress")
		}
		if item["result"] == nil {
			out["result"] = nil
		} else if res, ok := item["result"].(string); ok {
			out["result"] = truncateDetail(res, MaxDetailStringBytes)
		} else {
			out["result"] = nil
		}
		return out
	case "dynamic_tool":
		rawOutput, hasOutput := item["output"]
		out := shallowCloneObject(item)
		delete(out, "output")
		out["input"] = summarizeDynamicValue(item["input"])
		if compact, ok := compactDynamicToolOutput(rawOutput); ok {
			out["output"] = compact
		}
		if hasOutput && hasDynamicValue(rawOutput) {
			out["outputOmitted"] = true
		}
		return out
	default:
		return item
	}
}

func boundDynamicValue(value any) any {
	if value == nil {
		return nil
	}
	if s, ok := value.(string); ok {
		return truncateDetail(s, MaxOnDemandBytes)
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return "Unserializable tool value"
	}
	if len(raw) <= MaxOnDemandBytes {
		return value
	}
	return truncateDetail(string(raw), MaxOnDemandBytes)
}

func isSupportedImageMime(mime string) bool {
	switch strings.ToLower(mime) {
	case "image/png", "image/jpeg", "image/webp", "image/gif":
		return true
	default:
		return false
	}
}

func readToolOutputImage(block any) (mime string, hasData bool, ok bool) {
	m, isMap := block.(map[string]any)
	if !isMap || m["type"] != "image" {
		return "", false, false
	}
	var mimeVal, dataVal any
	if src, hasSrc := m["source"].(map[string]any); hasSrc && src != nil {
		if src["type"] != "base64" {
			return "", false, false
		}
		mimeVal = src["media_type"]
		dataVal = src["data"]
	} else {
		mimeVal = m["mimeType"]
		dataVal = m["data"]
	}
	mimeStr, okMime := mimeVal.(string)
	if !okMime || !isSupportedImageMime(mimeStr) {
		return "", false, false
	}
	_, hasDataStr := dataVal.(string)
	return strings.ToLower(mimeStr), hasDataStr, true
}

func omitToolOutputImageData(value any) any {
	omit := func(block any) any {
		mime, hasData, ok := readToolOutputImage(block)
		if !ok || !hasData {
			return block
		}
		return Object{"type": "image", "mimeType": mime}
	}
	if arr, ok := value.([]any); ok {
		out := make([]any, len(arr))
		for i, entry := range arr {
			out[i] = omit(entry)
		}
		return out
	}
	if m, ok := value.(map[string]any); ok {
		if content, ok := m["content"].([]any); ok {
			outContent := make([]any, len(content))
			for i, entry := range content {
				outContent[i] = omit(entry)
			}
			out := shallowCloneObject(m)
			out["content"] = outContent
			return out
		}
	}
	return omit(value)
}

func toolOutputImages(value any) []string {
	blocks := []any{value}
	if arr, ok := value.([]any); ok {
		blocks = arr
	} else if m, ok := value.(map[string]any); ok {
		if content, ok := m["content"].([]any); ok {
			blocks = content
		}
	}
	var mimes []string
	for _, block := range blocks {
		mime, _, ok := readToolOutputImage(block)
		if !ok {
			continue
		}
		mimes = append(mimes, mime)
		if len(mimes) >= maxToolOutputImages {
			break
		}
	}
	return mimes
}

func boundToolResult(output any) any {
	omitted := omitToolOutputImageData(output)
	bounded := boundDynamicValue(omitted)
	s, isStr := bounded.(string)
	_, omittedWasStr := omitted.(string)
	if !isStr || omittedWasStr {
		return bounded
	}
	images := toolOutputImages(omitted)
	if len(images) == 0 {
		return bounded
	}
	blocks := make([]any, 0, 1+len(images))
	blocks = append(blocks, Object{"type": "text", "text": s})
	for _, mime := range images {
		blocks = append(blocks, Object{"type": "image", "mimeType": mime})
	}
	return blocks
}

func boundToolOutput(output any) any {
	m, ok := output.(map[string]any)
	if !ok || m == nil {
		return boundToolResult(output)
	}
	resultVal, hasResult := m["result"]
	if !hasResult {
		return boundToolResult(output)
	}
	app := readMcpAppReference(m[mcpAppOutputKey])
	if app == nil {
		return boundToolResult(output)
	}
	boundedRes := boundDynamicValue(resultVal)
	if reflect.DeepEqual(boundedRes, resultVal) {
		return Object{mcpAppOutputKey: app, "result": resultVal}
	}
	return Object{mcpAppOutputKey: app, "result": boundToolResult(resultVal)}
}

func ProjectTurnItemForDetail(item Object) Object {
	if item == nil {
		return nil
	}
	switch Text(item["type"]) {
	case "command_execution":
		out := shallowCloneObject(item)
		if input, ok := item["input"].(string); ok {
			out["input"] = truncateDetail(input, MaxOnDemandBytes)
		} else {
			out["input"] = ""
		}
		if output, ok := item["output"].(string); ok {
			out["output"] = truncateDetail(output, MaxOnDemandBytes)
		} else {
			delete(out, "output")
		}
		return out
	case "dynamic_tool":
		out := shallowCloneObject(item)
		out["input"] = boundDynamicValue(item["input"])
		if rawOut, ok := item["output"]; ok && rawOut != nil {
			out["output"] = boundToolOutput(rawOut)
		} else {
			delete(out, "output")
		}
		return out
	case "subagent":
		out := shallowCloneObject(item)
		if prompt, ok := item["prompt"].(string); ok {
			out["prompt"] = truncateDetail(prompt, MaxOnDemandBytes)
		} else {
			out["prompt"] = ""
		}
		if progress, ok := item["progress"].(string); ok {
			out["progress"] = truncateDetail(progress, MaxOnDemandBytes)
		} else {
			delete(out, "progress")
		}
		if item["result"] == nil {
			out["result"] = nil
		} else if res, ok := item["result"].(string); ok {
			out["result"] = truncateDetail(res, MaxOnDemandBytes)
		} else {
			out["result"] = nil
		}
		return out
	case "file_change":
		out := ProjectTurnItemForWire(item)
		diffStr, hasDiff := item["diffStr"].(string)
		if hasDiff {
			out["diffStr"] = truncateDetail(diffStr, MaxOnDemandBytes)
		}
		if strings.TrimSpace(diffStr) == "" {
			if oldStr, ok := item["oldStr"].(string); ok {
				out["oldStr"] = truncateDetail(oldStr, MaxOnDemandBytes)
			}
			if newStr, ok := item["newStr"].(string); ok {
				out["newStr"] = truncateDetail(newStr, MaxOnDemandBytes)
			}
		}
		return out
	case "handoff":
		return ProjectTurnItemForWire(item)
	default:
		return shallowCloneObject(item)
	}
}

func ProjectContextHandoffForWire(handoff Object) Object {
	if handoff == nil {
		return nil
	}
	out := shallowCloneObject(handoff)
	delete(out, "history")
	delete(out, "delivery")
	out["summaryText"] = ""
	return out
}

func ProjectThreadProjectionForWire(projection Object) Object {
	if projection == nil {
		return nil
	}
	projectedByKey := map[[2]string]Object{}
	project := func(item Object) Object {
		if item == nil {
			return nil
		}
		key := [2]string{Text(item["threadId"]), Text(item["id"])}
		if existing, ok := projectedByKey[key]; ok {
			return existing
		}
		projected := ProjectTurnItemForWire(item)
		projectedByKey[key] = projected
		return projected
	}

	rawCheckpoints := Arr(projection["checkpoints"])
	checkpoints := make([]any, len(rawCheckpoints))
	for i, v := range rawCheckpoints {
		checkpoints[i] = capCheckpointFilesForWire(Obj(v))
	}

	rawHandoffs := Arr(projection["contextHandoffs"])
	handoffs := make([]any, len(rawHandoffs))
	for i, v := range rawHandoffs {
		handoffs[i] = ProjectContextHandoffForWire(Obj(v))
	}

	rawItems := Arr(projection["turnItems"])
	turnItems := make([]any, len(rawItems))
	for i, v := range rawItems {
		turnItems[i] = project(Obj(v))
	}

	rawVisible := Arr(projection["visibleTurnItems"])
	visibleTurnItems := make([]any, len(rawVisible))
	for i, v := range rawVisible {
		row := shallowCloneObject(Obj(v))
		row["item"] = project(Obj(row["item"]))
		visibleTurnItems[i] = row
	}

	out := WithoutPrivateHandoffs(projection)
	if sessions := Arr(projection["providerSessions"]); len(sessions) > 0 {
		updated := append([]any(nil), sessions...)
		for i, session := range sessions {
			updated[i] = projectSessionCapabilities(Obj(session))
		}
		out["providerSessions"] = updated
	}
	out["checkpoints"] = checkpoints
	out["contextHandoffs"] = handoffs
	out["turnItems"] = turnItems
	out["visibleTurnItems"] = visibleTurnItems
	return out
}

// Provider input snapshots may contain history outside the visible timeline.
func WithoutPrivateHandoffs(projection Object) Object {
	out := shallowCloneObject(projection)
	delete(out, "forkHandoff")
	delete(out, "mergeHandoffs")
	delete(out, "nativeFork")
	delete(out, "providerHandoff")
	return out
}

// Handoff is implemented by the host, so sessions saved by older workers
// gain the capability on refresh without rewriting history or native handles.
func projectSessionCapabilities(session Object) Object {
	caps := Obj(session["capabilities"])
	flags := Obj(caps["sessions"])
	if flags == nil || flags["supportsProviderSwitchingViaHandoff"] == true || !drivers.SupportsExecution(Text(session["driver"])) {
		return session
	}
	out := shallowCloneObject(session)
	updated := shallowCloneObject(caps)
	copyFlags := shallowCloneObject(flags)
	copyFlags["supportsProviderSwitchingViaHandoff"] = true
	updated["sessions"] = copyFlags
	out["capabilities"] = updated
	return out
}

func ProjectDomainEventForWire(event Object) Object {
	if event == nil {
		return nil
	}
	switch Text(event["type"]) {
	case "provider-session.attached", "provider-session.updated":
		out := shallowCloneObject(event)
		out["payload"] = projectSessionCapabilities(Obj(event["payload"]))
		return out
	case "turn-item.updated":
		out := shallowCloneObject(event)
		out["payload"] = ProjectTurnItemForWire(Obj(event["payload"]))
		return out
	case "context-handoff.updated":
		out := shallowCloneObject(event)
		out["payload"] = ProjectContextHandoffForWire(Obj(event["payload"]))
		return out
	case "checkpoint.captured":
		out := shallowCloneObject(event)
		out["payload"] = capCheckpointFilesForWire(Obj(event["payload"]))
		return out
	default:
		return event
	}
}

func isLocalRow(threadID string, row Object) bool {
	return row["visibility"] == "local" || Text(row["sourceThreadId"]) == threadID
}

func sameSubagentTask(item, sub Object, threadID string) bool {
	return item != nil && sub != nil && item["threadId"] == threadID && sub["threadId"] == threadID &&
		item["subagentId"] == sub["id"] && item["runId"] == sub["runId"] &&
		item["origin"] == sub["origin"] && item["childThreadId"] == sub["childThreadId"]
}

func DedupeSnapshotBodies(projection Object) Object {
	if projection == nil {
		return nil
	}
	threadID := Text(Obj(projection["thread"])["id"])

	messageTexts := map[string]string{}
	for _, v := range Arr(projection["messages"]) {
		m := Obj(v)
		if text, ok := m["text"].(string); ok {
			messageTexts[Text(m["id"])] = text
		}
	}
	checkpointFiles := map[string][]any{}
	for _, v := range Arr(projection["checkpoints"]) {
		c := Obj(v)
		if files, ok := c["files"].([]any); ok {
			checkpointFiles[Text(c["id"])] = files
		}
	}
	subagents := map[string]Object{}
	for _, v := range Arr(projection["subagents"]) {
		s := Obj(v)
		if s["threadId"] == threadID {
			subagents[Text(s["id"])] = s
		}
	}

	dedupeItem := func(item Object) Object {
		if item == nil {
			return nil
		}
		switch Text(item["type"]) {
		case "user_message", "assistant_message":
			text, ok := item["text"].(string)
			if !ok || text == "" {
				return item
			}
			if msgText, found := messageTexts[Text(item["messageId"])]; found && msgText == text {
				out := shallowCloneObject(item)
				out["text"] = ""
				out["textOmitted"] = true
				return out
			}
		case "checkpoint":
			files, ok := item["files"].([]any)
			if !ok || len(files) == 0 {
				return item
			}
			if recFiles, found := checkpointFiles[Text(item["checkpointId"])]; found && reflect.DeepEqual(recFiles, files) {
				out := shallowCloneObject(item)
				out["files"] = []any{}
				out["filesOmitted"] = true
				return out
			}
		case "subagent":
			sub := subagents[Text(item["subagentId"])]
			if !sameSubagentTask(item, sub, threadID) {
				return item
			}
			prompt, okPrompt := item["prompt"].(string)
			subPrompt, okSubPrompt := sub["prompt"].(string)
			omitPrompt := okPrompt && prompt != "" && okSubPrompt && subPrompt == prompt
			res, okRes := item["result"].(string)
			subRes, okSubRes := sub["result"].(string)
			omitResult := item["result"] != nil && okRes && okSubRes && subRes == res
			if !omitPrompt && !omitResult {
				return item
			}
			out := shallowCloneObject(item)
			if omitPrompt {
				out["prompt"] = ""
				out["promptOmitted"] = true
			}
			if omitResult {
				out["result"] = nil
				out["resultOmitted"] = true
			}
			return out
		}
		return item
	}

	dedupedByID := map[[2]string]Object{}
	changed := false

	rawVisible := Arr(projection["visibleTurnItems"])
	visible := make([]any, len(rawVisible))
	for i, v := range rawVisible {
		row := Obj(v)
		if !isLocalRow(threadID, row) {
			visible[i] = row
			continue
		}
		item := Obj(row["item"])
		itemKey := [2]string{Text(item["threadId"]), Text(item["id"])}
		nextItem, seen := dedupedByID[itemKey]
		if !seen {
			nextItem = dedupeItem(item)
			dedupedByID[itemKey] = nextItem
		}
		if nextItem != nil && !reflect.DeepEqual(nextItem, item) {
			changed = true
			nextRow := shallowCloneObject(row)
			nextRow["item"] = nextItem
			visible[i] = nextRow
		} else {
			visible[i] = row
		}
	}

	rawItems := Arr(projection["turnItems"])
	turnItems := make([]any, len(rawItems))
	for i, v := range rawItems {
		item := Obj(v)
		itemKey := [2]string{Text(item["threadId"]), Text(item["id"])}
		nextItem, seen := dedupedByID[itemKey]
		if !seen {
			nextItem = dedupeItem(item)
			dedupedByID[itemKey] = nextItem
		}
		if nextItem != nil && !reflect.DeepEqual(nextItem, item) {
			changed = true
			turnItems[i] = nextItem
		} else {
			turnItems[i] = item
		}
	}

	if !changed {
		return projection
	}
	out := shallowCloneObject(projection)
	out["visibleTurnItems"] = visible
	out["turnItems"] = turnItems
	return out
}

func OmitLocalVisibleTurnItems(projection Object) (Object, bool) {
	if projection == nil {
		return projection, false
	}
	threadID := Text(Obj(projection["thread"])["id"])
	turnItems := Arr(projection["turnItems"])
	visible := Arr(projection["visibleTurnItems"])
	omitted := 0
	for _, v := range visible {
		row := Obj(v)
		if !isLocalRow(threadID, row) {
			continue
		}
		if omitted >= len(turnItems) {
			return projection, false
		}
		if !reflect.DeepEqual(turnItems[omitted], row["item"]) {
			return projection, false
		}
		omitted++
	}
	if omitted == 0 {
		return projection, false
	}
	remaining := make([]any, len(turnItems)-omitted)
	copy(remaining, turnItems[omitted:])
	out := shallowCloneObject(projection)
	out["turnItems"] = remaining
	return out, true
}

func isIDKey(key string) bool {
	return key == "id" || strings.HasSuffix(key, "Id")
}

func isIDListKey(key string) bool {
	return strings.HasSuffix(key, "Ids")
}

func sortedMapKeys(m Object) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

type idInternKey struct {
	isNum bool
	str   string
	num   float64
}

func toInternableID(v any) (idInternKey, any, bool) {
	switch x := v.(type) {
	case string:
		return idInternKey{str: x}, x, true
	case int:
		return idInternKey{isNum: true, num: float64(x)}, x, true
	case int64:
		return idInternKey{isNum: true, num: float64(x)}, x, true
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return idInternKey{}, nil, false
		}
		return idInternKey{isNum: true, num: x}, x, true
	default:
		return idInternKey{}, nil, false
	}
}

func internRecordIDs(container Object) (Object, []any) {
	ids := []any{}
	index := map[idInternKey]int{}
	ref := func(v any) any {
		key, canonical, ok := toInternableID(v)
		if !ok {
			return v
		}
		if pos, exists := index[key]; exists {
			return pos
		}
		pos := len(ids)
		ids = append(ids, canonical)
		index[key] = pos
		return pos
	}
	var internRecord func(record Object) Object
	internRecord = func(record Object) Object {
		out := make(Object, len(record))
		for _, key := range sortedMapKeys(record) {
			val := record[key]
			if isIDKey(key) {
				out[key] = ref(val)
			} else if isIDListKey(key) {
				if arr, ok := val.([]any); ok {
					mapped := make([]any, len(arr))
					for i, entry := range arr {
						mapped[i] = ref(entry)
					}
					out[key] = mapped
				} else {
					out[key] = val
				}
			} else if key == "item" {
				if sub, ok := val.(map[string]any); ok && sub != nil {
					out[key] = internRecord(sub)
				} else {
					out[key] = val
				}
			} else {
				out[key] = val
			}
		}
		return out
	}

	out := make(Object, len(container))
	for _, key := range sortedMapKeys(container) {
		val := container[key]
		switch typed := val.(type) {
		case []any:
			mapped := make([]any, len(typed))
			for i, entry := range typed {
				if rec, ok := entry.(map[string]any); ok && rec != nil {
					mapped[i] = internRecord(rec)
				} else {
					mapped[i] = entry
				}
			}
			out[key] = mapped
		case []Object:
			mapped := make([]any, len(typed))
			for i, rec := range typed {
				if rec != nil {
					mapped[i] = internRecord(rec)
				}
			}
			out[key] = mapped
		case map[string]any:
			if typed != nil {
				out[key] = internRecord(typed)
			} else {
				out[key] = val
			}
		default:
			out[key] = val
		}
	}
	return out, ids
}

// EncodeRecordIdTable matches packages/contracts/src/orchestrationV2IdTable.ts.
// containerKey=="projection" interns envelope["projection"]; containerKey=="" interns envelope itself.
func EncodeRecordIdTable(envelope Object, containerKey string) Object {
	out := shallowCloneObject(envelope)
	delete(out, "idTable")
	if containerKey == "" {
		interned, ids := internRecordIDs(out)
		interned["ids"] = ids
		return interned
	}
	target, ok := out[containerKey].(map[string]any)
	if !ok || target == nil {
		return out
	}
	interned, ids := internRecordIDs(target)
	out[containerKey] = interned
	out["ids"] = ids
	return out
}
