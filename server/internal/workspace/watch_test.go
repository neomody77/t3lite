package workspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestWatchDirectoryLifecycle(t *testing.T) {
	prevInterval := watchPollInterval
	watchPollInterval = 25 * time.Millisecond
	t.Cleanup(func() { watchPollInterval = prevInterval })

	root := t.TempDir()
	sub := filepath.Join(root, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	svc, err := New(Config{BaseDir: root})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events := make(chan map[string]any, 16)
	done := make(chan error, 1)
	go func() {
		done <- svc.WatchDirectory(ctx, map[string]any{
			"path":           root,
			"subdirectories": []any{"sub", "../escape", "/abs", "sub"},
		}, func(v any) error {
			events <- v.(map[string]any)
			return nil
		})
	}()

	waitEvent := func(label string) map[string]any {
		t.Helper()
		select {
		case ev := <-events:
			return ev
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for %s event", label)
			return nil
		}
	}

	baseline := waitEvent("baseline")
	if got := baseline["changedPaths"].([]string); len(got) != 0 {
		t.Fatalf("expected empty baseline changedPaths, got %v", got)
	}
	baseRev := baseline["revision"].(string)

	// Add file in root.
	fileA := filepath.Join(root, "a.txt")
	if err := os.WriteFile(fileA, []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	added := waitEvent("add")
	if added["revision"].(string) == baseRev {
		t.Fatalf("expected revision change after add")
	}
	if !slices.Contains(added["changedPaths"].([]string), "a.txt") {
		t.Fatalf("expected a.txt in changedPaths, got %v", added["changedPaths"])
	}

	// Modify file in place with distinct size/mtime.
	if err := os.WriteFile(fileA, []byte("v2-updated"), 0o644); err != nil {
		t.Fatal(err)
	}
	modified := waitEvent("modify")
	if !slices.Contains(modified["changedPaths"].([]string), "a.txt") {
		t.Fatalf("expected a.txt in changedPaths on modify, got %v", modified["changedPaths"])
	}

	// Add file inside watched subdirectory.
	fileSub := filepath.Join(sub, "nested.txt")
	if err := os.WriteFile(fileSub, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	subEv := waitEvent("subdir add")
	if !slices.Contains(subEv["changedPaths"].([]string), "sub/nested.txt") {
		t.Fatalf("expected sub/nested.txt in changedPaths, got %v", subEv["changedPaths"])
	}

	// Delete file in root.
	if err := os.Remove(fileA); err != nil {
		t.Fatal(err)
	}
	deleted := waitEvent("delete")
	if !slices.Contains(deleted["changedPaths"].([]string), "a.txt") {
		t.Fatalf("expected a.txt in changedPaths on delete, got %v", deleted["changedPaths"])
	}

	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("watcher did not stop after cancel")
	}
}

func TestWatchDirectoryErrors(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "plain.txt")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	svc, err := New(Config{BaseDir: root})
	if err != nil {
		t.Fatal(err)
	}
	send := func(any) error { return nil }

	missingErr := svc.WatchDirectory(context.Background(), map[string]any{
		"path": filepath.Join(root, "does-not-exist"),
	}, send)
	var we *Error
	if !errors.As(missingErr, &we) || we.Category != "workspace_root_not_found" {
		t.Fatalf("expected workspace_root_not_found, got %v", missingErr)
	}

	notDirErr := svc.WatchDirectory(context.Background(), map[string]any{
		"path": file,
	}, send)
	if !errors.As(notDirErr, &we) || we.Category != "workspace_root_not_directory" {
		t.Fatalf("expected workspace_root_not_directory, got %v", notDirErr)
	}
}
