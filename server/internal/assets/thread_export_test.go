package assets

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"strings"
	"testing"

	"t3lite.local/server/internal/store"
)

func TestThreadExportArchive(t *testing.T) {
	s, mux, _ := fixture(t)
	ctx := context.Background()
	img := pngBytes(t)
	encoded := base64.StdEncoding.EncodeToString(img)

	att, err := s.StoreAttachment("att-msg-1", "shot.png", "image/png", bytes.NewReader(img), int64(len(img)))
	if err != nil {
		t.Fatal(err)
	}

	// Create a linked child thread for the subagent item.
	if _, err := s.cfg.Engine.Dispatch(ctx, Object{
		"type":           "thread.create",
		"commandId":      "thread-child",
		"threadId":       "thread-child-1",
		"projectId":      "p",
		"title":          "Child Thread",
		"modelSelection": Object{"instanceId": "codex", "model": "fixture"},
	}); err != nil {
		t.Fatal(err)
	}
	_, err = s.cfg.Engine.Store.Update(ctx, "", nil, func(tx *store.Tx) (any, error) {
		child, err := tx.Get("thread", "thread-child-1")
		if err != nil {
			return nil, err
		}
		child["turnItems"] = []any{
			Object{"id": "child-user", "type": "user_message", "ordinal": 1, "text": "Inspect child"},
			Object{"id": "child-asst", "type": "assistant_message", "ordinal": 2, "text": "Child done </script>"},
		}
		return nil, tx.Put("thread", "thread-child-1", child)
	})
	if err != nil {
		t.Fatal(err)
	}

	_, err = s.cfg.Engine.Store.Update(ctx, "", nil, func(tx *store.Tx) (any, error) {
		p, err := tx.Get("thread", "thread-test")
		if err != nil {
			return nil, err
		}
		th := obj(p["thread"])
		th["title"] = "右键导出 / 历史记录"
		p["messages"] = []any{
			Object{
				"id":        "msg-1",
				"role":      "user",
				"text":      "Please check this image",
				"createdAt": "2026-12-20T01:00:00Z",
				"attachments": []any{
					att,
					Object{"id": "att-missing", "name": "gone.png", "mimeType": "image/png", "type": "image", "sizeBytes": 12},
				},
			},
		}
		p["turnItems"] = []any{
			Object{
				"id":        "item-user",
				"type":      "user_message",
				"ordinal":   1,
				"messageId": "msg-1",
				"text":      "Please check this image",
				"startedAt": "2026-12-20T01:00:00Z",
				"attachments": []any{
					att,
					Object{"id": "att-missing", "name": "gone.png", "mimeType": "image/png", "type": "image", "sizeBytes": 12},
				},
			},
			Object{
				"id":        "item-reason",
				"type":      "reasoning",
				"ordinal":   2,
				"text":      "Thinking carefully about </script> safety",
				"startedAt": "2026-12-20T01:00:01Z",
			},
			Object{
				"id":       "item-tool-result",
				"type":     "dynamic_tool",
				"ordinal":  3,
				"toolName": "Read",
				"status":   "completed",
				"input":    Object{"path": "shot.png"},
				"output": Object{
					"result": []any{
						Object{
							"type": "image",
							"source": Object{
								"type":       "base64",
								"media_type": "image/png",
								"data":       encoded,
							},
						},
					},
				},
			},
			Object{
				"id":       "item-tool-content",
				"type":     "dynamic_tool",
				"ordinal":  4,
				"toolName": "Screenshot",
				"status":   "completed",
				"output": Object{
					"content": []any{
						Object{"type": "image", "mimeType": "image/png", "data": encoded},
					},
				},
			},
			Object{
				"id":       "item-cmd",
				"type":     "command_execution",
				"ordinal":  5,
				"exitCode": 0,
				"input":    "ls -la",
				"output":   "ok",
			},
			Object{
				"id":       "item-diff",
				"type":     "file_change",
				"ordinal":  6,
				"fileName": "a.txt",
				"diffStr":  "+hello\n-world",
			},
			Object{
				"id":            "item-sub",
				"type":          "subagent",
				"ordinal":       7,
				"title":         "Helper",
				"status":        "completed",
				"prompt":        "do work",
				"childThreadId": "thread-child-1",
				"activitySteps": []any{Object{"status": "completed", "label": "Bash"}},
			},
			Object{
				"id":       "item-handoff",
				"type":     "handoff",
				"ordinal":  8,
				"strategy": "summary",
				"toModel":  "fixture-2",
			},
			Object{
				"id":      "item-notice",
				"type":    "system_notice",
				"ordinal": 9,
				"message": "Notice text",
			},
			Object{
				"id":      "item-err",
				"type":    "error",
				"ordinal": 10,
				"message": "Something failed",
			},
			Object{
				"id":      "item-asst",
				"type":    "assistant_message",
				"ordinal": 11,
				"text":    "All done!",
			},
		}
		return nil, tx.Put("thread", "thread-test", p)
	})
	if err != nil {
		t.Fatal(err)
	}

	result, err := s.CreateURL(ctx, Object{"_tag": "thread-export", "threadId": "thread-test"})
	if err != nil {
		t.Fatal(err)
	}
	oracle(t, []Object{{"method": "assets.createUrl", "value": result}})
	relURL := text(result["relativeUrl"])
	if !strings.HasPrefix(relURL, "/api/assets/") || strings.ContainsAny(relURL, "?#\\") {
		t.Fatalf("invalid relativeUrl: %s", relURL)
	}

	w := request(mux, "GET", relURL, "")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/zip" {
		t.Fatalf("expected application/zip, got %s", ct)
	}
	disp, _, err := mime.ParseMediaType(w.Header().Get("Content-Disposition"))
	if err != nil || disp != "attachment" {
		t.Fatalf("expected attachment disposition, got %q (%v)", w.Header().Get("Content-Disposition"), err)
	}

	zr, err := zip.NewReader(bytes.NewReader(w.Body.Bytes()), int64(w.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{}
	for _, zf := range zr.File {
		rc, err := zf.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		files[zf.Name] = b
	}
	for _, required := range []string{"thread.json", "transcript.md", "index.html"} {
		if _, ok := files[required]; !ok {
			t.Fatalf("missing %s in archive", required)
		}
	}

	var doc exportDoc
	if err := json.Unmarshal(files["thread.json"], &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Title != "右键导出 / 历史记录" {
		t.Fatalf("unexpected title: %q", doc.Title)
	}
	if doc.Stats.SubagentThreads != 1 || doc.SubagentThreads["thread-child-1"] == nil {
		t.Fatalf("expected linked subagent child thread, got stats=%+v", doc.Stats)
	}
	if doc.Stats.MissingAttachments != 1 {
		t.Fatalf("expected 1 missing attachment, got %+v", doc.Stats)
	}
	foundMsgImg := false
	foundToolImg := false
	for _, a := range doc.Attachments {
		if a.ID == "att-msg-1" {
			foundMsgImg = true
			if !bytes.Equal(files[a.ZipPath], img) {
				t.Fatalf("message attachment bytes mismatch at %s", a.ZipPath)
			}
		}
		if a.Source == "tool_output_image" {
			foundToolImg = true
			if !bytes.Equal(files[a.ZipPath], img) {
				t.Fatalf("tool image bytes mismatch at %s", a.ZipPath)
			}
		}
	}
	if !foundMsgImg || !foundToolImg {
		t.Fatalf("expected both message and tool images in manifest: %+v", doc.Attachments)
	}

	md := string(files["transcript.md"])
	for _, want := range []string{"右键导出 / 历史记录", "Please check this image", "Thinking carefully", "Tool: Read", "Subagent: Helper", "Child done", "gone.png", "All done!"} {
		if !strings.Contains(md, want) {
			t.Fatalf("transcript.md missing %q", want)
		}
	}

	html := string(files["index.html"])
	start := strings.Index(html, `<script id="t3-export-data" type="application/json">`)
	if start < 0 {
		t.Fatal("missing embedded JSON script tag in index.html")
	}
	start += len(`<script id="t3-export-data" type="application/json">`)
	end := strings.Index(html[start:], `</script>`)
	if end < 0 {
		t.Fatal("missing closing script tag in index.html")
	}
	embedded := html[start : start+end]
	if strings.Contains(embedded, "</script") {
		t.Fatal("unescaped </script found inside embedded JSON")
	}
	var viewerPayload map[string]any
	if err := json.Unmarshal([]byte(embedded), &viewerPayload); err != nil {
		t.Fatalf("embedded JSON invalid: %v", err)
	}

	// Unknown thread must fail with AssetWorkspaceAssetNotFoundError.
	if _, err := s.CreateURL(ctx, Object{"_tag": "thread-export", "threadId": "nonexistent-thread"}); err == nil {
		t.Fatal("expected error for unknown thread")
	} else if ae, ok := err.(*Error); !ok || text(ae.Value["_tag"]) != "AssetWorkspaceAssetNotFoundError" {
		t.Fatalf("unexpected error for unknown thread: %v", err)
	}
}
