package system

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const defaultRatesURL = "https://raw.githubusercontent.com/BerriAI/litellm/main/model_prices_and_context_window.json"

func (s *Service) ratesSource() string {
	if s.config.RatesURL != "" {
		return s.config.RatesURL
	}
	return defaultRatesURL
}
func (s *Service) loadRates() (Object, Object) {
	pricing := Object{"status": "unavailable", "source": s.ratesSource(), "fetchedAt": nil, "knownModels": 0}
	b, e := os.ReadFile(filepath.Join(s.config.BaseDir, "userdata", "usage-model-rates.json"))
	if e != nil {
		return Object{}, pricing
	}
	var cache Object
	if json.Unmarshal(b, &cache) != nil {
		return Object{}, pricing
	}
	document := obj(cache["document"])
	rates := Object{}
	for model, value := range document {
		m := obj(value)
		if m["input_cost_per_token"] != nil && m["output_cost_per_token"] != nil {
			rates[model] = m
		}
	}
	if len(rates) > 0 {
		pricing["status"] = "cached"
		pricing["knownModels"] = len(rates)
		pricing["fetchedAt"] = time.UnixMilli(int64(number(cache["fetchedAtMs"]))).UTC().Format(time.RFC3339Nano)
	}
	return rates, pricing
}
func (s *Service) refreshRates(ctx context.Context) Object {
	_, old := s.loadRates()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, s.ratesSource(), nil)
	if e != nil {
		return old
	}
	req.Header.Set("Accept", "application/json")
	response, e := s.httpClient().Do(req)
	if e != nil {
		return old
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return old
	}
	b, e := io.ReadAll(io.LimitReader(response.Body, 32*1024*1024+1))
	if e != nil || len(b) > 32*1024*1024 {
		return old
	}
	var document Object
	if json.Unmarshal(b, &document) != nil {
		return old
	}
	count := 0
	for _, v := range document {
		m := obj(v)
		if m["input_cost_per_token"] != nil && m["output_cost_per_token"] != nil {
			count++
		}
	}
	if count == 0 {
		return old
	}
	at := time.Now()
	cache, _ := json.Marshal(Object{"fetchedAtMs": at.UnixMilli(), "document": document})
	if atomicWrite(filepath.Join(s.config.BaseDir, "userdata", "usage-model-rates.json"), cache) != nil {
		return old
	}
	return Object{"status": "fresh", "source": s.ratesSource(), "fetchedAt": at.UTC().Format(time.RFC3339Nano), "knownModels": count}
}
func usageError(reason, detail string) error {
	return &Error{Object{"_tag": "UsageReadError", "reason": reason, "detail": detail}}
}
func (s *Service) usageRecords(ctx context.Context) ([]Object, int, error) {
	records := []Object{}
	malformed := 0
	if s.config.UsageRecords != nil {
		r, e := s.config.UsageRecords(ctx)
		return r, 0, e
	}
	root, e := os.OpenRoot(s.config.BaseDir)
	if e != nil {
		return nil, 0, e
	}
	defer root.Close()
	// The TS cache contains normalized deltas. Referenced transcript paths are provenance only; they are never opened.
	if f, e := root.Open("userdata/usage-scan-cache-v17.json"); e == nil {
		var cache struct {
			Version          int
			Models, Sessions []string
		}
		b, e := io.ReadAll(io.LimitReader(f, 64*1024*1024+1))
		f.Close()
		if e != nil || len(b) > 64*1024*1024 {
			return nil, 0, fmt.Errorf("usage cache is unreadable or larger than 64 MiB")
		}
		var raw Object
		if json.Unmarshal(b, &raw) != nil {
			return nil, 0, fmt.Errorf("usage cache is malformed")
		}
		cache.Version = int(number(raw["version"]))
		if cache.Version != 17 {
			return nil, 0, fmt.Errorf("unsupported usage cache version %d", cache.Version)
		}
		for _, v := range asArray(raw["models"]) {
			cache.Models = append(cache.Models, text(v))
		}
		for _, v := range asArray(raw["sessions"]) {
			cache.Sessions = append(cache.Sessions, text(v))
		}
		for source, fileValue := range obj(raw["files"]) {
			file := obj(fileValue)
			all := append(append([]any{}, asArray(file["r"])...), asArray(file["t"])...)
			for _, rawRecord := range all {
				v, ok := rawRecord.([]any)
				if !ok || len(v) < 10 {
					malformed++
					continue
				}
				mi, si := int(number(v[1])), int(number(v[2]))
				if mi < 0 || mi >= len(cache.Models) || si < 0 || si >= len(cache.Sessions) {
					malformed++
					continue
				}
				r := Object{"timestampMs": v[0], "provider": file["p"], "model": cache.Models[mi], "sessionId": cache.Sessions[si], "sourcePath": source, "totals": Object{"uncachedInputTokens": v[3], "cachedInputTokens": v[4], "cacheCreationTokens": v[5], "outputTokens": v[6], "reasoningTokens": v[7]}, "dedupeKey": v[8], "reportedCostUsd": v[9]}
				if len(v) > 10 {
					switch int(number(v[10])) {
					case 1:
						r["speed"] = "fast"
					case 2:
						r["speed"] = "ultrafast"
					}
				}
				records = append(records, r)
			}
		}
	} else if !os.IsNotExist(e) {
		return nil, 0, e
	}
	if f, e := root.Open("userdata/go-usage.ndjson"); e == nil {
		defer f.Close()
		scanner := bufio.NewScanner(f)
		scanner.Buffer(make([]byte, 4096), 4*1024*1024)
		for scanner.Scan() {
			if ctx.Err() != nil {
				return nil, 0, ctx.Err()
			}
			var r Object
			if json.Unmarshal(scanner.Bytes(), &r) != nil {
				malformed++
				continue
			}
			records = append(records, r)
		}
		if e := scanner.Err(); e != nil {
			return nil, 0, e
		}
	} else if !os.IsNotExist(e) {
		return nil, 0, e
	}
	return records, malformed, nil
}
func asArray(v any) []any { a, _ := v.([]any); return a }

