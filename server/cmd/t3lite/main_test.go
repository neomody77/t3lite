package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTailcatPairingFileRequiresTailcatServer(t *testing.T) {
	previous := os.Args
	defer func() { os.Args = previous }()
	for _, args := range [][]string{{"server"}, {"auth", "pairing", "create", "--tailcat"}, {"server", "--tailcat", "--ttl=0"}} {
		base := filepath.Join(t.TempDir(), "unused")
		os.Args = append([]string{"t3lite-go"}, args...)
		os.Args = append(os.Args, "--base-dir", base, "--tailcat-pairing-file", filepath.Join(base, "link"), "--public-url", "invalid")
		if err := run(); err == nil || !strings.HasPrefix(err.Error(), "--tailcat-pairing-file requires") {
			t.Fatal("expected pairing option rejection before other configuration or state")
		}
		if _, err := os.Stat(base); !os.IsNotExist(err) {
			t.Fatal("unexpected host state")
		}
	}
}

func TestTimelineRepairCLIRequiresExplicitTargetAndExistingStore(t *testing.T) {
	for _, withTarget := range []bool{false, true} {
		t.Run(map[bool]string{false: "missing-target", true: "missing-store"}[withTarget], func(t *testing.T) {
			base := filepath.Join(t.TempDir(), "must-not-be-created")
			previous := os.Args
			defer func() { os.Args = previous }()
			os.Args = []string{"t3lite-go", "repair-timeline-ordinals", "--base-dir", base}
			if withTarget {
				os.Args = append(os.Args, "--thread-id", "thread")
			}
			if err := run(); err == nil {
				t.Fatal("repair accepted incomplete explicit target")
			}
			if _, err := os.Stat(base); !os.IsNotExist(err) {
				t.Fatal("invalid repair created host state")
			}
		})
	}
}

func TestPublicURLFlagRejectsInvalidOriginBeforeStateOrListener(t *testing.T) {
	for _, raw := range []string{"https://user:fixture@example.test", "https://example.test/path", "https://example.test?", "https://example.test#", "file:///tmp/fixture", "https://example.test:65536"} {
		t.Run(raw, func(t *testing.T) {
			base := filepath.Join(t.TempDir(), "must-not-be-created")
			previous := os.Args
			os.Args = []string{"t3lite-go", "server", "--base-dir", base, "--public-url", raw}
			defer func() { os.Args = previous }()
			err := run()
			if err == nil || !strings.Contains(err.Error(), "--public-url must be a pure HTTP(S) origin") {
				t.Fatal("invalid public URL did not fail before startup", err)
			}
			if strings.Contains(err.Error(), raw) {
				t.Fatal("error echoed raw URL components")
			}
			if _, err = os.Stat(base); !os.IsNotExist(err) {
				t.Fatal("invalid public origin wrote host state")
			}
		})
	}
}
func TestAuthCLIRecognizesPublicURLAndPreservesDefault(t *testing.T) {
	for _, public := range []string{"", "https://Public.Example.test:443/", "http://10.0.2.2:49200"} {
		t.Run(public, func(t *testing.T) {
			base := t.TempDir()
			output, err := os.CreateTemp(t.TempDir(), "cli-output-*")
			if err != nil {
				t.Fatal(err)
			}
			defer output.Close()
			previousArgs, previousOut := os.Args, os.Stdout
			os.Args = []string{"t3lite-go", "auth", "session", "list", "--base-dir", base}
			if public != "" {
				os.Args = append(os.Args, "--public-url", public)
			}
			os.Stdout = output
			defer func() { os.Args, os.Stdout = previousArgs, previousOut }()
			if err = run(); err != nil {
				t.Fatal(err)
			}
			if _, err = output.Seek(0, io.SeekStart); err != nil {
				t.Fatal(err)
			}
			var sessions []any
			if err = json.NewDecoder(output).Decode(&sessions); err != nil || len(sessions) != 0 {
				t.Fatal("isolated CLI list failed", err)
			}
		})
	}
}
