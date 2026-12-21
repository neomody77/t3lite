package orchestration

import (
	"errors"
	"testing"
)

func TestAttachmentClaimsRollbackAndEdit(t *testing.T) {
	e, ctx := coreEngineFixture(t)
	live := 0
	e.ClaimAttachment = func(thread, id string) (string, func() error, error) {
		if id == "missing" {
			return "", nil, errors.New("missing upload")
		}
		live++
		return thread + "-claimed", func() error { live--; return nil }, nil
	}
	cmd := sendCommand("send", "a")
	file := Object{"id": "pending-a", "name": "a.jpg", "type": "image"}
	cmd["attachments"] = []any{file, Object{"id": "missing"}}
	if _, err := e.Dispatch(ctx, cmd); err == nil || live != 0 {
		t.Fatalf("partial claim not rolled back: live=%d err=%v", live, err)
	}
	cmd["attachments"] = []any{}
	if _, err := e.Dispatch(ctx, cmd); err != nil {
		t.Fatal(err)
	}
	edit := coreCommand("queued-run.edit", "edit")
	edit["attachments"] = []any{file}
	edit["text"] = "updated"
	if _, err := e.Dispatch(ctx, edit); err == nil || live != 0 {
		t.Fatalf("invalid edit retained claims: live=%d err=%v", live, err)
	}
	edit["runId"] = coreRunID(1)
	for range 2 {
		if _, err := e.Dispatch(ctx, edit); err != nil {
			t.Fatal(err)
		}
	}
	files := Arr(find(coreProjection(t, e), "messages", "a")["attachments"])
	if live != 1 || file["id"] != "pending-a" || len(files) != 1 || Obj(files[0])["id"] != "thread-claimed" {
		t.Fatalf("edit did not claim exactly once: live=%d input=%v files=%v", live, file, files)
	}
}

func TestInitialMessageClaimsAttachment(t *testing.T) {
	e, ctx := coreEngineFixture(t)
	e.ClaimAttachment = func(thread, id string) (string, func() error, error) {
		return thread + "-claimed", nil, nil
	}
	initial := Object{"messageId": "initial", "text": "first", "attachments": []any{Object{"id": "pending-a"}}}
	cmd := Object{"type": "thread.create", "threadId": "another", "projectId": "project", "commandId": "create-another", "title": "Another", "modelSelection": Object{"instanceId": "codex", "model": "fixture"}, "initialMessage": initial}
	for range 2 {
		if _, err := e.Dispatch(ctx, cmd); err != nil {
			t.Fatal(err)
		}
	}
	detail, err := e.GetThread(ctx, "another")
	if err != nil {
		t.Fatal(err)
	}
	files := Arr(find(Obj(detail["projection"]), "messages", "initial")["attachments"])
	if len(files) != 1 || Obj(files[0])["id"] != "another-claimed" {
		t.Fatalf("initial attachment: %v", files)
	}
}
