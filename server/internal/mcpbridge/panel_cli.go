package mcpbridge

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

func resolvePanelCLIPath(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("path is required")
	}
	if strings.HasPrefix(trimmed, "/") || trimmed == "~" || strings.HasPrefix(trimmed, "~/") || strings.HasPrefix(trimmed, `~\`) {
		return trimmed, nil
	}
	cwd, err := os.Getwd()
	if err != nil {
		return trimmed, nil
	}
	return filepath.Abs(filepath.Join(cwd, trimmed))
}

func RunPanelCLI(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		_, err := fmt.Fprintln(stdout, strings.Join([]string{
			"Usage:",
			"  t3lite panel open <path> [--title <label>] [--no-focus]",
			"  t3lite panel open --path <path> [--title <label>] [--no-focus]",
		}, "\n"))
		return err
	}
	sub := args[0]
	rest := args[1:]
	if sub != "open" {
		return fmt.Errorf("unknown panel subcommand: %s (expected open)", sub)
	}

	var positional []string
	var flagsOnly []string
	for i := 0; i < len(rest); i++ {
		if strings.HasPrefix(rest[i], "-") {
			flagsOnly = append(flagsOnly, rest[i])
			if rest[i] != "--no-focus" && rest[i] != "-no-focus" && !strings.Contains(rest[i], "=") && i+1 < len(rest) && !strings.HasPrefix(rest[i+1], "-") {
				flagsOnly = append(flagsOnly, rest[i+1])
				i++
			}
		} else {
			positional = append(positional, rest[i])
		}
	}

	fs := flag.NewFlagSet("panel open", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	pathFlag := fs.String("path", "", "directory or file path to open in the sidebar")
	titleFlag := fs.String("title", "", "optional tab label")
	noFocus := fs.Bool("no-focus", false, "do not switch focus to the opened tab")
	if err := fs.Parse(flagsOnly); err != nil {
		return err
	}

	rawPath := strings.TrimSpace(*pathFlag)
	if rawPath == "" && len(positional) > 0 {
		rawPath = strings.TrimSpace(positional[0])
	}
	if rawPath == "" {
		return errors.New("panel open requires <path>")
	}
	resolved, err := resolvePanelCLIPath(rawPath)
	if err != nil {
		return err
	}

	endpoint := firstEnv(EnvOrchestratorEndpoint, EnvEndpoint)
	sockPath := firstEnv(EnvOrchestratorSocket, EnvSocket)
	token := firstEnv(EnvOrchestratorToken, EnvToken)

	params := map[string]any{
		"path":  resolved,
		"focus": !*noFocus,
	}
	if title := strings.TrimSpace(*titleFlag); title != "" {
		params["title"] = title
	}

	body, status, err := callOrchestratorHTTP(ctx, endpoint, sockPath, token, "panel_open", params)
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
		return fmt.Errorf("panel error (%d): %s", status, strings.TrimSpace(string(body)))
	}
	return writePrettyJSON(stdout, body)
}