// RecordUsage stores a normalized usage delta: timestampMs, provider, model, sessionId, totals and optional reportedCostUsd/dedupeKey.
func (s *Service) RecordUsage(ctx context.Context, record Object) error {
	if e := ctx.Err(); e != nil {
		return e
	}
	if text(record["provider"]) == "" || text(record["model"]) == "" || record["timestampMs"] == nil {
		return fmt.Errorf("usage delta requires timestampMs, provider, and model")
	}
	b, e := json.Marshal(record)
	if e != nil {
		return e
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	root, e := os.OpenRoot(s.config.BaseDir)
	if e != nil {
		return e
	}
	defer root.Close()
	if e = root.MkdirAll("userdata", 0700); e != nil {
		return e
	}
	f, e := root.OpenFile("userdata/go-usage.ndjson", os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	defer f.Close()
	if _, e = f.Write(append(b, '\n')); e != nil {
		return e
	}
	return f.Sync()
}
func modelMatches(filter Object, provider, model string) bool {
	matches := func(v any) bool {
		for _, entry := range asArray(v) {
			m := obj(entry)
			if text(m["model"]) == model && (text(m["provider"]) == "" || text(m["provider"]) == provider) {
				return true
			}
		}
		return false
	}
	if v, ok := filter["include"]; ok && !matches(v) {
		return false
	}
	return !matches(filter["exclude"])
}
func (s *Service) usageSummary(ctx context.Context, p Object) (Object, error) {
	started := time.Now()
	zone, e := time.LoadLocation(text(p["timeZone"]))
	if e != nil {
		return nil, usageError("invalidWindow", "Unknown IANA time zone.")
	}
	since, e := time.ParseInLocation("2006-01-02", text(p["sinceDay"]), zone)
	if e != nil {
		return nil, usageError("invalidWindow", "Invalid sinceDay.")
	}
	until, e := time.ParseInLocation("2006-01-02", text(p["untilDay"]), zone)
	if e != nil || until.Before(since) {
		return nil, usageError("invalidWindow", "Invalid untilDay.")
	}
	until = until.AddDate(0, 0, 1)
	if v := text(p["sinceTime"]); v != "" {
		since, e = time.Parse(time.RFC3339Nano, v)
		if e != nil {
			return nil, usageError("invalidWindow", "Invalid sinceTime.")
		}
	}
	if v := text(p["untilTime"]); v != "" {
		until, e = time.Parse(time.RFC3339Nano, v)
		if e != nil {
			return nil, usageError("invalidWindow", "Invalid untilTime.")
		}
	}
	if !until.After(since) {
		return nil, usageError("invalidWindow", "The requested usage window is empty.")
	}
	hourly := p["resolution"] == "hour"
	if hourly && until.Sub(since) > 24*time.Hour {
		return nil, usageError("invalidWindow", "Hourly usage requires a window of at most 24 hours.")
	}
	records, malformed, e := s.usageRecords(ctx)
	if e != nil {
		return nil, usageError("scanFailed", e.Error())
	}
	if malformed > 0 && len(records) == 0 {
		return nil, usageError("scanFailed", "All archived usage records are malformed.")
	}
	records = mergeArchivedUsage(records)
	rates, pricing := s.loadRates()
	settings := s.config.Settings.Get()
	filter := obj(p["modelFilter"])
	if filter == nil {
		filter = obj(settings["usageModelFilter"])
	}
	aliases := obj(settings["usageModelAliases"])
	buckets := map[string]Object{}
	sessions := map[string]map[string]bool{}
	sourceSessions := map[string]bool{}
	dedupe := map[string]bool{}
	supported := map[string]bool{"claude": true, "codex": true, "grok": true, "cursor": true, "opencode": true, "antigravity": true, "pi": true, "muse": true}
	for _, r := range records {
		at := time.UnixMilli(int64(number(r["timestampMs"])))
		provider, model := text(r["provider"]), text(r["model"])
		if !supported[provider] || model == "" {
			malformed++
			continue
		}
		if at.Before(since) || !at.Before(until) || !modelMatches(filter, provider, model) {
			continue
		}
		session := text(r["sessionId"])
		if k := text(r["dedupeKey"]); k != "" {
			key := provider + "\x00" + session + "\x00" + k
			if dedupe[key] {
				continue
			}
			dedupe[key] = true
		}
		sourceSessions[provider+"\x00"+session] = true
		original := model
		visited := map[string]bool{}
		for {
			alias := text(aliases[model])
			if alias == "" {
				break
			}
			if visited[model] {
				model = original
				break
			}
			visited[model] = true
			model = alias
		}
		day := at.In(zone).Format("2006-01-02")
		hour := ""
		if hourly {
			local := at.In(zone)
			hour = time.Date(local.Year(), local.Month(), local.Day(), local.Hour(), 0, 0, 0, zone).UTC().Format(time.RFC3339)
		}
		key := provider + "\x00" + model + "\x00" + day + "\x00" + hour + "\x00" + text(r["sourcePath"])
		b := buckets[key]
		if b == nil {
			b = Object{"day": day, "provider": provider, "model": model, "totals": Object{"uncachedInputTokens": 0, "cachedInputTokens": 0, "cacheCreationTokens": 0, "outputTokens": 0, "reasoningTokens": 0}, "costUsd": 0, "cacheSavingsUsd": 0, "costSource": "unpriced", "records": 0, "unpricedRecords": 0, "unpricedTokens": 0, "sessions": 0}
			if hourly {
				b["hourStart"] = hour
			}
			if path := text(r["sourcePath"]); path != "" {
				b["sourcePath"] = path
			}
			buckets[key] = b
			sessions[key] = map[string]bool{}
		}
		sessions[key][session] = true
		b["records"] = int(number(b["records"])) + 1
		b["sessions"] = len(sessions[key])
		totals := obj(r["totals"])
		sum := float64(0)
		for _, k := range []string{"uncachedInputTokens", "cachedInputTokens", "cacheCreationTokens", "outputTokens", "reasoningTokens"} {
			n := max(0, number(totals[k]))
			obj(b["totals"])[k] = number(obj(b["totals"])[k]) + n
			if k != "reasoningTokens" {
				sum += n
			}
		}
		rate := obj(rates[model])
		if rate == nil {
			rate = obj(rates[provider+"/"+model])
		}
		// Premium/context-tier pricing is left unpriced until its full rate semantics are implemented.
		if speed := text(r["speed"]); speed != "" && speed != "standard" {
			rate = nil
		}
		for key := range rate {
			if strings.HasPrefix(key, "input_cost_per_token_above_") {
				rate = nil
				break
			}
		}
		cost := float64(0)
		if r["reportedCostUsd"] != nil {
			cost = number(r["reportedCostUsd"])
			b["costSource"] = "providerReported"
		} else if rate != nil {
			input, output := number(rate["input_cost_per_token"]), number(rate["output_cost_per_token"])
			read, write := input, input
			if rate["cache_read_input_token_cost"] != nil {
				read = number(rate["cache_read_input_token_cost"])
			}
			if rate["cache_creation_input_token_cost"] != nil {
				write = number(rate["cache_creation_input_token_cost"])
			}
			cost = number(totals["uncachedInputTokens"])*input + number(totals["cachedInputTokens"])*read + number(totals["cacheCreationTokens"])*write + number(totals["outputTokens"])*output
			b["cacheSavingsUsd"] = number(b["cacheSavingsUsd"]) + max(0, number(totals["cachedInputTokens"])*(input-read))
			if b["costSource"] != "providerReported" {
				b["costSource"] = "modelPriced"
			}
		} else {
			b["unpricedRecords"] = int(number(b["unpricedRecords"])) + 1
			b["unpricedTokens"] = number(b["unpricedTokens"]) + sum
		}
		b["costUsd"] = number(b["costUsd"]) + cost
	}
	output := []Object{}
	for _, b := range buckets {
		output = append(output, b)
	}
	sort.Slice(output, func(i, j int) bool {
		return fmt.Sprint(output[i]["day"], output[i]["provider"], output[i]["model"], output[i]["hourStart"]) < fmt.Sprint(output[j]["day"], output[j]["provider"], output[j]["model"], output[j]["hourStart"])
	})
	host := text(s.config.Environment["environmentId"])
	if host == "" {
		host = "isolated-go-server"
	}
	sources := []Object{}
	seenProviders := map[string]bool{}
	for _, r := range records {
		provider := text(r["provider"])
		if !supported[provider] || seenProviders[provider] {
			continue
		}
		seenProviders[provider] = true
		count := 0
		for session := range sourceSessions {
			if strings.HasPrefix(session, provider+"\x00") {
				count++
			}
		}
		status := "partial"
		message := "Only usage archived in this server's BaseDir is included; native provider homes were not scanned."
		if malformed > 0 {
			message += " Malformed usage records were skipped."
		}
		sources = append(sources, Object{"fingerprint": Object{"hostId": host, "provider": provider, "resolvedHomePath": filepath.Join(s.config.BaseDir, "userdata"), "volumeId": ""}, "status": status, "scannedFiles": 0, "skippedFiles": 0, "malformedRecords": malformed, "distinctSessions": count, "message": message})
	}
	result := Object{"contractVersion": 6, "readAt": now(), "timeZone": p["timeZone"], "sinceDay": p["sinceDay"], "untilDay": p["untilDay"], "buckets": output, "sources": sources, "pricing": pricing, "scanDurationMs": time.Since(started).Milliseconds()}
	if filter != nil {
		result["modelFilter"] = filter
	}
	return result, nil
}

// QueryUsageRecords exposes normalized usage records for plugin-side aggregation.
func (s *Service) QueryUsageRecords(ctx context.Context, p Object) (Object, error) {
	records, malformed, err := s.usageRecords(ctx)
	if err != nil {
		return nil, usageError("scanFailed", err.Error())
	}
	var hasSince, hasUntil bool
	var sinceMs, untilMs float64
	if p["sinceMs"] != nil {
		sinceMs = number(p["sinceMs"])
		hasSince = true
	}
	if p["untilMs"] != nil {
		untilMs = number(p["untilMs"])
		hasUntil = true
	}
	providerFilter := strings.TrimSpace(text(p["provider"]))
	limit := 50000
	if p["limit"] != nil {
		if n := int(number(p["limit"])); n > 0 {
			limit = n
		}
	}
	if limit > 100000 {
		limit = 100000
	}
	offset := 0
	if p["offset"] != nil {
		if n := int(number(p["offset"])); n > 0 {
			offset = n
		}
	}
	matched := make([]Object, 0, len(records))
	for _, r := range records {
		if r == nil {
			continue
		}
		ts := number(r["timestampMs"])
		if hasSince && ts < sinceMs {
			continue
		}
		if hasUntil && ts >= untilMs {
			continue
		}
		if providerFilter != "" && text(r["provider"]) != providerFilter {
			continue
		}
		matched = append(matched, r)
	}
	total := len(matched)
	if offset > total {
		offset = total
	}
	end := offset + limit
	if end > total {
		end = total
	}
	hostID := text(s.config.Environment["environmentId"])
	if hostID == "" {
		hostID = "isolated-go-server"
	}
	return Object{
		"readAt":           now(),
		"records":          matched[offset:end],
		"total":            total,
		"malformedRecords": malformed,
		"hasMore":          end < total,
		"hostId":           hostID,
		"dataDir":          filepath.Join(s.config.BaseDir, "userdata"),
	}, nil
}

// PricingCatalog returns baseline model pricing rates, optionally refreshing them first.
func (s *Service) PricingCatalog(ctx context.Context, refresh bool) Object {
	var refreshed Object
	if refresh {
		refreshed = s.refreshRates(ctx)
	}
	rates, pricing := s.loadRates()
	if refresh && text(refreshed["status"]) == "fresh" {
		pricing = refreshed
	}
	return Object{
		"pricing": pricing,
		"rates":   rates,
	}
}
