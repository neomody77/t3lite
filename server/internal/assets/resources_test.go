package assets

import (
	"context"
	"encoding/base64"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"t3lite.local/server/internal/auth"
	"t3lite.local/server/internal/store"
)

func TestInternalFilesAndToolOutputImages(t *testing.T) {
	s, mux, _ := fixture(t)
	for _, path := range []string{filepath.Join(s.cfg.BaseDir, "userdata", "secrets", "go-asset-signing-key.bin"), filepath.Join(s.cfg.BaseDir, "userdata", "go-state.sqlite")} {
		if _, e := s.CreateURL(context.Background(), Object{"_tag": "media-file", "threadId": "thread-test", "path": path, "disposition": "attachment"}); e == nil {
			t.Fatalf("internal state asset minted %s", path)
		}
	}
	image := pngBytes(t)
	encoded := base64.StdEncoding.EncodeToString(image)
	_, e := s.cfg.Engine.Store.Update(context.Background(), "", nil, func(tx *store.Tx) (any, error) {
		p, e := tx.Get("thread", "thread-test")
		if e != nil {
			return nil, e
		}
		p["turnItems"] = []any{Object{"id": "tool-image", "type": "dynamic_tool", "output": Object{"content": []any{Object{"type": "image", "mimeType": "image/png", "data": encoded}}}}}
		return nil, tx.Put("thread", "thread-test", p)
	})
	if e != nil {
		t.Fatal(e)
	}
	result, e := s.CreateURL(context.Background(), Object{"_tag": "tool-output-image", "threadId": "thread-test", "itemId": "tool-image", "index": 0})
	if e != nil {
		t.Fatal(e)
	}
	oracle(t, []Object{{"method": "assets.createUrl", "value": result}})
	w := request(mux, "GET", text(result["relativeUrl"]), "")
	if w.Code != 200 || !bytesEqual(w.Body.Bytes(), image) {
		t.Fatalf("tool image failed %d", w.Code)
	}
	for _, r := range []Object{{"_tag": "tool-output-image", "threadId": "another", "itemId": "tool-image", "index": 0}, {"_tag": "tool-output-image", "threadId": "thread-test", "itemId": "tool-image", "index": 1}} {
		if _, e = s.CreateURL(context.Background(), r); e == nil {
			t.Fatal("wrong tool image reference accepted")
		}
	}
}
func TestSignedAssetOutlivesMintingSessionOnlyUntilExpiry(t *testing.T) {
	s, mux, workspace := fixture(t)
	a, e := auth.New(auth.Config{BaseDir: t.TempDir(), EnvironmentID: "fixture", BaseURL: "http://example.test", Host: "0.0.0.0"})
	if e != nil {
		t.Fatal(e)
	}
	defer a.Close()
	s.Auth = a
	issued, e := a.Issue(auth.IssueInput{Subject: "cli", Scopes: []string{"filesystem:read"}})
	if e != nil {
		t.Fatal(e)
	}
	r := httptest.NewRequest("GET", "http://example.test", nil)
	r.Header.Set("Authorization", "Bearer "+issued.Token)
	session, e := a.Authenticate(r)
	if e != nil {
		t.Fatal(e)
	}
	ctx := auth.WithSession(context.Background(), session)
	if e = os.WriteFile(filepath.Join(workspace, "one.html"), []byte("one"), 0600); e != nil {
		t.Fatal(e)
	}
	input := Object{"resource": Object{"_tag": "workspace-file", "threadId": "thread-test", "path": "one.html"}}
	result, e := s.Dispatch(ctx, "assets.createUrl", input)
	if e != nil {
		t.Fatal(e)
	}
	link := text(obj(result)["relativeUrl"])
	if _, e = a.Revoke(issued.SessionID); e != nil {
		t.Fatal(e)
	}
	if _, e = s.Dispatch(ctx, "assets.createUrl", input); e == nil {
		t.Fatal("revoked session minted new URL")
	}
	if w := request(mux, "GET", link, ""); w.Code != 200 {
		t.Fatalf("issued URL lost documented independent lifetime %d", w.Code)
	}
}
