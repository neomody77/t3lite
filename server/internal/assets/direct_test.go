package assets

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAttachmentResumeRevision(t *testing.T) {
	s, _, workspace := fixture(t)
	allow := func(string) error { return nil }
	upload, err := s.CreateUploadURL(Object{"type": "file", "name": "sample.txt", "mimeType": "text/plain", "sizeBytes": 5})
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	s.ServeDirect(w, httptest.NewRequest("POST", text(upload["relativeUrl"]), strings.NewReader("hello")), allow)
	if w.Code != 204 {
		t.Fatalf("upload status %d", w.Code)
	}
	link, err := s.CreateURL(t.Context(), Object{"_tag": "attachment", "attachmentId": upload["attachmentId"], "fileName": "sample.txt", "disposition": "attachment"})
	if err != nil {
		t.Fatal(err)
	}
	get := func(link Object, part string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", text(link["relativeUrl"]), nil)
		if part != "" {
			req.Header.Set("Range", part)
		}
		rec := httptest.NewRecorder()
		s.ServeDirect(rec, req, allow)
		return rec
	}
	full, tail := get(link, ""), get(link, "bytes=2-4")
	const revision = "X-T3lite-Revision"
	if full.Code != 200 || tail.Code != 206 || tail.Body.String() != "llo" || full.Header().Get(revision) == "" || full.Header().Get(revision) != tail.Header().Get(revision) {
		t.Fatal("missing stable attachment revision")
	}
	if err := os.WriteFile(filepath.Join(workspace, "mutable.txt"), []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	mutable, err := s.CreateURL(t.Context(), Object{"_tag": "workspace-file", "threadId": "thread-test", "path": "mutable.txt", "disposition": "attachment"})
	if err != nil {
		t.Fatal(err)
	}
	if rec := get(mutable, ""); rec.Code != 200 || rec.Header().Get(revision) != "" {
		t.Fatal("workspace file is not resumable")
	}
}

func TestDirectCapabilityScopeAndCommit(t *testing.T) {
	s, _, workspace := fixture(t)
	if err := os.WriteFile(filepath.Join(workspace, "private.txt"), []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	link, err := s.CreateURL(t.Context(), Object{"_tag": "workspace-file", "threadId": "thread-test", "path": "private.txt", "disposition": "attachment"})
	if err != nil {
		t.Fatal(err)
	}
	path := text(link["relativeUrl"])
	req := httptest.NewRequest("GET", path, nil)
	w := httptest.NewRecorder()
	s.ServeDirect(w, req, func(scope string) error {
		if scope != "filesystem:read" {
			t.Fatal("missing filesystem scope")
		}
		return os.ErrPermission
	})
	if w.Code != 403 || w.Body.Len() != 0 {
		t.Fatal("workspace data exposed")
	}
	w = httptest.NewRecorder()
	s.ServeDirect(w, httptest.NewRequest("GET", path+"x", nil), func(string) error { return nil })
	if w.Code != 404 {
		t.Fatal("altered filename accepted")
	}
	upload, err := s.CreateUploadURL(Object{"type": "file", "name": "notes.txt", "mimeType": "text/plain", "sizeBytes": 5})
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	w = httptest.NewRecorder()
	s.ServeDirect(w, httptest.NewRequest("POST", text(upload["relativeUrl"]), strings.NewReader("hello")), func(scope string) error {
		if scope != "orchestration:operate" {
			t.Fatal("missing write scope")
		}
		calls++
		if calls == 1 {
			return nil
		}
		return os.ErrPermission
	})
	if calls != 2 || w.Code < 400 {
		t.Fatal("missing final permission check")
	}
	if _, err = s.AttachmentPath(text(upload["attachmentId"])); err == nil {
		t.Fatal("revoked attachment committed")
	}
}
