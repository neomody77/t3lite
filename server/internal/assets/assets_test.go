package assets

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"mime"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"t3lite.local/server/internal/auth"
	"t3lite.local/server/internal/orchestration"
	"t3lite.local/server/internal/store"
)

func fixture(t *testing.T) (*Service, *http.ServeMux, string) {
	t.Helper()
	root := t.TempDir()
	st, e := store.Open(root)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { st.Close() })
	engine := orchestration.New(st)
	workspace := t.TempDir()
	ctx := context.Background()
	if _, e = engine.MutateProject(ctx, Object{"type": "project.create", "commandId": "project", "projectId": "p", "title": "Project", "workspaceRoot": workspace}); e != nil {
		t.Fatal(e)
	}
	if _, e = engine.Dispatch(ctx, Object{"type": "thread.create", "commandId": "thread", "threadId": "thread-test", "projectId": "p", "title": "Thread", "modelSelection": Object{"instanceId": "codex", "model": "fixture"}}); e != nil {
		t.Fatal(e)
	}
	svc, e := New(Config{BaseDir: root, Engine: engine})
	if e != nil {
		t.Fatal(e)
	}
	mux := http.NewServeMux()
	svc.Register(mux)
	return svc, mux, workspace
}
func request(mux http.Handler, method, path, body string, headers ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://example.test"+path, strings.NewReader(body))
	for i := 0; i < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	return w
}
func oracle(t *testing.T, fixtures []Object) {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	dir := filepath.Join(filepath.Dir(file), "../../../packages/contracts")
	data, e := json.Marshal(fixtures)
	if e != nil {
		t.Fatal(e)
	}
	script := `import * as C from './src/index.ts'; import * as S from 'effect/Schema'; const fixtures=JSON.parse(process.argv[1]); for (const f of fixtures) { const schema=f.method?C.WsRpcGroup.requests.get(f.method).successSchema:C[f.schema]; if (!schema) throw Error('missing schema '+JSON.stringify(f)); S.decodeUnknownSync(S.toCodecJson(schema))(f.value); }`
	cmd := exec.Command("node", "--input-type=module", "-e", script, string(data))
	cmd.Dir = dir
	output, e := cmd.CombinedOutput()
	if e != nil {
		if len(output) > 4000 {
			output = output[:4000]
		}
		t.Fatalf("Effect contract decoding failed: %v\n%s", e, output)
	}
}
func pngBytes(t *testing.T) []byte {
	t.Helper()
	m := image.NewRGBA(image.Rect(0, 0, 2, 3))
	m.Set(1, 1, color.RGBA{R: 100, A: 255})
	var b bytes.Buffer
	if e := png.Encode(&b, m); e != nil {
		t.Fatal(e)
	}
	return b.Bytes()
}

func TestSignedAssetRangeIdentityAndExpiry(t *testing.T) {
	s, mux, workspace := fixture(t)
	path := filepath.Join(workspace, "page.html")
	if e := os.WriteFile(path, []byte("<html>hello</html>"), 0600); e != nil {
		t.Fatal(e)
	}
	result, e := s.CreateURL(context.Background(), Object{"_tag": "workspace-file", "threadId": "thread-test", "path": "page.html"})
	if e != nil {
		t.Fatal(e)
	}
	if _, err := s.CreateURL(context.Background(), Object{"_tag": "workspace-file", "threadId": "thread-test", "path": path}); err != nil {
		t.Fatalf("current clients send workspace absolute paths: %v", err)
	}
	oracle(t, []Object{{"method": "assets.createUrl", "value": result}})
	u := text(result["relativeUrl"])
	w := request(mux, "GET", u, "")
	if w.Code != 200 || w.Body.String() != "<html>hello</html>" || !strings.Contains(w.Header().Get("Content-Security-Policy"), "sandbox") || strings.Contains(w.Header().Get("Content-Security-Policy"), "allow-same-origin") {
		t.Fatalf("unsafe or wrong HTML response %d %v", w.Code, w.Header())
	}
	w = request(mux, "GET", u, "", "Range", "bytes=6-10")
	if w.Code != 206 || w.Body.String() != "hello" {
		t.Fatalf("range %d %q", w.Code, w.Body.String())
	}
	w = request(mux, "HEAD", u, "")
	if w.Code != 200 || w.Body.Len() != 0 {
		t.Fatalf("HEAD %d %q", w.Code, w.Body.String())
	}
	w = request(mux, "GET", u+"/sibling", "")
	if w.Code != 404 {
		t.Fatalf("sibling accepted %d", w.Code)
	}
	w = request(mux, "GET", strings.TrimSuffix(u, "page.html")+"other.html", "")
	if w.Code != 404 {
		t.Fatalf("wrong name accepted %d", w.Code)
	}
	if e = os.Rename(path, path+".old"); e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(path, []byte("replacement"), 0600); e != nil {
		t.Fatal(e)
	}
	if w = request(mux, "GET", u, ""); w.Code != 404 {
		t.Fatalf("replacement accepted %d", w.Code)
	}
	s.cfg.Now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	if w = request(mux, "GET", u, ""); w.Code != 404 {
		t.Fatalf("expired asset accepted %d", w.Code)
	}
}
func TestWorkspaceDownloadPreservesBinaryAndFilename(t *testing.T) {
	s, mux, workspace := fixture(t)
	name := "数据 01.bin"
	path := filepath.Join(workspace, name)
	data := bytes.Repeat([]byte{0xff, 0x00, 0xfe, 0x41}, 300_000)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	for _, resource := range []Object{
		{"_tag": "media-file", "threadId": "thread-test", "path": path, "disposition": "attachment"},
		{"_tag": "draft-workspace-file", "cwd": workspace, "path": "./" + name, "disposition": "attachment"},
	} {
		result, err := s.CreateURL(t.Context(), resource)
		if err != nil {
			t.Fatal(err)
		}
		w := request(mux, "GET", text(result["relativeUrl"]), "")
		disposition, params, err := mime.ParseMediaType(w.Header().Get("Content-Disposition"))
		if w.Code != http.StatusOK || err != nil || disposition != "attachment" || params["filename"] != name || !bytes.Equal(w.Body.Bytes(), data) {
			t.Fatalf("%s: status=%d disposition=%s filename=%q bytes=%d", resource["_tag"], w.Code, disposition, params["filename"], w.Body.Len())
		}
	}
}

