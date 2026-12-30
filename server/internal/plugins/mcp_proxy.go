package plugins

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"t3lite.local/server/internal/runtimeipc"
)

const InternalMCPProxyFlag = "--internal-plugin-mcp-proxy"

const (
	EnvAuditEndpoint      = "T3LITE_AUDIT_ENDPOINT"
	EnvAuditToken         = "T3LITE_AUDIT_TOKEN"
	EnvAuditFallbackFile  = "T3LITE_AUDIT_FALLBACK_FILE"
	EnvInternalSocket     = "T3LITE_INTERNAL_SOCKET"
	EnvPluginName         = "T3LITE_PLUGIN_NAME"
	EnvMCPServerName      = "T3LITE_MCP_SERVER_NAME"
	EnvRunID              = "T3LITE_RUN_ID"
	EnvProviderInstanceID = "T3LITE_PROVIDER_INSTANCE_ID"
	EnvModel              = "T3LITE_MODEL"
)

const maxMCPFrameBytes = 16 << 20

type pendingMCPCall struct {
	toolName  string
	arguments any
	startedAt time.Time
}

func readFramedMCPMessage(br *bufio.Reader) ([]byte, []byte, error) {
	first, err := br.ReadBytes('\n')
	if err != nil {
		if len(first) == 0 {
			return nil, nil, err
		}
		trimmed := bytes.TrimSpace(first)
		if len(trimmed) == 0 {
			return nil, nil, err
		}
		return first, trimmed, nil
	}
	if len(first) >= 15 && strings.HasPrefix(strings.ToLower(string(first)), "content-length:") {
		var rawBuf bytes.Buffer
		rawBuf.Write(first)
		contentLength := -1
		parseHeader := func(line string) {
			parts := strings.SplitN(line, ":", 2)
			if len(parts) == 2 && strings.EqualFold(strings.TrimSpace(parts[0]), "content-length") {
				if n, parseErr := strconv.Atoi(strings.TrimSpace(parts[1])); parseErr == nil && n >= 0 {
					contentLength = n
				}
			}
		}
		parseHeader(string(first))
		for {
			hdrLine, hdrErr := br.ReadBytes('\n')
			if len(hdrLine) > 0 {
				rawBuf.Write(hdrLine)
				trimmed := strings.TrimSpace(string(hdrLine))
				if trimmed == "" {
					break
				}
				parseHeader(trimmed)
			}
			if hdrErr != nil {
				return rawBuf.Bytes(), nil, hdrErr
			}
			if rawBuf.Len() > 64<<10 {
				return nil, nil, errors.New("MCP header too large")
			}
		}
		if contentLength < 0 || contentLength > maxMCPFrameBytes {
			return nil, nil, fmt.Errorf("invalid MCP Content-Length: %d", contentLength)
		}
		body := make([]byte, contentLength)
		if _, readErr := io.ReadFull(br, body); readErr != nil {
			return nil, nil, readErr
		}
		rawBuf.Write(body)
		return rawBuf.Bytes(), body, nil
	}
	return first, bytes.TrimSpace(first), nil
}

func normalizeRPCID(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	return string(trimmed)
}

func firstNonEmptyString(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func joinNonEmptyString(sep string, values ...string) string {
	parts := make([]string, 0, len(values))
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			parts = append(parts, trimmed)
		}
	}
	return strings.Join(parts, sep)
}

