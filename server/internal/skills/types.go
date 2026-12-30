package skills

import "regexp"

var SkillIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

var rpcMethods = []string{
	"skills.list",
	"skills.get",
	"skills.install",
	"skills.refresh",
	"skills.updateContent",
	"skills.setDefaultEnabled",
	"skills.remove",
	"skills.scanLocal",
	"skills.getThread",
	"skills.setThread",
}

func Methods() []string {
	out := make([]string, len(rpcMethods))
	copy(out, rpcMethods)
	return out
}

type Source struct {
	Kind      string `json:"kind"`
	URL       string `json:"url,omitempty"`
	Ref       string `json:"ref,omitempty"`
	Subpath   string `json:"subpath,omitempty"`
	LocalPath string `json:"localPath,omitempty"`
}

type Summary struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Description    string `json:"description,omitempty"`
	DefaultEnabled bool   `json:"defaultEnabled"`
	Source         Source `json:"source"`
	ManagedPath    string `json:"managedPath"`
	InstalledAt    string `json:"installedAt"`
	UpdatedAt      string `json:"updatedAt"`
	ContentHash    string `json:"contentHash"`
}

type Detail struct {
	Summary
	Content string   `json:"content"`
	Files   []string `json:"files"`
}

type LocalCandidate struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	Description      string `json:"description,omitempty"`
	LocalPath        string `json:"localPath"`
	SourceRoot       string `json:"sourceRoot"`
	AlreadyInstalled bool   `json:"alreadyInstalled"`
	InstalledSkillID string `json:"installedSkillId,omitempty"`
}

type ThreadState struct {
	ThreadID        string          `json:"threadId"`
	Overrides       map[string]bool `json:"overrides"`
	EnabledSkillIDs []string        `json:"enabledSkillIds"`
}

type ActiveSkill struct {
	ID          string
	Name        string
	Description string
	FilePath    string
	Content     string
}

type InstallRequest struct {
	SourceKind     string
	ID             string
	Name           string
	Description    string
	URL            string
	Ref            string
	Subpath        string
	LocalPath      string
	Content        string
	DefaultEnabled bool
	Overwrite      bool
}

type SkillError struct {
	SkillID string
	Message string
}

func (e *SkillError) Error() string {
	return e.Message
}

func (e *SkillError) Wire() map[string]any {
	out := map[string]any{
		"_tag":    "SkillOperationError",
		"message": e.Message,
	}
	if e.SkillID != "" {
		out["skillId"] = e.SkillID
	}
	return out
}

func skillError(skillID, message string) error {
	return &SkillError{SkillID: skillID, Message: message}
}