func TestWorkspaceEscapeAndExactAbsoluteMedia(t *testing.T) {
	s, mux, workspace := fixture(t)
	outside := filepath.Join(t.TempDir(), "private.html")
	if e := os.WriteFile(outside, []byte("outside"), 0600); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink(outside, filepath.Join(workspace, "link.html")); e != nil {
		t.Fatal(e)
	}
	relOutside, e := filepath.Rel(workspace, outside)
	if e != nil {
		t.Fatal(e)
	}
	for _, path := range []string{relOutside, outside, "link.html"} {
		r, e := s.CreateURL(context.Background(), Object{"_tag": "workspace-file", "threadId": "thread-test", "path": path})
		if e != nil {
			t.Fatalf("workspace-file rejected %q: %v", path, e)
		}
		if w := request(mux, "GET", text(r["relativeUrl"]), ""); w.Code != 200 || w.Body.String() != "outside" {
			t.Fatalf("workspace-file %q failed %d", path, w.Code)
		}
	}
	for _, path := range []string{"a\\b", "\x00"} {
		if _, e := s.CreateURL(context.Background(), Object{"_tag": "workspace-file", "threadId": "thread-test", "path": path}); e == nil {
			t.Fatalf("invalid path minted %q", path)
		}
	}
	r, e := s.CreateURL(context.Background(), Object{"_tag": "media-file", "threadId": "thread-test", "path": outside})
	if e != nil {
		t.Fatal(e)
	}
	if w := request(mux, "GET", text(r["relativeUrl"]), ""); w.Code != 200 || w.Body.String() != "outside" {
		t.Fatalf("absolute media failed %d", w.Code)
	}
	if _, e = s.CreateURL(context.Background(), Object{"_tag": "workspace-file", "threadId": "absent", "path": "index.html"}); e == nil {
		t.Fatal("unknown thread minted")
	}
}
func TestUploadDisplayNameUTF16Limit(t *testing.T) {
	s, mux, _ := fixture(t)
	for _, tc := range []struct {
		name  string
		valid bool
	}{
		{strings.Repeat("文", 84) + ".txt", true},
		{strings.Repeat("𐐀", 125) + "a.txt", true},
		{strings.Repeat("𐐀", 126) + ".txt", false},
	} {
		upload, err := s.CreateUploadURL(Object{"type": "file", "name": tc.name, "mimeType": "text/plain", "sizeBytes": 5})
		if (err == nil) != tc.valid {
			t.Errorf("name of %d bytes: expected valid=%v, got %v", len(tc.name), tc.valid, err)
		} else if tc.valid {
			w := request(mux, "POST", text(upload["relativeUrl"]), "hello")
			if w.Code < 200 || w.Code >= 300 {
				t.Errorf("upload %d %q", w.Code, w.Body.String())
			}
		}
	}
}

