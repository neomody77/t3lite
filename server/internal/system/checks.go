package system

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

func (s *Service) checkOTLP(ctx context.Context, p Object) Object {
	signal := text(p["signal"])
	field := map[string]string{"traces": "resourceSpans", "metrics": "resourceMetrics", "logs": "resourceLogs"}[signal]
	if field == "" {
		return Object{"_tag": "Unreachable", "timedOut": false}
	}
	// Empty protobuf export requests encode to an empty message, independently of signal.
	exporter := s.config.OTLP[signal]
	body, _ := json.Marshal(Object{field: []any{}})
	contentType := "application/json"
	if exporter.Protocol == "http/protobuf" {
		body = []byte{}
		contentType = "application/x-protobuf"
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	started := time.Now()
	req, e := http.NewRequestWithContext(ctx, http.MethodPost, text(p["url"]), bytes.NewReader(body))
	if e != nil {
		return Object{"_tag": "Unreachable", "timedOut": false}
	}
	req.Header.Set("Content-Type", contentType)
	if exporter.URL == text(p["url"]) {
		for k, v := range exporter.Headers {
			req.Header.Set(k, v)
		}
	}
	response, e := s.httpClient().Do(req)
	if e != nil {
		return Object{"_tag": "Unreachable", "timedOut": ctx.Err() == context.DeadlineExceeded}
	}
	response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return Object{"_tag": "Rejected", "status": response.StatusCode}
	}
	return Object{"_tag": "Accepted", "latencyMs": float64(time.Since(started).Microseconds()) / 1000}
}

var releaseSpec = regexp.MustCompile(`^(latest|nightly|\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?)$`)
var releaseVersion = regexp.MustCompile(`^\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?$`)

func (s *Service) npmRelease(ctx context.Context, p Object) (any, error) {
	spec := text(p["spec"])
	fail := func(reason string) (any, error) { return nil, tagged("ServerNpmReleaseError", "reason", reason) }
	if len(spec) > 64 || !releaseSpec.MatchString(spec) {
		return fail("Invalid release version or track.")
	}
	var raw []byte
	if s.config.NpmRegistryURL == "" {
		b, e := s.config.Command(ctx, "npm", "view", "--global", "--json", "t3@"+spec, "version", "t3code")
		if e == nil {
			raw = b
		} else if !isMissingExecutable(e) {
			var response Object
			if json.Unmarshal(b, &response) == nil && obj(response["error"])["code"] == "E404" {
				return nil, nil
			}
			return fail("npm could not complete the lookup.")
		}
	}
	if raw == nil {
		base := s.config.NpmRegistryURL
		if base == "" {
			base = "https://registry.npmjs.org"
		}
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		req, e := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+"/t3/"+spec, nil)
		if e != nil {
			return fail("npm returned invalid release metadata.")
		}
		response, e := s.httpClient().Do(req)
		if e != nil {
			return fail("npm is not installed and the public npm registry could not be reached.")
		}
		defer response.Body.Close()
		if response.StatusCode == 404 {
			return nil, nil
		}
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			return fail("npm could not read release metadata.")
		}
		raw, e = io.ReadAll(io.LimitReader(response.Body, 256*1024+1))
		if e != nil {
			return fail("npm returned an incomplete response.")
		}
	}
	if len(raw) > 256*1024 {
		return fail("npm returned an incomplete response.")
	}
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return fail("npm returned invalid release metadata.")
	}
	manifest := obj(value)
	if a, ok := value.([]any); ok && len(a) == 1 {
		manifest = obj(a[0])
	}
	version := text(manifest["version"])
	if literal, ok := value.(string); ok {
		version = literal
	}
	if !releaseVersion.MatchString(version) || (spec != "latest" && spec != "nightly" && version != spec) {
		return fail("npm returned invalid release metadata.")
	}
	result := Object{"version": version}
	if m := obj(manifest["t3code"]); m["databaseMigration"] != nil {
		v := number(m["databaseMigration"])
		if v == float64(int64(v)) {
			result["databaseMigration"] = int64(v)
		}
	}
	return result, nil
}
func (s *Service) discoverSourceControl(context.Context) Object {
	return Object{"versionControlSystems": []Object{}, "sourceControlProviders": []Object{}}
}
