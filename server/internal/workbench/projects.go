package workbench

import (
	"context"
	"errors"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
	"t3lite.local/server/internal/orchestration"
	"t3lite.local/server/internal/store"
)

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)
var reserved = regexp.MustCompile(`^(con|prn|aux|nul|com[1-9]|lpt[1-9])$`)

func folderName(name string) string {
	folds := strings.NewReplacer("Ŀ", "L", "ŀ", "l", "ŉ", "n", "Đ", "D", "đ", "d", "Ð", "D", "ð", "d", "ß", "ss", "ẞ", "SS", "Ł", "L", "ł", "l", "Ø", "O", "ø", "o", "Æ", "AE", "æ", "ae", "Œ", "OE", "œ", "oe", "Þ", "TH", "þ", "th", "Ħ", "H", "ħ", "h", "ı", "i", "ĸ", "q", "Ŋ", "N", "ŋ", "n", "Ŧ", "T", "ŧ", "t")
	decomposed := norm.NFKD.String(folds.Replace(name))
	var clean strings.Builder
	for _, r := range decomposed {
		if r < 0x300 || r > 0x36f {
			clean.WriteRune(r)
		}
	}
	slug := strings.TrimLeft(nonSlug.ReplaceAllString(strings.ToLower(clean.String()), "-"), "-")
	if len(slug) > 64 {
		slug = slug[:64]
	}
	slug = strings.TrimRight(slug, "-")
	if slug == "" {
		return "project"
	}
	if reserved.MatchString(slug) {
		return slug + "-project"
	}
	return slug
}
func projectIcon(name string) string {
	words := strings.FieldsFunc(name, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
	initials := ""
	for i, w := range words {
		if i == 2 {
			break
		}
		initials += string([]rune(w)[0])
	}
	initials = strings.ToUpper(initials)
	if initials == "" {
		if r := []rune(strings.TrimSpace(name)); len(r) > 0 {
			initials = string(r[0])
		} else {
			initials = "?"
		}
	}
	colors := []string{"#dc2626", "#ea580c", "#d97706", "#16a34a", "#059669", "#0d9488", "#0891b2", "#0284c7", "#2563eb", "#4f46e5", "#7c3aed", "#9333ea", "#c026d3", "#db2777", "#e11d48"}
	var hash uint32
	for _, r := range name {
		hash = hash*31 + uint32(r)
	}
	size := 32
	if len([]rune(initials)) > 1 {
		size = 26
	}
	return fmt.Sprintf("<svg xmlns=\"http://www.w3.org/2000/svg\" viewBox=\"0 0 64 64\">\n  <rect width=\"64\" height=\"64\" rx=\"14\" fill=\"%s\"/>\n  <text x=\"32\" y=\"32\" dy=\"0.35em\" text-anchor=\"middle\" font-family=\"ui-sans-serif, system-ui, -apple-system, sans-serif\" font-size=\"%d\" font-weight=\"600\" fill=\"#ffffff\">%s</text>\n</svg>\n", colors[int(hash)%len(colors)], size, html.EscapeString(initials))
}
func (s *Service) createProject(tx *store.Tx, title, root string, bootstrap bool) (Object, error) {
	projects, err := tx.List("project")
	if err != nil {
		return nil, err
	}
	for _, p := range projects {
		if p["deletedAt"] == nil && canonical(text(p["workspaceRoot"])) == canonical(root) {
			if bootstrap {
				return p, nil
			}
			return nil, errors.New("workspace root already belongs to a project")
		}
	}
	now := orchestration.Now()
	settings := s.settings()
	p := Object{"id": orchestration.ID(), "title": title, "workspaceRoot": root, "defaultModelSelection": settings["defaultModelSelection"], "scripts": arr(settings["defaultProjectScripts"]), "createdAt": now, "updatedAt": now, "deletedAt": nil}
	if err = tx.Put("project", text(p["id"]), p); err != nil {
		return nil, err
	}
	_, err = tx.Emit("", "shell", Object{"kind": "project.updated", "project": p})
	return p, err
}
func (s *Service) ensureScratch(ctx context.Context) (any, error) {
	root := filepath.Join(s.cfg.BaseDir, "scratch")
	if err := os.MkdirAll(root, 0755); err != nil {
		return nil, projectError("Failed to create the folder for threads without a project.", err)
	}
	result, err := s.cfg.Engine.Store.Update(ctx, "", nil, func(tx *store.Tx) (any, error) {
		// Prefer an existing owner under either the symlink spelling or its target.
		projects, err := tx.List("project")
		if err != nil {
			return nil, err
		}
		for _, p := range projects {
			if p["deletedAt"] == nil && canonical(text(p["workspaceRoot"])) == canonical(root) {
				return Object{"projectId": p["id"]}, nil
			}
		}
		p, err := s.createProject(tx, "No project", root, true)
		if err != nil {
			return nil, err
		}
		p["projectIcon"] = Object{"kind": "lucide", "name": "message-square-dashed", "color": "gray"}
		if err = tx.Put("project", text(p["id"]), p); err != nil {
			return nil, err
		}
		if _, err = tx.Emit("", "shell", Object{"kind": "project.updated", "project": p}); err != nil {
			return nil, err
		}
		return Object{"projectId": p["id"]}, nil
	})
	if err != nil {
		return nil, projectError("Failed to create the project for threads without a project.", err)
	}
	return result, nil
}
func (s *Service) createNew(ctx context.Context, name string) (any, error) {
	if strings.TrimSpace(name) == "" {
		return nil, projectError("A project name is required.", nil)
	}
	base := filepath.Join(s.cfg.BaseDir, "projects")
	if err := os.MkdirAll(base, 0755); err != nil {
		return nil, projectError("Failed to create the project folder.", err)
	}
	root := ""
	slug := folderName(name)
	for i := 1; i <= 100; i++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		candidate := slug
		if i > 1 {
			candidate = fmt.Sprintf("%s-%d", slug, i)
		}
		target := filepath.Join(base, candidate)
		err := os.Mkdir(target, 0755)
		if err == nil {
			root = target
			break
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, projectError("Failed to create the project folder.", err)
		}
	}
	if root == "" {
		return nil, projectError("Failed to create the project folder.", nil)
	}
	owned := false
	defer func() {
		if !owned {
			_ = os.RemoveAll(root)
		}
	}()
	readme := fmt.Sprintf("<img src=\"assets/icon.svg\" width=\"64\" height=\"64\" alt=\"\">\n\n# %s\n\nCreated in [T3Lite](https://github.com/neomody77/t3lite).\n", name)
	for _, step := range []func() error{func() error { return os.WriteFile(filepath.Join(root, "README.md"), []byte(readme), 0644) }, func() error { return os.Mkdir(filepath.Join(root, "assets"), 0755) }, func() error {
		return os.WriteFile(filepath.Join(root, "assets", "icon.svg"), []byte(projectIcon(name)), 0644)
	}} {
		if err := step(); err != nil {
			return nil, projectError("Failed to create the project folder.", err)
		}
	}
	result, err := s.cfg.Engine.Store.Update(ctx, "", nil, func(tx *store.Tx) (any, error) {
		p, err := s.createProject(tx, name, root, false)
		if err != nil {
			return nil, err
		}
		return Object{"projectId": p["id"], "workspaceRoot": root}, nil
	})
	if err != nil {
		return nil, projectError("Failed to create the project.", err)
	}
	owned = true
	return result, nil
}
func unfinished(p Object) bool {
	for _, v := range arr(p["runs"]) {
		switch text(obj(v)["status"]) {
		case "completed", "failed", "cancelled", "interrupted", "rolled_back":
		default:
			return true
		}
	}
	for _, v := range arr(p["runtimeRequests"]) {
		if obj(v)["status"] == "pending" {
			return true
		}
	}
	return false
}
func (s *Service) promote(ctx context.Context, id string) (any, error) {
	result, err := s.cfg.Engine.Store.Update(ctx, "", nil, func(tx *store.Tx) (any, error) {
		p, err := tx.Get("thread", id)
		if err != nil {
			return nil, projectError("Thread not found.", err)
		}
		thread := obj(p["thread"])
		if thread["deletedAt"] != nil {
			return nil, projectError("Thread not found.", nil)
		}
		project, _ := tx.Get("project", text(thread["projectId"]))
		folder := text(thread["worktreePath"])
		if folder == "" {
			folder = text(project["workspaceRoot"])
		}
		scratch := filepath.Join(s.cfg.BaseDir, "scratch")
		isScratch := canonical(text(project["workspaceRoot"])) == canonical(scratch)
		already := project != nil && text(project["workspaceRoot"]) == folder && !isScratch
		if folder == "" || canonical(filepath.Dir(folder)) != canonical(scratch) || (!isScratch && !already) {
			return nil, projectError("Only a No project thread with its own folder can become a project.", nil)
		}
		if st, err := os.Stat(folder); err != nil || !st.IsDir() {
			return nil, projectError("Could not create the project.", err)
		}
		rows, err := tx.ListThreadHeaders()
		if err != nil {
			return nil, err
		}
		moves := []Object{}
		for _, header := range rows {
			t := obj(header["thread"])
			if t["deletedAt"] != nil {
				continue
			}
			owner, _ := tx.Get("project", text(t["projectId"]))
			if canonical(text(owner["workspaceRoot"])) != canonical(scratch) {
				continue
			}
			if text(t["worktreePath"]) != folder {
				continue
			}
			row, err := tx.Get("thread", text(t["id"]))
			if err != nil {
				return nil, err
			}
			if unfinished(row) {
				return nil, projectError(fmt.Sprintf("\"%s\" is still working. Finish or stop it first.", text(t["title"])), nil)
			}
			moves = append(moves, row)
		}
		target, err := s.createProject(tx, text(thread["title"]), folder, true)
		if err != nil {
			return nil, err
		}
		now := orchestration.Now()
		for _, row := range moves {
			t := obj(row["thread"])
			t["projectId"] = target["id"]
			t["worktreePath"] = nil
			t["updatedAt"] = now
			row["updatedAt"] = now
			if _, err := tx.Emit(text(t["id"]), "domain", Object{"id": orchestration.ID(), "threadId": t["id"], "occurredAt": now, "type": "thread.metadata-updated", "payload": t}); err != nil {
				return nil, err
			}
			if err := tx.Put("thread", text(t["id"]), row); err != nil {
				return nil, err
			}
		}
		return Object{"projectId": target["id"]}, nil
	})
	if err != nil {
		var known *Error
		if errors.As(err, &known) {
			return nil, err
		}
		return nil, projectError("Could not create the project.", err)
	}
	return result, nil
}
