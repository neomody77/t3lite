package sharing

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"t3lite.local/server/internal/assets"
)

func TestGuestRenderedHTMLAndCommandOutput(t *testing.T) {
	f := fixture(t)
	share, cookie := f.join(t, "thread-one", "Guest")
	id := shareID(share)
	aid := "thread-one-" + assets.UUID() + "-html"
	html := "<script>window.parent.postMessage('test','*')</script>"
	if _, e := f.s.Assets.StoreAttachment(aid, "page.html", "text/html", strings.NewReader(html), int64(len(html))); e != nil {
		t.Fatal(e)
	}
	other := "thread-two-" + assets.UUID() + "-html"
	if _, e := f.s.Assets.StoreAttachment(other, "page.html", "text/html", strings.NewReader(html), int64(len(html))); e != nil {
		t.Fatal(e)
	}
	f.change(t, "thread-one", func(p Object) {
		render := item(1, "dynamic_tool")
		render["toolName"] = "mcp__t3_code__html_render"
		encoded, _ := json.Marshal(Object{"htmlRender": Object{"attachmentId": aid, "title": "Page"}})
		render["output"] = Object{"content": []any{Object{"type": "text", "text": string(encoded)}}}
		bad := item(2, "dynamic_tool")
		bad["toolName"] = render["toolName"]
		bad["output"] = Object{"htmlRender": Object{"attachmentId": other, "title": "Other"}}
		command := item(3, "command_execution")
		command["input"] = "printf hello"
		command["output"] = "hello"
		p["turnItems"] = []any{render, bad, command}
	})
	w := f.call("GET", "/api/guest/render?share="+id+"&item=item-1", "", cookie)
	if w.Code != 200 || w.Body.String() != html || !strings.Contains(w.Header().Get("Content-Security-Policy"), "sandbox") || strings.Contains(w.Header().Get("Content-Security-Policy"), "allow-same-origin") {
		t.Fatalf("render unsafe %d %v %s", w.Code, w.Header(), w.Body.String())
	}
	if w = f.call("GET", "/api/guest/render?share="+id+"&item=item-2", "", cookie); w.Code != 403 {
		t.Fatalf("cross thread render accepted %d", w.Code)
	}
	w = f.call("GET", "/api/guest/command-output?share="+id+"&item=item-3", "", cookie)
	if w.Code != 200 || w.Header().Get("Content-Type") != "text/event-stream" {
		t.Fatalf("command output %d %s", w.Code, w.Body.String())
	}
	frame := readEvent(t, bufio.NewReader(w.Body))
	if frame["running"] != false || frame["text"] != "hello" {
		t.Fatal(frame)
	}
	oracle(t, []Object{{"schema": "OrchestrationV2CommandOutputFrame", "value": frame}})
}
func TestGuestMediaRequiresDeliveredReplyAndRasterBytes(t *testing.T) {
	f := fixture(t)
	share, cookie := f.join(t, "thread-one", "Guest")
	id := shareID(share)
	root, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	shown := filepath.Join(root, "shown image.png")
	hidden := filepath.Join(root, "hidden.png")
	png, e := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVQIHWP4z8DwHwAFgAI/ScLbtAAAAABJRU5ErkJggg==")
	if e != nil {
		t.Fatal(e)
	}
	for _, p := range []string{shown, hidden} {
		if e = os.WriteFile(p, png, 0600); e != nil {
			t.Fatal(e)
		}
	}
	f.change(t, "thread-one", func(p Object) {
		reply := item(1, "assistant_message")
		reply["text"] = "![result](<" + shown + ">)"
		p["turnItems"] = []any{reply}
	})
	path := "/api/guest/media?share=" + id + "&path=" + url.QueryEscape(shown)
	if w := f.call("GET", path, "", cookie); w.Code != 403 {
		t.Fatalf("unseen image accepted %d", w.Code)
	}
	server := httptest.NewServer(f.mux)
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r, _ := http.NewRequestWithContext(ctx, "GET", server.URL+"/api/guest/stream?share="+id, nil)
	r.AddCookie(cookie)
	resp, e := server.Client().Do(r)
	if e != nil {
		t.Fatal(e)
	}
	defer resp.Body.Close()
	reader := bufio.NewReader(resp.Body)
	readEvent(t, reader)
	readEvent(t, reader)
	w := f.call("GET", path, "", cookie)
	if w.Code != 200 || string(w.Body.Bytes()) != string(png) {
		t.Fatalf("delivered image failed %d %s", w.Code, w.Body.String())
	}
	if w = f.call("GET", "/api/guest/media?share="+id+"&path="+url.QueryEscape(hidden), "", cookie); w.Code != 403 {
		t.Fatalf("unreferenced image accepted %d", w.Code)
	}
	if e = os.WriteFile(shown, []byte("<html>not an image</html>"), 0600); e != nil {
		t.Fatal(e)
	}
	if w = f.call("GET", path, "", cookie); w.Code != 403 {
		t.Fatalf("forged raster accepted %d", w.Code)
	}
	if e = os.Remove(shown); e != nil {
		t.Fatal(e)
	}
	if e = os.Symlink(hidden, shown); e != nil {
		t.Fatal(e)
	}
	if w = f.call("GET", path, "", cookie); w.Code != 403 {
		t.Fatalf("symlink replacement accepted %d", w.Code)
	}
}
