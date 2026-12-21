package attachmentref

import (
	"net/url"
	"path/filepath"
	"testing"
)

func TestFileURI(t *testing.T) {
	for _, bad := range []string{"", "relative/path", "//host/share/data", "https://example.invalid/a", "data:image/png;base64,AA=="} {
		if got := FileURI(bad); got != "" {
			t.Errorf("unexpected reference %q", got)
		}
	}
	path := filepath.Join(t.TempDir(), "图片 #100%?.png")
	uri, err := url.Parse(FileURI(path))
	if err != nil || uri.Scheme != "file" || uri.Host != "" || uri.Fragment != "" || uri.RawQuery != "" {
		t.Fatalf("unexpected URI: %v (%v)", uri, err)
	}
	want := filepath.ToSlash(path)
	if filepath.VolumeName(path) != "" {
		want = "/" + want
	}
	if uri.Path != want {
		t.Fatalf("decoded path %q, want %q", uri.Path, want)
	}
}
