package main

import (
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"

	"t3lite.local/server/internal/clientlogs"
)

func runClientLogs(args []string) error {
	usage := errors.New("usage: t3lite client-logs <list|pull grant-code|show report-code> [--base-dir dir]")
	if len(args) == 0 {
		return usage
	}
	action, id := args[0], ""
	args = args[1:]
	switch action {
	case "list":
	case "pull", "show":
		if len(args) == 0 || len(args[0]) != 20 {
			return usage
		}
		id, args = args[0], args[1:]
	default:
		return usage
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	flags := flag.NewFlagSet("client-logs", flag.ContinueOnError)
	base := flags.String("base-dir", filepath.Join(home, ".local", "share", "t3lite-go", "host"), "host data directory")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return usage
	}
	out, err := clientlogs.Query(*base, action, id)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(out)
}
