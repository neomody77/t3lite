package workbench

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
)

type editorDefinition struct {
	commands, base []string
	style          string
}

var editors = map[string]editorDefinition{
	"cursor": {[]string{"cursor"}, []string{"--classic"}, "goto"}, "trae": {[]string{"trae"}, nil, "goto"}, "kiro": {[]string{"kiro"}, []string{"ide"}, "goto"},
	"vscode": {[]string{"code"}, nil, "goto"}, "vscode-insiders": {[]string{"code-insiders"}, nil, "goto"}, "vscodium": {[]string{"codium"}, nil, "goto"}, "zed": {[]string{"zed", "zeditor"}, nil, "direct"}, "antigravity": {[]string{"antigravity-ide", "agy-ide"}, nil, "goto"},
	"idea": {[]string{"idea"}, nil, "line-column"}, "aqua": {[]string{"aqua"}, nil, "line-column"}, "clion": {[]string{"clion"}, nil, "line-column"}, "datagrip": {[]string{"datagrip"}, nil, "line-column"}, "dataspell": {[]string{"dataspell"}, nil, "line-column"}, "goland": {[]string{"goland"}, nil, "line-column"}, "phpstorm": {[]string{"phpstorm"}, nil, "line-column"}, "pycharm": {[]string{"pycharm"}, nil, "line-column"}, "rider": {[]string{"rider"}, nil, "line-column"}, "rubymine": {[]string{"rubymine"}, nil, "line-column"}, "rustrover": {[]string{"rustrover"}, nil, "line-column"}, "webstorm": {[]string{"webstorm"}, nil, "line-column"},
}
var positionSuffix = regexp.MustCompile(`^(.*?):([0-9]+)(?::([0-9]+))?$`)
var colonNumber = regexp.MustCompile(`:[0-9]+(?::|$)`)

func (s *Service) openEditor(ctx context.Context, p Object) error {
	id := text(p["editor"])
	target := s.path(text(p["cwd"]))
	launch := Launch{Target: target, Editor: id}
	if id == "file-manager" {
		command := "xdg-open"
		switch runtime.GOOS {
		case "darwin":
			command = "open"
		case "windows":
			command = "explorer.exe"
		}
		resolved, err := s.cfg.LookPath(command)
		if err != nil {
			return typed("ExternalLauncherUnsupportedEditorError", Object{"editor": id}, err)
		}
		launch.Command = resolved
		launch.Args = []string{target}
		if p["reveal"] == true {
			if !exists(target) {
				return typed("ExternalLauncherRevealTargetMissingError", Object{"editor": id, "target": target}, nil)
			}
			if runtime.GOOS == "darwin" {
				launch.Args = []string{"-R", target}
				launch.Wait = true
			} else {
				launch.Args = []string{filepath.Dir(target)}
			}
		}
	} else {
		definition, ok := editors[id]
		if !ok {
			return typed("ExternalLauncherUnknownEditorError", Object{"editor": id}, nil)
		}
		for _, candidate := range definition.commands {
			if command, err := s.cfg.LookPath(candidate); err == nil {
				launch.Command = command
				break
			}
		}
		if launch.Command == "" {
			return typed("ExternalLauncherCommandNotFoundError", Object{"editor": id, "command": definition.commands[0]}, nil)
		}
		path := target
		line, column := "", ""
		position, explicit := p["position"]
		if explicit {
			pos := obj(position)
			if n := number(pos["line"]); n > 0 {
				line = strconv.Itoa(n)
			}
			if n := number(pos["column"]); n > 0 {
				column = strconv.Itoa(n)
			}
		} else if match := positionSuffix.FindStringSubmatch(target); match != nil {
			path, line, column = match[1], match[2], match[3]
		}
		if id == "zed" && explicit && line != "" {
			collision := target + ":" + line
			if column != "" {
				collision += ":" + column
			}
			if colonNumber.MatchString(target) || exists(collision) {
				line, column = "", ""
			}
		}
		positioned := path
		if line != "" {
			positioned += ":" + line
			if column != "" {
				positioned += ":" + column
			}
		}
		args := []string{target}
		switch definition.style {
		case "direct":
			args = []string{positioned}
		case "goto":
			if st, err := os.Stat(target); err == nil && st.IsDir() {
				args = []string{"--new-window", target}
			} else if explicit && hasNumericColonSegment(target) {
				args = []string{target}
			} else if line != "" {
				args = []string{"--goto", positioned}
			}
		case "line-column":
			if line != "" {
				args = []string{}
				if root := text(p["projectRoot"]); root != "" {
					args = append(args, s.path(root))
				}
				args = append(args, "--line", line)
				if column != "" {
					n, _ := strconv.Atoi(column)
					if n > 0 {
						n--
					}
					args = append(args, "--column", strconv.Itoa(n))
				}
				args = append(args, path)
			}
		}
		launch.Args = append(append([]string{}, definition.base...), args...)
	}
	if err := s.cfg.Launch(ctx, launch); err != nil {
		return typed("ExternalLauncherEditorSpawnError", Object{"editor": id, "target": target, "command": launch.Command, "args": launch.Args, "cause": fmt.Sprintf("%T", err)}, err)
	}
	return nil
}
func hasNumericColonSegment(path string) bool {
	for _, part := range strings.Split(path, ":") {
		if part == "" {
			return true
		}
		if _, err := strconv.ParseFloat(part, 64); err == nil {
			return true
		}
	}
	return false
}
func launchProcess(ctx context.Context, launch Launch) error {
	command := exec.Command(launch.Command, launch.Args...)
	command.Env = []string{}
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "ELECTRON_RUN_AS_NODE=") {
			command.Env = append(command.Env, entry)
		}
	}
	if launch.Wait {
		command = exec.CommandContext(ctx, launch.Command, launch.Args...)
		command.Env = []string{}
		for _, entry := range os.Environ() {
			if !strings.HasPrefix(entry, "ELECTRON_RUN_AS_NODE=") {
				command.Env = append(command.Env, entry)
			}
		}
		return command.Run()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := command.Start(); err != nil {
		return err
	}
	go func() { _ = command.Wait() }()
	return nil
}
