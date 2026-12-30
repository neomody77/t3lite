package host

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"t3lite.local/server/internal/auth"
	"t3lite.local/server/internal/orchestration"
)

func TestMediaAttachmentsOnShellSnapshotAndReplay(t *testing.T) {
	s, ctx, token := boundedFixtureServer(t)
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	session, err := s.Auth.Authenticate(r)
	if err != nil {
		t.Fatal(err)
	}
	ctx = auth.WithSession(ctx, session)
	seedBoundedHostThread(t, s, ctx, "media", 0)
	subscribe := func(method string, payload Object) []any {
		t.Helper()
		conn, wsCtx := shellSocket(t, s)
		defer conn.CloseNow()
		payload["requestCompletionMarker"] = true
		shellWrite(t, wsCtx, conn, Object{
			"_tag": "Request", "id": "1", "tag": "orchestration.subscribe" + method,
			"payload": payload, "headers": []any{},
		})
		var items []any
		for {
			frame := shellRead(t, wsCtx, conn)
			chunk := orchestration.Arr(frame["values"])
			if frame["_tag"] != "Chunk" || len(chunk) == 0 {
				t.Fatalf("%s: %v", method, frame)
			}
			items = append(items, chunk...)
			if orchestration.Obj(chunk[len(chunk)-1])["kind"] == "synchronized" {
				return items
			}
			shellWrite(t, wsCtx, conn, Object{"_tag": "Ack", "requestId": "1"})
		}
	}
	opts := Object{"threadId": "media", "acceptBoundedSnapshot": true}
	shellBefore := orchestration.Obj(orchestration.Obj(subscribe("Shell", Object{})[0])["snapshot"])["snapshotSequence"]
	before := orchestration.Obj(subscribe("Thread", opts)[0])["snapshotSequence"]
	if shellBefore == nil || before == nil {
		t.Fatal("missing resume cursor")
	}
	media := []struct{ kind, name, mime, body string }{
		{"image", "pixel.gif", "image/gif", "GIF89a\x01\x00\x01\x00\x80\x00\x00\x00\x00\x00\xff\xff\xff,\x00\x00\x00\x00\x01\x00\x01\x00\x00\x02\x02D\x01\x00;"},
		{"file", "clip.webm", "video/webm", "\x1a\x45\xdf\xa3webm-synthetic-video"},
		{"file", "sound.wav", "audio/wav", "RIFF\x24\x00\x00\x00WAVEfmt synthetic-audio"},
	}
	var attachments []any
	for _, m := range media {
		meta := Object{"type": m.kind, "name": m.name, "mimeType": m.mime, "sizeBytes": len(m.body)}
		upload, err := s.unary(ctx, "attachments.createUploadUrl", meta)
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, upload.(Object)["relativeUrl"].(string), strings.NewReader(m.body)))
		if w.Code != http.StatusNoContent {
			t.Fatalf("%s upload: %d %s", m.name, w.Code, w.Body.String())
		}
		meta["id"] = upload.(Object)["attachmentId"]
		attachments = append(attachments, meta)
	}
	if _, err := s.Engine.Dispatch(ctx, Object{
		"type": "message.dispatch", "commandId": "send", "threadId": "media", "messageId": "message",
		"text": "Synthetic media", "dispatchMode": Object{"type": "defer_start"}, "attachments": attachments,
	}); err != nil {
		t.Fatal(err)
	}
	check := func(label string, items []any, kind string) {
		t.Helper()
		raw, err := json.Marshal(items)
		if err != nil {
			t.Fatal(err)
		}
		wire := string(raw)
		if orchestration.Obj(items[0])["kind"] != kind || !strings.Contains(wire, `"media"`) {
			t.Fatalf("%s unexpected stream: %s", label, wire)
		}
		wantMetadata := !strings.HasPrefix(label, "shell")
		for _, m := range media {
			if strings.Contains(wire, base64.StdEncoding.EncodeToString([]byte(m.body))) || strings.Contains(wire, "data:"+m.mime) {
				t.Errorf("%s inlined %s", label, m.name)
			}
			if strings.Contains(wire, m.name) != wantMetadata || strings.Contains(wire, m.mime) != wantMetadata {
				t.Errorf("%s unexpected metadata for %s", label, m.name)
			}
		}
	}
	check("shell", subscribe("Shell", Object{}), "snapshot")
	check("shell replay", subscribe("Shell", Object{"afterSequence": shellBefore}), "thread.updated")
	check("bounded", subscribe("Thread", opts), "snapshot")
	opts["afterSequence"] = before
	check("replay", subscribe("Thread", opts), "event")
}
