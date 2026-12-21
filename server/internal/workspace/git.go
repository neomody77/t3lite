package workspace

import "strings"

const GitDisabledMessage = "Local Git operations are disabled in t3lite. Run Git directly in the agent terminal."

func isGitMethod(method string) bool {
	return strings.HasPrefix(method, "git.") || strings.HasPrefix(method, "vcs.") || strings.HasPrefix(method, "review.")
}

func disabledGit(method string, p map[string]any) error {
	tag := "GitCommandError"
	if method == "vcs.init" || strings.HasPrefix(method, "review.") {
		tag = "VcsUnsupportedOperationError"
	}
	if method == "projects.listIgnoredFiles" {
		tag = "ProjectListEntriesError"
	}
	return &Error{Tag: tag, Category: "feature_disabled", Method: method, Cwd: str(p, "cwd"), Message: GitDisabledMessage}
}
