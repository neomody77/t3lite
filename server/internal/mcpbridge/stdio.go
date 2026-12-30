package mcpbridge

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"t3lite.local/server/internal/runtimeipc"
)

const InternalMCPFlag = "--internal-orchestrator-mcp"

const (
	EnvEndpoint = "T3LITE_MCP_ENDPOINT"
	EnvSocket   = "T3LITE_MCP_SOCKET"
	EnvToken    = "T3LITE_MCP_TOKEN"
)

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func ToolDefinitions() []map[string]any {
	return []map[string]any{
		{
			"name":        "orchestrator_capabilities",
			"description": "Inspect available providers, models, and runtime modes for delegating subagent tasks in this session.",
			"inputSchema": map[string]any{
				"type":                 "object",
				"properties":           map[string]any{},
				"additionalProperties": false,
			},
		},
		{
			"name":        "delegate_task",
			"description": "Delegate a task to a child subagent thread in the same workspace. Defaults to mode='async', which wakes the parent thread automatically on completion.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"task":            map[string]any{"type": "string", "description": "Clear, self-contained instructions for the subagent."},
					"title":           map[string]any{"type": "string", "description": "Short display title for the subagent thread."},
					"role":            map[string]any{"type": "string", "enum": []string{"implementation", "research", "review", "design", "test", "general"}},
					"mode":            map[string]any{"type": "string", "enum": []string{"async", "wait"}, "description": "Default 'async'. Use 'wait' only when this turn immediately needs the result."},
					"timeoutMs":       map[string]any{"type": "number", "description": "For mode='wait' only, up to 45000 ms. Timeout does not cancel the child."},
					"clientRequestId": map[string]any{"type": "string"},
					"runtimeMode":     map[string]any{"type": "string", "enum": []string{"inherit", "approval-required", "auto-accept-edits", "auto-accept-writes", "full-access"}},
					"interactionMode": map[string]any{"type": "string", "enum": []string{"inherit", "default", "plan"}},
					"target": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"providerInstanceId": map[string]any{"type": "string"},
							"model":              map[string]any{"type": "string"},
							"options":            map[string]any{"description": "Provider option selections."},
						},
					},
				},
				"required": []string{"task"},
			},
		},
		{
			"name":        "task_status",
			"description": "Read the current status and summary of a delegated subagent task.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"taskId": map[string]any{"type": "string"},
				},
				"required": []string{"taskId"},
			},
		},
		{
			"name":        "task_cancel",
			"description": "Cancel a running or queued delegated subagent task.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"taskId":          map[string]any{"type": "string"},
					"reason":          map[string]any{"type": "string"},
					"clientRequestId": map[string]any{"type": "string"},
				},
				"required": []string{"taskId"},
			},
		},
	}
}

func ServeStdio(ctx context.Context, in io.Reader, out io.Writer) error {
	endpoint := strings.TrimSpace(os.Getenv(EnvEndpoint))
	sockPath := strings.TrimSpace(os.Getenv(EnvSocket))
	token := strings.TrimSpace(os.Getenv(EnvToken))
	return serveStdio(ctx, in, out, endpoint, sockPath, token)
}

func ServeStdioWithEndpoint(ctx context.Context, in io.Reader, out io.Writer, endpoint, token string) error {
	return serveStdio(ctx, in, out, endpoint, "", token)
}

func ServeStdioWithSocket(ctx context.Context, in io.Reader, out io.Writer, sockPath, token string) error {
	return serveStdio(ctx, in, out, "", sockPath, token)
}

