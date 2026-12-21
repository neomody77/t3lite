package host

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"t3lite.local/server/internal/auth"
	"t3lite.local/server/internal/orchestration"
)

func TestProviderRejectsUnresolvedClientAttachment(t *testing.T) {
	s := &Server{}
	_, err := s.providerRequest(orchestration.RunRequest{Attachments: []any{Object{
		"type": "image", "path": "/client/path", "imageUrl": "data:image/png;base64,AAAA",
	}}}, false)
	if err == nil {
		t.Fatal("accepted attachment without a stored asset id")
	}
}

func TestQueuedMessageClaimsPendingAttachment(t *testing.T) {
	t.Run("video", func(t *testing.T) {
		testQueuedAttachmentClaim(t, "file", "clip.webm", "video/webm", "\x1a\x45\xdf\xa3webm")
	})
	t.Run("file", func(t *testing.T) {
		testQueuedAttachmentClaim(t, "file", "notes.txt", "text/plain", "queued notes")
	})
	t.Run("image", func(t *testing.T) {
		testQueuedAttachmentClaim(t, "image", "pixel.gif", "image/gif", "GIF89a\x01\x00\x01\x00\x80\x00\x00\x00\x00\x00\xff\xff\xff,\x00\x00\x00\x00\x01\x00\x01\x00\x00\x02\x02D\x01\x00;")
	})
}

func testQueuedAttachmentClaim(t *testing.T, kind, name, mimeType, content string) {
	t.Helper()
	s, ctx, token := boundedFixtureServer(t)
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	session, err := s.Auth.Authenticate(r)
	if err != nil {
		t.Fatal(err)
	}
	ctx = auth.WithSession(ctx, session)
	if _, err := s.Engine.MutateProject(ctx, Object{
		"type": "project.create", "commandId": "project", "projectId": "project",
		"workspaceRoot": t.TempDir(), "title": "Attachments",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Engine.Dispatch(ctx, Object{
		"type": "thread.create", "commandId": "thread", "threadId": "thread", "projectId": "project",
		"title": "Attachments", "modelSelection": Object{"instanceId": "fixture", "model": "fixture"},
		"runtimeMode": "full-access", "interactionMode": "default",
	}); err != nil {
		t.Fatal(err)
	}

	upload, err := s.unary(ctx, "attachments.createUploadUrl", Object{
		"type": kind, "name": name, "mimeType": mimeType, "sizeBytes": len(content),
	})
	if err != nil {
		t.Fatal(err)
	}
	pending := upload.(Object)["attachmentId"].(string)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, upload.(Object)["relativeUrl"].(string), strings.NewReader(content)))
	if w.Code != http.StatusNoContent {
		t.Fatalf("upload returned %d: %s", w.Code, w.Body.String())
	}

	path, err := s.Assets.AttachmentPath(pending)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Engine.Dispatch(ctx, Object{
		"type": "message.dispatch", "commandId": "send", "threadId": "thread", "messageId": "message",
		"text": "Read both", "attachments": []any{Object{"id": pending}, Object{"id": "pending-00000000-0000-4000-8000-000000000000"}},
	})
	if err == nil {
		t.Fatal("accepted missing second upload")
	}
	if entries, err := os.ReadDir(filepath.Dir(path)); err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(path) {
		t.Fatalf("failed dispatch should leave only the original upload: %v, %v", entries, err)
	}

	var firstID string
	for attempt := 1; attempt <= 2; attempt++ {
		_, err := s.Engine.Dispatch(ctx, Object{
			"type": "message.dispatch", "commandId": "send", "threadId": "thread", "messageId": "message",
			"text": "Read attachment", "dispatchMode": Object{"type": "defer_start"},
			"attachments": []any{Object{
				"type": kind, "id": pending, "name": name, "mimeType": mimeType, "sizeBytes": len(content),
			}},
			"context": Object{"version": 1, "records": []any{Object{
				"kind": kind, "version": 1, "contextId": "ctx_1", "label": name, "attachmentId": pending,
				"name": name, "mimeType": mimeType, "sizeBytes": len(content),
			}}},
		})
		if err != nil {
			t.Fatalf("dispatch attempt %d: %v", attempt, err)
		}
		if attempt == 2 {
			if _, err := s.unary(ctx, "attachments.delete", Object{"attachmentId": pending}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Assets.AttachmentPath(pending); !os.IsNotExist(err) {
				t.Errorf("expected pending upload to be removed, got %v", err)
			}
		}
		detail, err := s.Engine.GetThread(ctx, "thread")
		if err != nil {
			t.Fatal(err)
		}
		projection := orchestration.Obj(detail["projection"])
		messages, runs := orchestration.Arr(projection["messages"]), orchestration.Arr(projection["runs"])
		if len(messages) != 1 || len(runs) != 1 || orchestration.Obj(runs[0])["status"] != "queued" {
			t.Fatalf("attempt %d: expected one queued message, got %d messages and runs %v", attempt, len(messages), runs)
		}
		message := orchestration.Obj(messages[0])
		attachments := orchestration.Arr(message["attachments"])
		if len(attachments) != 1 {
			t.Fatalf("expected one attachment, got %v", attachments)
		}
		id := orchestration.Text(orchestration.Obj(attachments[0])["id"])
		if attempt == 1 {
			firstID = id
			continue
		}
		if id == "" || strings.HasPrefix(id, "pending-") || id != firstID {
			t.Errorf("expected a stable durable attachment ID, got %q then %q", firstID, id)
		}
		records := orchestration.Arr(orchestration.Obj(message["context"])["records"])
		if len(records) != 1 || orchestration.Obj(records[0])["attachmentId"] != id || id == pending {
			t.Errorf("context did not follow attachment claim: %v", records)
		}
		if _, err := s.unary(ctx, "attachments.delete", Object{"attachmentId": id}); err != nil {
			t.Fatal(err)
		}
		path, err := s.Assets.AttachmentPath(id)
		if err != nil {
			t.Errorf("historical attachment after pending deletion: %v", err)
		} else if data, err := os.ReadFile(path); err != nil || string(data) != content {
			t.Errorf("historical attachment bytes = %q, err = %v", data, err)
		}
		stored := orchestration.Obj(attachments[0])
		stored["localPath"] = "/client/path"
		stored["imageUrl"] = "data:image/png;base64,AAAA"
		stored["source"] = Object{"type": "base64", "data": "AAAA"}
		req, err := s.providerRequest(orchestration.RunRequest{ThreadID: "thread", Attachments: attachments, Context: message["context"]}, false)
		if err != nil {
			t.Fatalf("resolve provider attachment after pending deletion: %v", err)
		}
		if len(req.Attachments) != 1 || orchestration.Obj(req.Attachments[0])["path"] != path {
			t.Fatalf("provider attachments = %v, want path %q", req.Attachments, path)
		}
		ref := orchestration.Obj(req.Attachments[0])
		if ref["name"] != name || ref["mimeType"] != mimeType || ref["localPath"] != nil || ref["imageUrl"] != nil || ref["source"] != nil {
			t.Error("expected stored attachment metadata without client paths or native blocks")
		}
	}
}