func TestUploadSizeReplayPersistenceDeleteAndContracts(t *testing.T) {
	s, mux, _ := fixture(t)
	input := Object{"type": "file", "name": "notes.txt", "mimeType": "text/plain", "sizeBytes": 5}
	upload, e := s.CreateUploadURL(input)
	if e != nil {
		t.Fatal(e)
	}
	oracle(t, []Object{{"method": "attachments.createUploadUrl", "value": upload}})
	u := text(upload["relativeUrl"])
	if w := request(mux, "POST", u, "bad"); w.Code != 400 {
		t.Fatalf("short body %d", w.Code)
	}
	if w := request(mux, "POST", u, "hello"); w.Code != 204 || w.Body.Len() != 0 {
		t.Fatalf("upload %d %q", w.Code, w.Body.String())
	}
	if w := request(mux, "POST", u, "hello"); w.Code != 204 {
		t.Fatalf("identical retry should be idempotent %d", w.Code)
	}
	if w := request(mux, "POST", u, "other"); w.Code != 409 {
		t.Fatalf("changed replay %d", w.Code)
	}
	link, e := s.CreateURL(context.Background(), Object{"_tag": "attachment", "attachmentId": upload["attachmentId"], "fileName": "notes.txt"})
	if e != nil {
		t.Fatal(e)
	}
	w := request(mux, "GET", text(link["relativeUrl"]), "")
	if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("attachment download %d %v", w.Code, w.Header())
	}
	reopened, e := New(s.cfg)
	if e != nil {
		t.Fatal(e)
	}
	again := http.NewServeMux()
	reopened.Register(again)
	if w = request(again, "GET", text(link["relativeUrl"]), ""); w.Code != 200 {
		t.Fatalf("restart lost signing key %d", w.Code)
	}
	if e = s.DeleteAttachment(text(upload["attachmentId"])); e != nil {
		t.Fatal(e)
	}
	if w = request(mux, "GET", text(link["relativeUrl"]), ""); w.Code != 404 {
		t.Fatalf("deleted attachment still served %d", w.Code)
	}
	if _, e = s.CreateURL(context.Background(), Object{"_tag": "attachment", "attachmentId": "../outside"}); e == nil {
		t.Fatal("attachment path escape minted")
	}
	s.cfg.Now = func() time.Time { return time.Now().Add(11 * time.Minute) }
	if w = request(mux, "POST", u, "hello"); w.Code != 404 {
		t.Fatalf("expired upload %d", w.Code)
	}
}
func TestPersistChatAttachmentStableIDsAndBytes(t *testing.T) {
	s, mux, _ := fixture(t)
	bytes := pngBytes(t)
	a := Object{"type": "image", "name": "image.png", "mimeType": "image/png", "sizeBytes": len(bytes), "dataUrl": "data:image/png;base64," + base64.StdEncoding.EncodeToString(bytes)}
	in := Object{"threadId": "thread-test", "messageId": "message-test", "attachments": []any{a}}
	result, e := s.PersistChatAttachments(context.Background(), in)
	if e != nil {
		t.Fatal(e)
	}
	second, e := s.PersistChatAttachments(context.Background(), in)
	if e != nil {
		t.Fatal(e)
	}
	first, _ := json.Marshal(result)
	next, _ := json.Marshal(second)
	if string(first) != string(next) {
		t.Fatal("retry changed attachment ids")
	}
	oracle(t, []Object{{"method": "assets.persistChatAttachments", "value": result}})
	attachment := obj(arr(result["attachments"])[0])
	link, e := s.CreateURL(context.Background(), Object{"_tag": "attachment", "attachmentId": attachment["id"]})
	if e != nil {
		t.Fatal(e)
	}
	oracle(t, []Object{{"method": "assets.createUrl", "value": link}})
	w := request(mux, "GET", text(link["relativeUrl"]), "")
	if !bytesEqual(w.Body.Bytes(), bytes) {
		t.Fatal("persisted bytes changed")
	}
	a["sizeBytes"] = len(bytes) + 1
	if _, e = s.PersistChatAttachments(context.Background(), in); e == nil {
		t.Fatal("mismatched size accepted")
	}
	a["sizeBytes"] = len(bytes)
	a["dataUrl"] = "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte("not png"))
	if _, e = s.PersistChatAttachments(context.Background(), in); e == nil {
		t.Fatal("invalid image accepted")
	}
}
func bytesEqual(a, b []byte) bool { return bytes.Equal(a, b) }
func TestAssetRPCScopesAndRevocation(t *testing.T) {
	s, _, workspace := fixture(t)
	service, e := auth.New(auth.Config{BaseDir: t.TempDir(), EnvironmentID: "fixture", BaseURL: "http://example.test", Host: "0.0.0.0"})
	if e != nil {
		t.Fatal(e)
	}
	defer service.Close()
	s.Auth = service
	issued, e := service.Issue(auth.IssueInput{Subject: "cli", Scopes: []string{"orchestration:read"}})
	if e != nil {
		t.Fatal(e)
	}
	r := httptest.NewRequest("GET", "http://example.test", nil)
	r.Header.Set("Authorization", "Bearer "+issued.Token)
	session, e := service.Authenticate(r)
	if e != nil {
		t.Fatal(e)
	}
	ctx := auth.WithSession(context.Background(), session)
	if e = os.WriteFile(filepath.Join(workspace, "page.html"), []byte("html"), 0600); e != nil {
		t.Fatal(e)
	}
	_, e = s.Dispatch(ctx, "assets.createUrl", Object{"resource": Object{"_tag": "workspace-file", "threadId": "thread-test", "path": "page.html"}})
	if e == nil {
		t.Fatal("orchestration read minted filesystem capability")
	}
	if _, e = s.Dispatch(context.Background(), "attachments.createUploadUrl", Object{"type": "file", "name": "x", "mimeType": "text/plain", "sizeBytes": 1}); e == nil {
		t.Fatal("unauthenticated RPC succeeded")
	}
}