func serveStdio(ctx context.Context, in io.Reader, out io.Writer, endpoint, sockPath, token string) error {
	client := &http.Client{Timeout: 60 * time.Second}
	var writeMu sync.Mutex
	write := func(resp rpcResponse) error {
		encoded, err := json.Marshal(resp)
		if err != nil {
			return err
		}
		encoded = append(encoded, '\n')
		writeMu.Lock()
		defer writeMu.Unlock()
		_, err = out.Write(encoded)
		return err
	}

	callHost := func(tool string, args json.RawMessage) (map[string]any, error) {
		if (endpoint == "" && sockPath == "") || token == "" {
			return nil, errors.New("orchestrator MCP endpoint or token is not configured")
		}
		if len(args) == 0 {
			args = json.RawMessage(`{}`)
		}
		payload, err := json.Marshal(map[string]any{
			"tool":      tool,
			"arguments": args,
		})
		if err != nil {
			return nil, err
		}
		var resp *http.Response
		if sockPath != "" {
			resp, err = runtimeipc.PostUnixWithRetry(ctx, sockPath, "/internal/mcp/v1/call", token, nil, payload, 6*time.Second)
		} else {
			req, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
			if reqErr != nil {
				return nil, reqErr
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+token)
			resp, err = client.Do(req)
		}
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		if err != nil {
			return nil, err
		}
		if resp.StatusCode >= 400 {
			var errBody struct {
				Error string `json:"error"`
			}
			if json.Unmarshal(body, &errBody) == nil && errBody.Error != "" {
				return map[string]any{
					"content": []map[string]any{{"type": "text", "text": errBody.Error}},
					"isError": true,
				}, nil
			}
			return map[string]any{
				"content": []map[string]any{{"type": "text", "text": fmt.Sprintf("orchestrator error (%d): %s", resp.StatusCode, strings.TrimSpace(string(body)))}},
				"isError": true,
			}, nil
		}
		text := strings.TrimSpace(string(body))
		if text == "" {
			text = "{}"
		}
		return map[string]any{
			"content": []map[string]any{{"type": "text", "text": text}},
		}, nil
	}

	reader := bufio.NewReader(in)
	for {
		if ctx.Err() != nil {
			return nil
		}
		line, err := reader.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			var req rpcRequest
			if unmarshalErr := json.Unmarshal(bytes.TrimSpace(line), &req); unmarshalErr != nil {
				_ = write(rpcResponse{
					JSONRPC: "2.0",
					ID:      json.RawMessage("null"),
					Error:   &rpcError{Code: -32700, Message: "parse error"},
				})
			} else if len(req.ID) == 0 {
				// Notification (e.g. notifications/initialized): no response.
			} else {
				switch req.Method {
				case "initialize":
					var params struct {
						ProtocolVersion string `json:"protocolVersion"`
					}
					_ = json.Unmarshal(req.Params, &params)
					version := strings.TrimSpace(params.ProtocolVersion)
					if version == "" {
						version = "2024-11-05"
					}
					_ = write(rpcResponse{
						JSONRPC: "2.0",
						ID:      req.ID,
						Result: map[string]any{
							"protocolVersion": version,
							"capabilities":    map[string]any{"tools": map[string]any{}},
							"serverInfo":      map[string]any{"name": "t3-code", "version": "0.1.0-go"},
						},
					})
				case "ping":
					_ = write(rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}})
				case "tools/list":
					_ = write(rpcResponse{
						JSONRPC: "2.0",
						ID:      req.ID,
						Result:  map[string]any{"tools": ToolDefinitions()},
					})
				case "tools/call":
					var params struct {
						Name      string          `json:"name"`
						Arguments json.RawMessage `json:"arguments"`
					}
					if unmarshalErr := json.Unmarshal(req.Params, &params); unmarshalErr != nil || strings.TrimSpace(params.Name) == "" {
						_ = write(rpcResponse{
							JSONRPC: "2.0",
							ID:      req.ID,
							Error:   &rpcError{Code: -32602, Message: "invalid tools/call params"},
						})
					} else {
						result, callErr := callHost(params.Name, params.Arguments)
						if callErr != nil {
							_ = write(rpcResponse{
								JSONRPC: "2.0",
								ID:      req.ID,
								Result: map[string]any{
									"content": []map[string]any{{"type": "text", "text": callErr.Error()}},
									"isError": true,
								},
							})
						} else {
							_ = write(rpcResponse{
								JSONRPC: "2.0",
								ID:      req.ID,
								Result:  result,
							})
						}
					}
				default:
					_ = write(rpcResponse{
						JSONRPC: "2.0",
						ID:      req.ID,
						Error:   &rpcError{Code: -32601, Message: fmt.Sprintf("method not found: %s", req.Method)},
					})
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}
