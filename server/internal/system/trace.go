package system

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

func nanoDate(v any) (string, int64) {
	n, e := strconv.ParseInt(text(v), 10, 64)
	if e != nil {
		return "", 0
	}
	ms := n / 1000000
	return time.UnixMilli(ms).UTC().Format(time.RFC3339Nano), ms
}
func sortLimit(values []Object, key string, limit int, numeric bool) []Object {
	sort.SliceStable(values, func(i, j int) bool {
		if numeric {
			return number(values[i][key]) > number(values[j][key])
		}
		a, _ := time.Parse(time.RFC3339Nano, text(values[i][key]))
		b, _ := time.Parse(time.RFC3339Nano, text(values[j][key]))
		return a.After(b)
	})
	if len(values) > limit {
		return values[:limit]
	}
	return values
}
func (s *Service) traceDiagnostics(ctx context.Context) Object {
	path := s.config.TraceFilePath
	if path == "" {
		path = filepath.Join(s.config.BaseDir, "userdata", "logs", "server.trace.ndjson")
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(s.config.BaseDir, path)
	}
	result := Object{"traceFilePath": path, "scannedFilePaths": []string{}, "readAt": now(), "recordCount": 0, "parseErrorCount": 0, "firstSpanAt": none(), "lastSpanAt": none(), "failureCount": 0, "interruptionCount": 0, "slowSpanThresholdMs": 1000, "slowSpanCount": 0, "logLevelCounts": Object{}, "topSpansByCount": []Object{}, "slowestSpans": []Object{}, "commonFailures": []Object{}, "latestFailures": []Object{}, "latestWarningAndErrorLogs": []Object{}, "partialFailure": none(), "error": none()}
	fail := func(kind, message string) { result["error"] = some(Object{"kind": kind, "message": message}) }
	if !withinBase(s.config.BaseDir, path) {
		fail("trace-file-read-failed", "The trace path is outside this server's base directory.")
		return result
	}
	root, e := os.OpenRoot(s.config.BaseDir)
	if e != nil {
		fail("trace-file-read-failed", e.Error())
		return result
	}
	defer root.Close()
	scanned := []string{}
	summaries := map[string]Object{}
	failures := map[string]Object{}
	slowest, recent, logs := []Object{}, []Object{}, []Object{}
	firstMS, lastMS := int64(0), int64(0)
	firstSet := false
	found := false
	maxFiles := s.config.TraceMaxFiles
	if maxFiles <= 0 {
		maxFiles = 5
	}
	if maxFiles > 100 {
		maxFiles = 100
	}
	for rotation := maxFiles; rotation >= 0; rotation-- {
		if ctx.Err() != nil {
			fail("trace-file-read-failed", ctx.Err().Error())
			break
		}
		file := path
		if rotation > 0 {
			file += "." + strconv.Itoa(rotation)
		}
		relative, _ := filepath.Rel(s.config.BaseDir, file)
		f, e := root.Open(relative)
		if errors.Is(e, os.ErrNotExist) {
			continue
		}
		if e != nil {
			result["partialFailure"] = some(true)
			fail("trace-file-read-failed", e.Error())
			continue
		}
		found = true
		scanned = append(scanned, file)
		scanner := bufio.NewScanner(f)
		scanner.Buffer(make([]byte, 4096), 4*1024*1024)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" {
				continue
			}
			var r Object
			e := json.Unmarshal([]byte(line), &r)
			ended, endedMS := nanoDate(r["endTimeUnixNano"])
			started, startedMS := nanoDate(r["startTimeUnixNano"])
			name, traceID, spanID := text(r["name"]), text(r["traceId"]), text(r["spanId"])
			_, durationOK := r["durationMs"].(float64)
			if e != nil || name == "" || traceID == "" || spanID == "" || ended == "" || !durationOK {
				result["parseErrorCount"] = int(number(result["parseErrorCount"])) + 1
				continue
			}
			result["recordCount"] = int(number(result["recordCount"])) + 1
			duration := number(r["durationMs"])
			if started != "" && (!firstSet || startedMS < firstMS) {
				firstSet = true
				firstMS = startedMS
				result["firstSpanAt"] = some(started)
			}
			if endedMS > lastMS || result["lastSpanAt"].(Object)["_tag"] == "None" {
				lastMS = endedMS
				result["lastSpanAt"] = some(ended)
			}
			status, exit, attributes := obj(r["status"]), obj(r["exit"]), obj(r["attributes"])
			failure := exit["_tag"] == "Failure" || status["code"] == "2"
			interrupted := exit["_tag"] == "Interrupted" || attributes["effect.fiber.interrupted"] == true || status["message"] == "Interrupted"
			if interrupted {
				result["interruptionCount"] = int(number(result["interruptionCount"])) + 1
			}
			summary := summaries[name]
			if summary == nil {
				summary = Object{"name": name, "count": 0, "failureCount": 0, "totalDurationMs": 0, "averageDurationMs": 0, "maxDurationMs": 0}
				summaries[name] = summary
			}
			summary["count"] = int(number(summary["count"])) + 1
			summary["totalDurationMs"] = number(summary["totalDurationMs"]) + duration
			summary["maxDurationMs"] = max(number(summary["maxDurationMs"]), duration)
			occurrence := Object{"name": name, "traceId": traceID, "spanId": spanID, "durationMs": duration, "endedAt": ended}
			slowest = sortLimit(append(slowest, occurrence), "durationMs", 10, true)
			if duration >= 1000 {
				result["slowSpanCount"] = int(number(result["slowSpanCount"])) + 1
			}
			if failure {
				result["failureCount"] = int(number(result["failureCount"])) + 1
				summary["failureCount"] = int(number(summary["failureCount"])) + 1
				cause := text(status["message"])
				if exit["_tag"] == "Failure" {
					cause = text(exit["cause"])
				}
				if cause == "" {
					cause = "Failure"
				}
				v := copyObject(occurrence)
				v["cause"] = cause
				recent = sortLimit(append(recent, v), "endedAt", 20, false)
				key := name + "\x00" + cause
				f := failures[key]
				if f == nil {
					f = Object{"name": name, "cause": cause, "count": 0, "lastSeenAt": ended, "traceId": traceID, "spanId": spanID}
					failures[key] = f
				}
				f["count"] = int(number(f["count"])) + 1
				old, _ := time.Parse(time.RFC3339Nano, text(f["lastSeenAt"]))
				if time.UnixMilli(endedMS).After(old) {
					f["lastSeenAt"] = ended
					f["traceId"] = traceID
					f["spanId"] = spanID
				}
			}
			events, _ := r["events"].([]any)
			for _, entry := range events {
				event := obj(entry)
				level := text(obj(event["attributes"])["effect.logLevel"])
				if level == "" {
					continue
				}
				counts := obj(result["logLevelCounts"])
				counts[level] = int(number(counts[level])) + 1
				switch strings.ToLower(level) {
				case "warning", "warn", "error", "fatal":
					seen, _ := nanoDate(event["timeUnixNano"])
					if seen == "" {
						seen = ended
					}
					message := text(event["name"])
					if message == "" {
						message = "Log event"
					}
					logs = sortLimit(append(logs, Object{"spanName": name, "level": level, "message": message, "seenAt": seen, "traceId": traceID, "spanId": spanID}), "seenAt", 20, false)
				}
			}
		}
		if e := scanner.Err(); e != nil {
			result["partialFailure"] = some(true)
			fail("trace-file-read-failed", e.Error())
		}
		f.Close()
	}
	top := []Object{}
	for _, v := range summaries {
		v["averageDurationMs"] = number(v["totalDurationMs"]) / number(v["count"])
		top = append(top, v)
	}
	sort.Slice(top, func(i, j int) bool {
		a, b := number(top[i]["count"]), number(top[j]["count"])
		if a == b {
			return number(top[i]["maxDurationMs"]) > number(top[j]["maxDurationMs"])
		}
		return a > b
	})
	if len(top) > 10 {
		top = top[:10]
	}
	common := []Object{}
	for _, v := range failures {
		common = append(common, v)
	}
	common = sortLimit(common, "count", 10, true)
	result["scannedFilePaths"] = scanned
	result["topSpansByCount"] = top
	result["commonFailures"] = common
	result["latestFailures"] = recent
	result["slowestSpans"] = slowest
	result["latestWarningAndErrorLogs"] = logs
	if !found && obj(result["error"])["_tag"] == "None" {
		fail("trace-file-not-found", "Local trace files were not found.")
	}
	return result
}
