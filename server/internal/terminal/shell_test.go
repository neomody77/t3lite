package terminal

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestAccountShellFormats(t *testing.T) {
	for _, tc := range []struct{ platform, record, want string }{
		{"darwin", "name: example\nuid: 501\nshell: /bin/zsh\ndir: /tmp\n", "/bin/zsh"},
		{"linux", "example:x:501:20::/tmp:/usr/bin/fish\n", "/usr/bin/fish"},
		{"linux", "other:x:500:20::/tmp:/bin/bash\n", ""},
		{"darwin", "name: example\n", ""},
	} {
		if got := parseAccountShell(tc.platform, "501", tc.record); got != tc.want {
			t.Errorf("%s: shell %q, want %q", tc.platform, got, tc.want)
		}
	}
}

func TestAccountShellPrecedence(t *testing.T) {
	t.Setenv("T3CODE_TERMINAL_SHELL", "")
	for _, inherited := range []string{"", "/bin/sh"} {
		t.Setenv("SHELL", inherited)
		if got := defaultShell(func() string { return "/bin/bash" }); got != "/bin/bash" {
			t.Fatalf("service SHELL=%q overrode account: %s", inherited, got)
		}
	}
	if got := defaultShell(func() string { return "/missing/shell" }); got != "/bin/sh" {
		t.Fatalf("unavailable account shell: %s", got)
	}
	t.Setenv("T3CODE_TERMINAL_SHELL", "/bin/sh")
	if got := defaultShell(func() string { t.Fatal("unnecessary lookup"); return "" }); got != "/bin/sh" {
		t.Fatal(got)
	}
}

func TestTerminalUsesLoginShellWithSanitizedEnvironment(t *testing.T) {
	t.Setenv("T3CODE_TERMINAL_SHELL", "")
	t.Setenv("SHELL", "/bin/sh")
	login := accountShell()
	if login != "/bin/zsh" && login != "/bin/bash" {
		t.Skip("requires an account configured with /bin/zsh or /bin/bash")
	}
	cwd := t.TempDir()
	m, err := New(Config{BaseDir: cwd})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	p := map[string]any{"threadId": "fixture", "terminalId": "pty", "cwd": cwd, "env": map[string]any{"HOME": cwd, "ZDOTDIR": cwd, "ENV": "", "BASH_ENV": "", "SHELL": "/bin/sh"}}
	invoke(t, m, "terminal.open", p)
	ch, err := m.Subscribe(ctx, "terminal.observe", p)
	if err != nil {
		t.Fatal(err)
	}
	p["data"] = "printf 'selected=%s actual=%s\\n' \"$SHELL\" \"$0\"\n"
	invoke(t, m, "terminal.write", p)
	var output strings.Builder
	eventUntil(t, ctx, ch, func(ev map[string]any) bool {
		if ev["type"] == "output" {
			output.WriteString(ev["data"].(string))
		}
		return strings.Contains(output.String(), "selected="+login+" actual="+login)
	})
}