func extractMCPResultOutcome(respErr *struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}, resultRaw json.RawMessage) (status string, resultSummary any, errText string) {
	if respErr != nil {
		msg := strings.TrimSpace(respErr.Message)
		if msg == "" {
			msg = fmt.Sprintf("MCP error (%d)", respErr.Code)
		}
		return "error", nil, msg
	}
	if len(bytes.TrimSpace(resultRaw)) == 0 {
		return "ok", nil, ""
	}
	var parsed struct {
		IsError bool `json:"isError"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(resultRaw, &parsed); err != nil {
		var generic any
		if json.Unmarshal(resultRaw, &generic) == nil {
			return "ok", generic, ""
		}
		return "ok", truncateString(string(resultRaw), maxAuditStringBytes), ""
	}
	var firstText string
	for _, item := range parsed.Content {
		if item.Type == "text" && strings.TrimSpace(item.Text) != "" {
			firstText = strings.TrimSpace(item.Text)
			break
		}
	}
	if parsed.IsError {
		if firstText == "" {
			firstText = "MCP tool returned isError=true"
		}
		return "error", nil, firstText
	}
	if firstText != "" {
		var inner any
		if json.Unmarshal([]byte(firstText), &inner) == nil {
			return "ok", inner, ""
		}
		return "ok", truncateString(firstText, maxAuditStringBytes), ""
	}
	var generic any
	if json.Unmarshal(resultRaw, &generic) == nil {
		return "ok", generic, ""
	}
	return "ok", nil, ""
}

func emitProxyAudit(client *http.Client, internalSocket, endpoint, token, fallbackFile string, rec AuditRecord) {
	if token != "" && (internalSocket != "" || endpoint != "") {
		if encoded, err := json.Marshal(rec); err == nil {
			if internalSocket != "" {
				reqCtx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
				resp, doErr := runtimeipc.PostUnixWithRetry(reqCtx, internalSocket, "/internal/plugin/v1/audit", token, nil, encoded, 6*time.Second)
				if doErr == nil {
					_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
					_ = resp.Body.Close()
					cancel()
					if resp.StatusCode >= 200 && resp.StatusCode < 300 {
						return
					}
				} else {
					cancel()
				}
			} else {
				reqCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				req, reqErr := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(encoded))
				if reqErr == nil {
					req.Header.Set("Content-Type", "application/json")
					req.Header.Set("Authorization", "Bearer "+token)
					resp, doErr := client.Do(req)
					if doErr == nil {
						_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
						_ = resp.Body.Close()
						cancel()
						if resp.StatusCode >= 200 && resp.StatusCode < 300 {
							return
						}
					} else {
						cancel()
					}
				} else {
					cancel()
				}
			}
		}
	}
	AppendAuditFallbackFile(fallbackFile, rec)
}

func startLocalHostProxy(internalSocket string) (net.Listener, *http.Server, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, nil, err
	}
	mux := http.NewServeMux()
	forward := func(w http.ResponseWriter, r *http.Request) {
		body, readErr := io.ReadAll(io.LimitReader(r.Body, 4<<20))
		if readErr != nil {
			http.Error(w, "invalid request body", http.StatusBadRequest)
			return
		}
		headers := map[string]string{
			"Authorization":       r.Header.Get("Authorization"),
			"X-T3Lite-Plugin-Id":  r.Header.Get("X-T3Lite-Plugin-Id"),
		}
		resp, err := runtimeipc.PostUnixWithRetry(r.Context(), internalSocket, r.URL.Path, "", headers, body, 6*time.Second)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		if ct := resp.Header.Get("Content-Type"); ct != "" {
			w.Header().Set("Content-Type", ct)
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, io.LimitReader(resp.Body, 8<<20))
	}
	mux.HandleFunc("POST /internal/plugin/v1/call", forward)
	mux.HandleFunc("POST /internal/plugin/v1/audit", forward)
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		_ = srv.Serve(ln)
	}()
	return ln, srv, nil
}

func stripEnvKeys(environ []string, keys ...string) []string {
	blocked := make(map[string]struct{}, len(keys))
	for _, k := range keys {
		blocked[k] = struct{}{}
	}
	out := make([]string, 0, len(environ))
	for _, entry := range environ {
		name, _, ok := strings.Cut(entry, "=")
		if ok {
			if _, drop := blocked[name]; drop {
				continue
			}
		}
		out = append(out, entry)
	}
	return out
}

// RunMCPProxy transparently wraps a plugin MCP stdio server so every tools/call
// invocation is recorded in the host audit log without relying on plugin code.
func RunMCPProxy(ctx context.Context, args []string, in io.Reader, out io.Writer, errOut io.Writer) error {
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	if len(args) == 0 || strings.TrimSpace(args[0]) == "" {
		return errors.New("mcp proxy requires target command")
	}
	auditEndpoint := strings.TrimSpace(os.Getenv(EnvAuditEndpoint))
	auditToken := strings.TrimSpace(os.Getenv(EnvAuditToken))
	fallbackFile := strings.TrimSpace(os.Getenv(EnvAuditFallbackFile))
	internalSocket := strings.TrimSpace(os.Getenv(EnvInternalSocket))
	pluginID := strings.TrimSpace(os.Getenv("T3LITE_PLUGIN_ID"))
	pluginName := strings.TrimSpace(os.Getenv(EnvPluginName))
	mcpServerName := strings.TrimSpace(os.Getenv(EnvMCPServerName))
	threadID := strings.TrimSpace(os.Getenv("T3LITE_THREAD_ID"))
	runID := strings.TrimSpace(os.Getenv(EnvRunID))
	providerInstanceID := strings.TrimSpace(os.Getenv(EnvProviderInstanceID))
	model := strings.TrimSpace(os.Getenv(EnvModel))

	cmd := exec.Command(args[0], args[1:]...)
	if dir := strings.TrimSpace(os.Getenv("T3LITE_PLUGIN_DIR")); dir != "" {
		cmd.Dir = dir
	}
	var proxyLn net.Listener
	var proxySrv *http.Server
	if internalSocket != "" {
		ln, srv, proxyErr := startLocalHostProxy(internalSocket)
		if proxyErr == nil {
			proxyLn = ln
			proxySrv = srv
			defer func() {
				_ = proxySrv.Close()
				_ = proxyLn.Close()
			}()
		}
	}
	stripKeys := []string{EnvAuditEndpoint, EnvAuditToken, EnvAuditFallbackFile, EnvInternalSocket}
	if proxyLn != nil {
		stripKeys = append(stripKeys, "T3LITE_HOST_ENDPOINT")
	}
	cmd.Env = stripEnvKeys(os.Environ(), stripKeys...)
	if proxyLn != nil {
		cmd.Env = append(cmd.Env, "T3LITE_HOST_ENDPOINT=http://"+proxyLn.Addr().String()+"/internal/plugin/v1/call")
	}
	cmd.Stderr = errOut
	configureIsolatedProcess(cmd)

	childStdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	childStdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = childStdin.Close()
		return err
	}
	if err := cmd.Start(); err != nil {
		_ = childStdin.Close()
		_ = childStdout.Close()
		return err
	}

	var pendingMu sync.Mutex
	pending := map[string]pendingMCPCall{}
	var auditWG sync.WaitGroup
	httpClient := &http.Client{Timeout: 2 * time.Second}
	done := make(chan struct{})

	enqueueAudit := func(rec AuditRecord) {
		auditWG.Add(1)
		go func() {
			defer auditWG.Done()
			emitProxyAudit(httpClient, internalSocket, auditEndpoint, auditToken, fallbackFile, rec)
		}()
	}

	inDone := make(chan struct{})
	go func() {
		defer close(inDone)
		defer childStdin.Close()
		br := bufio.NewReaderSize(in, 64<<10)
		for {
			raw, body, readErr := readFramedMCPMessage(br)
			if len(body) > 0 {
				var req struct {
					ID     json.RawMessage `json:"id"`
					Method string          `json:"method"`
					Params struct {
						Name      string          `json:"name"`
						Arguments json.RawMessage `json:"arguments"`
					} `json:"params"`
				}
				if json.Unmarshal(body, &req) == nil && req.Method == "tools/call" {
					if id := normalizeRPCID(req.ID); id != "" {
						var parsedArgs any
						if len(bytes.TrimSpace(req.Params.Arguments)) > 0 {
							_ = json.Unmarshal(req.Params.Arguments, &parsedArgs)
						}
						pendingMu.Lock()
						pending[id] = pendingMCPCall{
							toolName:  strings.TrimSpace(req.Params.Name),
							arguments: parsedArgs,
							startedAt: time.Now(),
						}
						pendingMu.Unlock()
					}
				}
			}
			if len(raw) > 0 {
				if _, wErr := childStdin.Write(raw); wErr != nil {
					return
				}
			}
			if readErr != nil {
				return
			}
		}
	}()

	outDone := make(chan struct{})
	go func() {
		defer close(outDone)
		br := bufio.NewReaderSize(childStdout, 64<<10)
		for {
			raw, body, readErr := readFramedMCPMessage(br)
			if len(raw) > 0 {
				if _, wErr := out.Write(raw); wErr != nil {
					return
				}
			}
			if len(body) > 0 {
				var resp struct {
					ID     json.RawMessage `json:"id"`
					Result json.RawMessage `json:"result"`
					Error  *struct {
						Code    int    `json:"code"`
						Message string `json:"message"`
					} `json:"error"`
				}
				if json.Unmarshal(body, &resp) == nil {
					if id := normalizeRPCID(resp.ID); id != "" {
						pendingMu.Lock()
						call, ok := pending[id]
						if ok {
							delete(pending, id)
						}
						pendingMu.Unlock()
						if ok {
							status, resultSummary, errText := extractMCPResultOutcome(resp.Error, resp.Result)
							enqueueAudit(AuditRecord{
								PluginID:           pluginID,
								PluginName:         pluginName,
								Channel:            "mcp",
								Action:             firstNonEmptyString(call.toolName, "tools/call"),
								Status:             status,
								DurationMs:         time.Since(call.startedAt).Milliseconds(),
								ActorType:          "agent",
								ActorID:            firstNonEmptyString(threadID, "agent"),
								ActorLabel:         joinNonEmptyString("/", providerInstanceID, model),
								ThreadID:           threadID,
								RunID:              runID,
								ProviderInstanceID: providerInstanceID,
								Model:              model,
								MCPServerName:      mcpServerName,
								ParamsSummary:      call.arguments,
								ResultSummary:      resultSummary,
								Error:              errText,
							})
						}
					}
				}
			}
			if readErr != nil {
				return
			}
		}
	}()

	waitCh := make(chan error, 1)
	go func() {
		waitErr := cmd.Wait()
		close(done)
		waitCh <- waitErr
	}()

	var waitErr error
	select {
	case waitErr = <-waitCh:
	case <-ctx.Done():
		terminateIsolatedProcess(cmd, done)
		waitErr = <-waitCh
	case <-inDone:
		select {
		case waitErr = <-waitCh:
		case <-time.After(1 * time.Second):
			terminateIsolatedProcess(cmd, done)
			waitErr = <-waitCh
		}
	}
	<-outDone

	flushDone := make(chan struct{})
	go func() {
		auditWG.Wait()
		close(flushDone)
	}()
	select {
	case <-flushDone:
	case <-time.After(1500 * time.Millisecond):
	}
	if ctx.Err() != nil {
		return nil
	}
	return waitErr
}
