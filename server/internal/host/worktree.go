package host

import (
	"errors"
	"os"
	"path/filepath"
)

func existingWorkspaceDirectory(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", errors.New("existing workspace path must be absolute")
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", errors.New("workspace path is not a directory")
	}
	return filepath.Clean(path), nil
}
