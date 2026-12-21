// Package attachmentref formats host-managed attachment locations without reading their contents.
package attachmentref

import (
	"net/url"
	"path/filepath"
	"strings"
)

// BootstrapPrompt mirrors ATTACHMENT_ONLY_BOOTSTRAP_PROMPT in the clients.
// It remains in history for rendering and search, not as an instruction to read every file.
const BootstrapPrompt = "[User attached one or more files without additional text. Respond using the conversation context and the attached files.]"

// FileURI returns a local URI for an absolute host path. Network shares are not local files.
func FileURI(path string) string {
	if !filepath.IsAbs(path) {
		return ""
	}
	path = filepath.ToSlash(path)
	if strings.HasPrefix(path, "//") {
		return ""
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path // Windows drive letter
	}
	return (&url.URL{Scheme: "file", Path: path}).String()
}
