package mcpbridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"t3lite.local/server/internal/runtimeipc"
)

const (
	EnvOrchestratorEndpoint = "T3LITE_ORCHESTRATOR_ENDPOINT"
	EnvOrchestratorSocket   = "T3LITE_ORCHESTRATOR_SOCKET"
	EnvOrchestratorToken    = "T3LITE_ORCHESTRATOR_TOKEN"
)

func firstEnv(keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

func callOrchestratorHTTP(ctx context.Context, endpoint, sockPath, token, tool string, args map[string]any) ([]byte, int, error) {
	if (endpoint == "" && sockPath == "") || token == "" {
		return nil, 0, errors.New("orchestrator endpoint/socket or token is not configured")
	}
	if args == nil {
		args = map[string]any{}
	}
	payload, err := json.Marshal(map[string]any{
		"tool":      tool,
		"arguments": args,
	})
	if err != nil {
		return nil, 0, err
	}
	var resp *http.Response
	if sockPath != "" {
		resp, err = runtimeipc.PostUnixWithRetry(ctx, sockPath, "/internal/mcp/v1/call", token, nil, payload, 90*time.Second)
	} else {
		client := &http.Client{Timeout: 90 * time.Second}
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
		if reqErr != nil {
			return nil, 0, reqErr
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err = client.Do(req)
	}
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	return body, resp.StatusCode, nil
}

func writePrettyJSON(w io.Writer, raw []byte) error {
	var parsed any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		_, writeErr := fmt.Fprintf(w, "%s\n", strings.TrimSpace(string(raw)))
		return writeErr
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(parsed)
}

func RunTaskCLI(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		_, err := fmt.Fprintln(stdout, strings.Join([]string{
			"Usage:",
			"  t3lite task capabilities",
			"  t3lite task delegate --prompt <text> [--title <t>] [--role <r>] [--mode async|wait] [--provider <id>] [--model <m>] [--runtime-mode <rm>] [--interaction-mode <im>] [--wait-sec <n>] [--json '<json>'] [--stdin]",
			"  t3lite task status <taskId> [--wait-sec <n>]",
			"  t3lite task cancel <taskId> [--reason <text>]",
		}, "\n"))
		return err
	}
	sub := args[0]
	rest := args[1:]
	endpoint := firstEnv(EnvOrchestratorEndpoint, EnvEndpoint)
	sockPath := firstEnv(EnvOrchestratorSocket, EnvSocket)
	token := firstEnv(EnvOrchestratorToken, EnvToken)

	var tool string
	params := map[string]any{}

	switch sub {
	case "capabilities":
		tool = "orchestrator_capabilities"
	case "delegate":
		tool = "delegate_task"
		fs := flag.NewFlagSet("task delegate", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		prompt := fs.String("prompt", "", "task prompt")
		taskText := fs.String("task", "", "task prompt alias")
		title := fs.String("title", "", "short thread title")
		role := fs.String("role", "", "role")
		mode := fs.String("mode", "async", "async or wait")
		providerID := fs.String("provider", "", "provider instance id")
		model := fs.String("model", "", "model slug")
		runtimeMode := fs.String("runtime-mode", "", "runtime mode")
		interactionMode := fs.String("interaction-mode", "", "interaction mode")
		waitSec := fs.Int("wait-sec", 0, "wait timeout seconds for mode=wait")
		rawJSON := fs.String("json", "", "raw JSON payload")
		useStdin := fs.Bool("stdin", false, "read JSON payload from stdin")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		if *rawJSON != "" {
			if err := json.Unmarshal([]byte(*rawJSON), &params); err != nil {
				return fmt.Errorf("invalid --json: %w", err)
			}
		} else if *useStdin {
			data, err := io.ReadAll(io.LimitReader(os.Stdin, 2<<20))
			if err != nil {
				return err
			}
			if len(bytes.TrimSpace(data)) > 0 {
				if err := json.Unmarshal(data, &params); err != nil {
					return fmt.Errorf("invalid stdin JSON: %w", err)
				}
			}
		}
		effectiveTask := strings.TrimSpace(*prompt)
		if effectiveTask == "" {
			effectiveTask = strings.TrimSpace(*taskText)
		}
		if effectiveTask != "" {
			params["task"] = effectiveTask
		}
		if strings.TrimSpace(fmt.Sprint(params["task"])) == "" || params["task"] == nil {
			return errors.New("delegate requires --prompt (or task field in --json)")
		}
		if *title != "" {
			params["title"] = *title
		}
		if *role != "" {
			params["role"] = *role
		}
		if _, hasMode := params["mode"]; !hasMode || *mode != "async" {
			params["mode"] = *mode
		}
		if *runtimeMode != "" {
			params["runtimeMode"] = *runtimeMode
		}
		if *interactionMode != "" {
			params["interactionMode"] = *interactionMode
		}
		if *waitSec > 0 {
			params["timeoutMs"] = float64(*waitSec * 1000)
			params["mode"] = "wait"
		}
		if *providerID != "" || *model != "" {
			target, _ := params["target"].(map[string]any)
			if target == nil {
				target = map[string]any{}
			}
			if *providerID != "" {
				target["providerInstanceId"] = *providerID
			}
			if *model != "" {
				target["model"] = *model
			}
			params["target"] = target
		}
	case "status":
		tool = "task_status"
		var positional []string
		var flagsOnly []string
		for i := 0; i < len(rest); i++ {
			if strings.HasPrefix(rest[i], "-") {
				flagsOnly = append(flagsOnly, rest[i])
				if !strings.Contains(rest[i], "=") && i+1 < len(rest) && !strings.HasPrefix(rest[i+1], "-") {
					flagsOnly = append(flagsOnly, rest[i+1])
					i++
				}
			} else {
				positional = append(positional, rest[i])
			}
		}
		fs := flag.NewFlagSet("task status", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		taskIDFlag := fs.String("task-id", "", "task id")
		_ = fs.Int("wait-sec", 0, "optional wait hint")
		if err := fs.Parse(flagsOnly); err != nil {
			return err
		}
		taskID := strings.TrimSpace(*taskIDFlag)
		if taskID == "" && len(positional) > 0 {
			taskID = strings.TrimSpace(positional[0])
		}
		if taskID == "" {
			return errors.New("status requires <taskId>")
		}
		params["taskId"] = taskID
	case "cancel":
		tool = "task_cancel"
		var positional []string
		var flagsOnly []string
		for i := 0; i < len(rest); i++ {
			if strings.HasPrefix(rest[i], "-") {
				flagsOnly = append(flagsOnly, rest[i])
				if !strings.Contains(rest[i], "=") && i+1 < len(rest) && !strings.HasPrefix(rest[i+1], "-") {
					flagsOnly = append(flagsOnly, rest[i+1])
					i++
				}
			} else {
				positional = append(positional, rest[i])
			}
		}
		fs := flag.NewFlagSet("task cancel", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		taskIDFlag := fs.String("task-id", "", "task id")
		reason := fs.String("reason", "", "cancel reason")
		if err := fs.Parse(flagsOnly); err != nil {
			return err
		}
		taskID := strings.TrimSpace(*taskIDFlag)
		if taskID == "" && len(positional) > 0 {
			taskID = strings.TrimSpace(positional[0])
		}
		if taskID == "" {
			return errors.New("cancel requires <taskId>")
		}
		params["taskId"] = taskID
		if *reason != "" {
			params["reason"] = *reason
		}
	default:
		return fmt.Errorf("unknown task subcommand: %s (expected capabilities, delegate, status, or cancel)", sub)
	}

	body, status, err := callOrchestratorHTTP(ctx, endpoint, sockPath, token, tool, params)
	if err != nil {
		return err
	}
	if status >= 400 {
		var errBody struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(body, &errBody) == nil && errBody.Error != "" {
			return errors.New(errBody.Error)
		}
		return fmt.Errorf("orchestrator error (%d): %s", status, strings.TrimSpace(string(body)))
	}
	return writePrettyJSON(stdout, body)
}

func RunBoardCLI(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		_, err := fmt.Fprintln(stdout, strings.Join([]string{
			"Usage:",
			"  t3lite board post --sender <name> --text <msg> [--mention <agent>] [--group <g>] [--thread-id <id>]",
			"  t3lite board read [--after-seq <n>] [--limit <n>] [--thread-id <id>]",
		}, "\n"))
		return err
	}
	sub := args[0]
	rest := args[1:]
	endpoint := firstEnv(EnvOrchestratorEndpoint, EnvEndpoint)
	sockPath := firstEnv(EnvOrchestratorSocket, EnvSocket)
	token := firstEnv(EnvOrchestratorToken, EnvToken)

	var tool string
	params := map[string]any{}
	switch sub {
	case "post":
		tool = "board_post"
		fs := flag.NewFlagSet("board post", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		sender := fs.String("sender", "", "sender roster name")
		text := fs.String("text", "", "message text")
		mention := fs.String("mention", "", "comma-separated mentions")
		group := fs.String("group", "", "optional group name")
		threadID := fs.String("thread-id", "", "optional thread id")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		if strings.TrimSpace(*sender) == "" || strings.TrimSpace(*text) == "" {
			return errors.New("board post requires --sender and --text")
		}
		params["sender"] = strings.TrimSpace(*sender)
		params["text"] = strings.TrimSpace(*text)
		if strings.TrimSpace(*group) != "" {
			params["group"] = strings.TrimSpace(*group)
		}
		if strings.TrimSpace(*threadID) != "" {
			params["threadId"] = strings.TrimSpace(*threadID)
		}
		if strings.TrimSpace(*mention) != "" {
			parts := strings.Split(*mention, ",")
			mentions := make([]any, 0, len(parts))
			for _, p := range parts {
				if trimmed := strings.TrimSpace(strings.TrimPrefix(p, "@")); trimmed != "" {
					mentions = append(mentions, trimmed)
				}
			}
			params["mentions"] = mentions
		}
	case "read":
		tool = "board_read"
		fs := flag.NewFlagSet("board read", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		afterSeq := fs.Int64("after-seq", 0, "return messages after sequence")
		limit := fs.Int("limit", 50, "max messages")
		threadID := fs.String("thread-id", "", "optional thread id")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		params["afterSeq"] = float64(*afterSeq)
		params["limit"] = float64(*limit)
		if strings.TrimSpace(*threadID) != "" {
			params["threadId"] = strings.TrimSpace(*threadID)
		}
	default:
		return fmt.Errorf("unknown board subcommand: %s (expected post or read)", sub)
	}
	body, status, err := callOrchestratorHTTP(ctx, endpoint, sockPath, token, tool, params)
	if err != nil {
		return err
	}
	if status >= 400 {
		var errBody struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(body, &errBody) == nil && errBody.Error != "" {
			return errors.New(errBody.Error)
		}
		return fmt.Errorf("orchestrator error (%d): %s", status, strings.TrimSpace(string(body)))
	}
	return writePrettyJSON(stdout, body)
}

func RunThreadCLI(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		_, err := fmt.Fprintln(stdout, strings.Join([]string{
			"Usage:",
			"  t3lite thread read <threadId> [--limit <n>] [--max-bytes <n>]",
		}, "\n"))
		return err
	}
	sub := args[0]
	rest := args[1:]
	if sub != "read" {
		return fmt.Errorf("unknown thread subcommand: %s (expected read)", sub)
	}
	var positional []string
	var flagsOnly []string
	for i := 0; i < len(rest); i++ {
		if strings.HasPrefix(rest[i], "-") {
			flagsOnly = append(flagsOnly, rest[i])
			if !strings.Contains(rest[i], "=") && i+1 < len(rest) && !strings.HasPrefix(rest[i+1], "-") {
				flagsOnly = append(flagsOnly, rest[i+1])
				i++
			}
		} else {
			positional = append(positional, rest[i])
		}
	}
	fs := flag.NewFlagSet("thread read", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	threadIDFlag := fs.String("thread-id", "", "thread id")
	limit := fs.Int("limit", 20, "max messages to return (1-100)")
	maxBytes := fs.Int("max-bytes", 65536, "max response text bytes (1024-262144)")
	if err := fs.Parse(flagsOnly); err != nil {
		return err
	}
	threadID := strings.TrimSpace(*threadIDFlag)
	if threadID == "" && len(positional) > 0 {
		threadID = strings.TrimSpace(positional[0])
	}
	if threadID == "" {
		return errors.New("thread read requires <threadId>")
	}
	params := map[string]any{
		"threadId": threadID,
		"limit":    float64(*limit),
		"maxBytes": float64(*maxBytes),
	}
	endpoint := firstEnv(EnvOrchestratorEndpoint, EnvEndpoint)
	sockPath := firstEnv(EnvOrchestratorSocket, EnvSocket)
	token := firstEnv(EnvOrchestratorToken, EnvToken)
	body, status, err := callOrchestratorHTTP(ctx, endpoint, sockPath, token, "thread_read", params)
	if err != nil {
		return err
	}
	if status >= 400 {
		var errBody struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(body, &errBody) == nil && errBody.Error != "" {
			return errors.New(errBody.Error)
		}
		return fmt.Errorf("orchestrator error (%d): %s", status, strings.TrimSpace(string(body)))
	}
	return writePrettyJSON(stdout, body)
}
