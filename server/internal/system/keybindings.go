package system

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"unicode/utf8"
)

//go:embed default-keybindings.json
var defaultKeybindingsJSON []byte
var bindingDefaults struct {
	Rules    []Object `json:"rules"`
	Commands []string `json:"commands"`
}

func init() {
	if err := json.Unmarshal(defaultKeybindingsJSON, &bindingDefaults); err != nil {
		panic(err)
	}
}

var scriptCommand = regexp.MustCompile(`^script\.[a-z0-9][a-z0-9-]{0,23}\.run$`)
var whenIdentifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*`)

func shortcut(key string) (Object, error) {
	tokens := strings.Split(strings.ToLower(key), "+")
	for i := range tokens {
		tokens[i] = strings.TrimSpace(tokens[i])
	}
	empty := 0
	for len(tokens) > 0 && tokens[len(tokens)-1] == "" {
		tokens = tokens[:len(tokens)-1]
		empty++
	}
	if empty == 2 {
		tokens = append(tokens, "+")
	} else if empty != 0 {
		return nil, errors.New("invalid shortcut")
	}
	out := Object{"key": "", "metaKey": false, "ctrlKey": false, "shiftKey": false, "altKey": false, "modKey": false}
	for _, t := range tokens {
		switch t {
		case "cmd", "meta":
			out["metaKey"] = true
		case "ctrl", "control":
			out["ctrlKey"] = true
		case "shift":
			out["shiftKey"] = true
		case "alt", "option":
			out["altKey"] = true
		case "mod":
			out["modKey"] = true
		default:
			if t == "" || out["key"] != "" {
				return nil, errors.New("invalid shortcut")
			}
			if t == "space" {
				t = " "
			}
			if t == "esc" {
				t = "escape"
			}
			out["key"] = t
		}
	}
	if out["key"] == "" {
		return nil, errors.New("shortcut requires a key")
	}
	return out, nil
}

type whenParser struct {
	tokens []string
	i      int
}

func parseWhen(expr string) (Object, error) {
	p := whenParser{}
	for len(expr) > 0 {
		expr = strings.TrimSpace(expr)
		if expr == "" {
			break
		}
		token := ""
		if strings.HasPrefix(expr, "&&") || strings.HasPrefix(expr, "||") {
			token = expr[:2]
		} else if strings.ContainsRune("!()", rune(expr[0])) {
			token = expr[:1]
		} else {
			token = whenIdentifier.FindString(expr)
		}
		if token == "" {
			return nil, errors.New("invalid when expression")
		}
		p.tokens = append(p.tokens, token)
		expr = expr[len(token):]
	}
	n, err := p.or(0)
	if err != nil || p.i != len(p.tokens) {
		return nil, errors.New("invalid when expression")
	}
	return n, nil
}
func (p *whenParser) peek() string {
	if p.i >= len(p.tokens) {
		return ""
	}
	return p.tokens[p.i]
}
func (p *whenParser) or(depth int) (Object, error) {
	left, e := p.and(depth)
	if e != nil {
		return nil, e
	}
	for p.peek() == "||" {
		p.i++
		right, e := p.and(depth)
		if e != nil {
			return nil, e
		}
		left = Object{"type": "or", "left": left, "right": right}
	}
	return left, nil
}
func (p *whenParser) and(depth int) (Object, error) {
	left, e := p.unary(depth)
	if e != nil {
		return nil, e
	}
	for p.peek() == "&&" {
		p.i++
		right, e := p.unary(depth)
		if e != nil {
			return nil, e
		}
		left = Object{"type": "and", "left": left, "right": right}
	}
	return left, nil
}
func (p *whenParser) unary(depth int) (Object, error) {
	if depth > 64 {
		return nil, errors.New("when expression is too deep")
	}
	nots := 0
	for p.peek() == "!" {
		p.i++
		nots++
		if nots > 64 {
			return nil, errors.New("when expression is too deep")
		}
	}
	var n Object
	if p.peek() == "(" {
		p.i++
		v, e := p.or(depth + 1)
		if e != nil {
			return nil, e
		}
		if p.peek() != ")" {
			return nil, errors.New("missing closing parenthesis")
		}
		p.i++
		n = v
	} else {
		token := p.peek()
		if token == "" || whenIdentifier.FindString(token) != token {
			return nil, errors.New("expected identifier")
		}
		p.i++
		n = Object{"type": "identifier", "name": token}
	}
	for ; nots > 0; nots-- {
		n = Object{"type": "not", "node": n}
	}
	return n, nil
}
func compileBinding(rule Object) (Object, error) {
	key := strings.TrimSpace(text(rule["key"]))
	command := text(rule["command"])
	valid := scriptCommand.MatchString(command)
	for _, c := range bindingDefaults.Commands {
		if c == command {
			valid = true
			break
		}
	}
	if !valid || utf8.RuneCountInString(key) < 1 || utf8.RuneCountInString(key) > 64 {
		return nil, errors.New("invalid keybinding key or command")
	}
	sc, e := shortcut(key)
	if e != nil {
		return nil, e
	}
	out := Object{"command": command, "shortcut": sc}
	if v, ok := rule["when"]; ok {
		w := strings.TrimSpace(text(v))
		if w == "" || utf8.RuneCountInString(w) > 256 {
			return nil, errors.New("invalid when expression")
		}
		ast, e := parseWhen(w)
		if e != nil {
			return nil, e
		}
		out["whenAst"] = ast
	}
	return out, nil
}
func sameBinding(a, b Object) bool {
	ra, ea := compileBinding(a)
	rb, eb := compileBinding(b)
	if ea != nil || eb != nil {
		return reflect.DeepEqual(a, b)
	}
	return reflect.DeepEqual(ra, rb)
}
func normalizeBinding(rule Object) Object {
	out := Object{"key": strings.TrimSpace(text(rule["key"])), "command": text(rule["command"])}
	if w, ok := rule["when"]; ok {
		out["when"] = strings.TrimSpace(text(w))
	}
	return out
}

// JSON comments and trailing commas are accepted by the existing TS config reader.
func lenientJSON(b []byte) []byte {
	out := append([]byte{}, b...)
	quoted, escaped := false, false
	for i := 0; i < len(out); i++ {
		if quoted {
			if escaped {
				escaped = false
			} else if out[i] == '\\' {
				escaped = true
			} else if out[i] == '"' {
				quoted = false
			}
			continue
		}
		if out[i] == '"' {
			quoted = true
			continue
		}
		if i+1 < len(out) && out[i] == '/' && out[i+1] == '/' {
			out[i] = ' '
			out[i+1] = ' '
			i += 2
			for i < len(out) && out[i] != '\n' {
				out[i] = ' '
				i++
			}
			i--
			continue
		}
		if i+1 < len(out) && out[i] == '/' && out[i+1] == '*' {
			out[i] = ' '
			out[i+1] = ' '
			i += 2
			for i+1 < len(out) && !(out[i] == '*' && out[i+1] == '/') {
				if out[i] != '\n' {
					out[i] = ' '
				}
				i++
			}
			if i+1 < len(out) {
				out[i] = ' '
				out[i+1] = ' '
				i++
			}
		}
	}
	quoted, escaped = false, false
	for i := 0; i < len(out); i++ {
		if quoted {
			if escaped {
				escaped = false
			} else if out[i] == '\\' {
				escaped = true
			} else if out[i] == '"' {
				quoted = false
			}
			continue
		}
		if out[i] == '"' {
			quoted = true
			continue
		}
		if out[i] == ',' {
			j := i + 1
			for j < len(out) && strings.ContainsRune(" \r\n\t", rune(out[j])) {
				j++
			}
			if j < len(out) && (out[j] == ']' || out[j] == '}') {
				out[i] = ' '
			}
		}
	}
	return out
}
func (s *Service) readBindings() ([]any, error) {
	b, e := os.ReadFile(s.KeybindingsConfigPath())
	if errors.Is(e, os.ErrNotExist) {
		out := make([]any, 0, len(bindingDefaults.Rules))
		for _, r := range bindingDefaults.Rules {
			out = append(out, copyObject(r))
		}
		return out, nil
	}
	if e != nil {
		return nil, e
	}
	var values []any
	if e = json.Unmarshal(lenientJSON(b), &values); e != nil {
		return nil, e
	}
	if values == nil {
		return nil, errors.New("expected keybindings array")
	}
	return values, nil
}
func (s *Service) keybindingsState() Object {
	values, e := s.readBindings()
	issues := []any{}
	custom := []any{}
	commands := map[string]bool{}
	if e != nil {
		issues = append(issues, Object{"kind": "keybindings.malformed-config", "message": e.Error()})
	} else {
		for i, v := range values {
			r, e := compileBinding(obj(v))
			if e != nil {
				issues = append(issues, Object{"kind": "keybindings.invalid-entry", "message": e.Error(), "index": i})
				continue
			}
			custom = append(custom, r)
			commands[text(r["command"])] = true
		}
	}
	resolved := []any{}
	for _, r := range bindingDefaults.Rules {
		if !commands[text(r["command"])] {
			v, _ := compileBinding(r)
			resolved = append(resolved, v)
		}
	}
	resolved = append(resolved, custom...)
	if len(resolved) > 256 {
		resolved = resolved[len(resolved)-256:]
	}
	return Object{"keybindings": resolved, "issues": issues}
}
func (s *Service) bindingError(e error) error {
	return &Error{Object{"_tag": "KeybindingsConfigParseError", "configPath": s.KeybindingsConfigPath(), "detail": e.Error()}}
}
func (s *Service) mutateKeybinding(method string, payload Object) (Object, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rule := normalizeBinding(payload)
	if _, e := compileBinding(rule); e != nil {
		return nil, s.bindingError(e)
	}
	var replace Object
	if p, ok := payload["replace"]; ok {
		replace = normalizeBinding(obj(p))
		if _, e := compileBinding(replace); e != nil {
			return nil, s.bindingError(e)
		}
	}
	values, e := s.readBindings()
	if e != nil {
		return nil, s.bindingError(e)
	}
	next := []any{}
	for _, v := range values {
		r := obj(v)
		if sameBinding(r, rule) || (replace != nil && sameBinding(r, replace)) {
			continue
		}
		next = append(next, v)
	}
	if method == "server.upsertKeybinding" {
		hasCustom := false
		for _, v := range values {
			if obj(v)["command"] == rule["command"] {
				hasCustom = true
			}
		}
		replaceDefault := replace == nil
		for _, d := range bindingDefaults.Rules {
			if replace != nil && replace["command"] == rule["command"] && sameBinding(d, replace) {
				replaceDefault = true
			}
		}
		siblings := []any{}
		if !hasCustom && replaceDefault {
			for _, d := range bindingDefaults.Rules {
				if d["command"] == rule["command"] && !sameBinding(d, rule) && (replace == nil || !sameBinding(d, replace)) {
					siblings = append(siblings, copyObject(d))
				}
			}
		}
		if len(siblings) > 0 && len(next)+len(siblings) > 255 {
			return nil, s.bindingError(errors.New("Not enough room to save this shortcut and its inherited shortcuts."))
		}
		if len(next) > 255 {
			next = next[len(next)-255:]
		}
		next = append(siblings, next...)
		next = append(next, rule)
	}
	b, e := json.MarshalIndent(next, "", "  ")
	if e == nil {
		e = atomicWrite(s.KeybindingsConfigPath(), append(b, '\n'))
	}
	if e != nil {
		return nil, s.bindingError(e)
	}
	for c := range s.keybindingsChanges {
		select {
		case c <- struct{}{}:
		default:
		}
	}
	return s.keybindingsState(), nil
}
func atomicWrite(path string, b []byte) error {
	if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		return e
	}
	f, e := os.CreateTemp(filepath.Dir(path), ".system-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	if e = f.Chmod(0600); e == nil {
		_, e = f.Write(b)
	}
	if e == nil {
		e = f.Sync()
	}
	ce := f.Close()
	if e == nil {
		e = ce
	}
	if e != nil {
		return fmt.Errorf("persist system state: %w", e)
	}
	return os.Rename(f.Name(), path)
}
