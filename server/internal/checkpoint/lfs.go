package checkpoint

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

var lfsObjectPath = regexp.MustCompile(`^[0-9a-f]{2}/[0-9a-f]{2}/[0-9a-f]{64}$`)

// A clean filter inherits lfs.storage, so its temporary downloads/uploads stay inside the capture lease.
func publishLFS(ctx context.Context, repo repository, source, token string) error {
	objects := filepath.Join(source, "objects")
	if _, e := os.Stat(objects); errors.Is(e, os.ErrNotExist) {
		return nil
	} else if e != nil {
		return e
	}
	configured, e := gitText(ctx, repo.cwd, nil, "config", "--path", "--get", "lfs.storage")
	if e != nil {
		var ge *Error
		var exit *exec.ExitError
		if !errors.As(e, &ge) || !errors.As(ge.Cause, &exit) || exit.ExitCode() != 1 {
			return e
		}
		configured = ""
	}
	destination := filepath.Join(repo.common, "lfs")
	if configured != "" {
		destination = configured
		if !filepath.IsAbs(destination) {
			destination = filepath.Join(repo.common, destination)
		}
	}
	return filepath.WalkDir(objects, func(path string, d os.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if d.IsDir() {
			return nil
		}
		relative, e := filepath.Rel(objects, path)
		if e != nil {
			return e
		}
		if !lfsObjectPath.MatchString(filepath.ToSlash(relative)) {
			return nil
		}
		info, infoErr := d.Info()
		if infoErr != nil {
			return infoErr
		}
		if !info.Mode().IsRegular() {
			return errAt("CheckpointStorageError", "lfs_object_not_regular", "publish", repo.cwd, nil)
		}
		target := filepath.Join(destination, "objects", relative)
		if e = os.MkdirAll(filepath.Dir(target), 0755); e != nil {
			return e
		}
		if e = publishObject(path, target); e == nil {
			return syncDirectory(filepath.Dir(target))
		}
		// Configured LFS storage can be on another filesystem or one without hardlinks.
		temporary := target + ".t3lite-" + token
		if e = copyDurable(path, temporary); e != nil {
			return e
		}
		defer os.Remove(temporary)
		if e = os.Rename(temporary, target); e != nil {
			return e
		}
		return syncDirectory(filepath.Dir(target))
	})
}
func copyDurable(source, target string) error {
	in, e := os.Open(source)
	if e != nil {
		return e
	}
	defer in.Close()
	st, e := in.Stat()
	if e != nil {
		return e
	}
	if !st.Mode().IsRegular() {
		return errAt("CheckpointStorageError", "lfs_object_not_regular", "copy", "", nil)
	}
	out, e := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	complete := false
	defer func() {
		out.Close()
		if !complete {
			os.Remove(target)
		}
	}()
	if _, e = io.Copy(out, in); e != nil {
		return e
	}
	if e = out.Sync(); e != nil {
		return e
	}
	if e = out.Close(); e != nil {
		return e
	}
	complete = true
	// The caller publishes this fully written inode before removing its temporary name.
	return nil
}

func privateLFSEnv(env map[string]string, path string) {
	env["GIT_CONFIG_COUNT"] = "1"
	env["GIT_CONFIG_KEY_0"] = "lfs.storage"
	env["GIT_CONFIG_VALUE_0"] = path
}
func captureToken(path string) string { return strings.TrimPrefix(filepath.Base(path), "capture-") }
