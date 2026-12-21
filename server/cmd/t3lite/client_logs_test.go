package main

import (
	"os"
	"path/filepath"
	"t3lite.local/server/internal/clientlogs"
	"testing"
)

func TestClientLogsCommand(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "userdata")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "environment-id"), []byte("cli"), 0600); err != nil {
		t.Fatal(err)
	}
	h := clientlogs.Start(base, "cli")
	defer h.Close()
	if err := runClientLogs([]string{"list", "--base-dir", base}); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{nil, {"dump"}, {"pull"}, {"show", "bad"}, {"list", "extra"}} {
		if runClientLogs(args) == nil {
			t.Fatalf("accepted %v", args)
		}
	}
}
