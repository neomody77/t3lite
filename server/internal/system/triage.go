package system

import (
	"context"
	"crypto/rand"
	_ "embed"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

//go:embed triage-playbook.md
var triagePlaybook string

func (s *Service) prepareTriage(ctx context.Context, p Object) (Object, error) {
	if e := ctx.Err(); e != nil {
		return nil, &Error{Object{"_tag": "ServerPrepareTriageError", "cause": e.Error()}}
	}
	root, e := os.OpenRoot(s.config.BaseDir)
	if e != nil {
		return nil, &Error{Object{"_tag": "ServerPrepareTriageError", "cause": e.Error()}}
	}
	defer root.Close()
	relative := filepath.Join("userdata", "triage", "session-"+rand.Text())
	if e = root.MkdirAll(relative, 0700); e != nil {
		return nil, &Error{Object{"_tag": "ServerPrepareTriageError", "cause": e.Error()}}
	}
	directory := filepath.Join(s.config.BaseDir, relative)
	contextFile := filepath.Join(directory, "context.md")
	promptFile := filepath.Join(directory, "triage-playbook.md")
	client := obj(p["client"])
	description := text(client["label"])
	if description == "" {
		description = "an unknown client"
	}
	for _, key := range []string{"appVersion", "os", "browser"} {
		if v := text(client[key]); v != "" {
			description += " " + v
		}
	}
	contents := fmt.Sprintf("# T3Lite triage context\n\nGenerated at: %s\nClient: %s\nOS: %s %s\nGo: %s\nServer: running (pid %d, version %s); this session runs inside it\nState directory: %s\nDatabase: %s\nSettings: %s\nLogs: %s\nSource clone: unavailable; no source clone was requested by the Go host.\n", now(), description, runtime.GOOS, runtime.GOARCH, runtime.Version(), os.Getpid(), text(s.config.Environment["serverVersion"]), filepath.Join(s.config.BaseDir, "userdata"), filepath.Join(s.config.BaseDir, "userdata", "go-state.sqlite"), filepath.Join(s.config.BaseDir, "userdata", "settings.json"), filepath.Join(s.config.BaseDir, "userdata", "logs"))
	seed := "A T3Lite user is having a problem with their install and started this session from the T3Lite app.\n\nMachine facts are in the triage context file:\n\n    " + contextFile + "\n\nFollow the playbook below. The message that sent you here may already describe what went wrong; if it does not, start by asking.\n\n---\n\n" + triagePlaybook
	if e = root.WriteFile(filepath.Join(relative, "context.md"), []byte(contents), 0600); e == nil {
		e = root.WriteFile(filepath.Join(relative, "triage-playbook.md"), []byte(seed), 0600)
	}
	if e != nil {
		return nil, &Error{Object{"_tag": "ServerPrepareTriageError", "cause": e.Error()}}
	}
	u := url.URL{Path: promptFile}
	destination := u.EscapedPath()
	destination = strings.ReplaceAll(strings.ReplaceAll(destination, "(", "%28"), ")", "%29")
	return Object{"prompt": "Read [triage-playbook.md](" + destination + ") and follow it. "}, nil
}
