package checkpoint

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLFSCleanFilterStorageIsPrivateAndPublishedBeforeRef(t *testing.T) {
	m, cwd := fixture(t, true)
	payload := "fake-lfs-payload\n"
	oid := digest(payload)
	storage := filepath.Join(t.TempDir(), "custom lfs store")
	git(t, cwd, "config", "lfs.storage", storage)
	script := filepath.Join(t.TempDir(), "clean-filter.sh")
	code := "#!/bin/sh\nset -eu\nstore=$(git config --path --get lfs.storage)\nmkdir -p \"$store/tmp\" \"$store/objects/" + oid[:2] + "/" + oid[2:4] + "\"\ncat > \"$store/tmp/pending\"\ncp \"$store/tmp/pending\" \"$store/objects/" + oid[:2] + "/" + oid[2:4] + "/" + oid + "\"\nprintf 'version https://git-lfs.github.com/spec/v1\\noid sha256:" + oid + "\\nsize 17\\n'\n"
	if e := os.WriteFile(script, []byte(code), 0700); e != nil {
		t.Fatal(e)
	}
	git(t, cwd, "config", "filter.fixture-lfs.clean", "'"+strings.ReplaceAll(script, "'", "'\\''")+"'")
	git(t, cwd, "config", "filter.fixture-lfs.required", "true")
	write(t, cwd, ".gitattributes", "large.bin filter=fixture-lfs\n")
	git(t, cwd, "add", ".gitattributes")
	git(t, cwd, "commit", "-m", "LFS fixture")
	write(t, cwd, "large.bin", payload)
	original := userState(t, cwd)
	snapshot := capture(t, m, cwd, "lfs", BeforeRun)
	assertUnchanged(t, cwd, original)
	if !strings.Contains(git(t, cwd, "show", snapshot.Commit+":large.bin"), "oid sha256:"+oid) {
		t.Fatal("snapshot omitted the LFS pointer")
	}
	object := filepath.Join(storage, "objects", oid[:2], oid[2:4], oid)
	b, e := os.ReadFile(object)
	if e != nil || string(b) != payload {
		t.Fatal("LFS object was not published with the checkpoint")
	}
	if _, e = os.Stat(filepath.Join(storage, "tmp")); !os.IsNotExist(e) {
		t.Fatal("filter temporary files escaped the private capture storage")
	}
	assertScratchClean(t, cwd)
}

func TestCrossFilesystemPublicationCopyKeepsCompletedTemporaryInode(t *testing.T) {
	dir := t.TempDir()
	source, target := filepath.Join(dir, "source"), filepath.Join(dir, "publication-temp")
	if e := os.WriteFile(source, []byte("complete object"), 0600); e != nil {
		t.Fatal(e)
	}
	if e := copyDurable(source, target); e != nil {
		t.Fatal(e)
	}
	b, e := os.ReadFile(target)
	if e != nil || string(b) != "complete object" {
		t.Fatal("completed copy vanished before publication")
	}
}
