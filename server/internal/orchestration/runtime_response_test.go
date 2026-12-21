package orchestration

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

func pendingRuntimeResponse(t *testing.T, kind string) (*Engine, context.Context, Object) {
	t.Helper()
	return pendingDriverResponse(t, kind, "codex")
}

func pendingDriverResponse(t *testing.T, kind, driver string) (*Engine, context.Context, Object) {
	t.Helper()
	e, ctx := coreEngineFixture(t)
	e.Settings = func() Object { return Object{"providerInstances": Object{"codex": Object{"driver": driver}}} }
	coreSend(t, e, ctx, "input", "ask", false)
	data := Object{"requestId": "native", "input": Object{"questions": []any{Object{"id": "q", "question": "Which?"}, Object{"id": "other", "question": "Other?"}}}}
	if err := e.recordRunEvent(ctx, "thread", coreRunID(1), RunEvent{Type: kind, Data: data}); err != nil {
		t.Fatal(err)
	}
	cmd := coreCommand("runtime-request.respond", "response")
	cmd["requestId"] = Obj(Arr(coreProjection(t, e)["runtimeRequests"])[0])["id"]
	return e, ctx, cmd
}

func TestRuntimeQuestionAnswerAttachments(t *testing.T) {
	for _, driver := range []string{"codex", "claudeAgent"} {
		t.Run(driver, func(t *testing.T) {
			e, ctx, cmd := pendingDriverResponse(t, "question.requested", driver)
			e.ClaimAttachment = func(thread, id string) (string, func() error, error) {
				return thread + "-claimed", nil, nil
			}
			e.AttachmentPath = func(id string) (string, error) {
				if id != "thread-claimed" {
					return "", errors.New("not found")
				}
				return `/managed/a.txt`, nil
			}
			a := Object{"id": "pending-a", "type": "file", "name": `a"b.txt`, "mimeType": "text/plain", "sizeBytes": 1, "path": "/untrusted"}
			cmd["answers"] = Object{"q": []any{"yes"}, "other": Object{"answers": []any{"two"}}}
			cmd["attachmentsByQuestionId"] = Object{"q": []any{a}}
			if _, err := e.Dispatch(ctx, cmd); err != nil {
				t.Fatal(err)
			}
			p := coreProjection(t, e)
			id := Text(cmd["requestId"])
			qa := Obj(find(p, "turnItems", "item:"+id)["questionAnswer"])
			const ref = `Attached file "a\"b.txt" (read only if needed): file:///managed/a.txt`
			answers := Object{"q": []any{"yes", ref}, "other": []any{"two"}}
			if qa["requestId"] != id || !reflect.DeepEqual(qa["answers"], answers) || !reflect.DeepEqual(find(p, "runtimeRequests", id)["answers"], answers) || !reflect.DeepEqual(qa["questionTextById"], Object{"q": "Which?", "other": "Other?"}) {
				t.Fatalf("answer record: %#v", qa)
			}
			files := Arr(Obj(qa["attachmentsByQuestionId"])["q"])
			if len(files) != 1 || Obj(files[0])["id"] != "thread-claimed" || Obj(files[0])["path"] != nil {
				t.Fatalf("attachments: %#v", files)
			}
			effects, err := e.Store.Effects(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, eff := range effects {
				if eff.Kind == "respond" {
					result := Obj(eff.Payload["result"])
					if driver == "claudeAgent" {
						if Obj(Obj(result["updatedInput"])["answers"])["Which?"] != "yes, "+ref {
							t.Fatalf("Claude response: %#v", result)
						}
					} else if !reflect.DeepEqual(Obj(Obj(result["answers"])["q"])["answers"], answers["q"]) {
						t.Fatalf("provider response: %#v", result)
					}
					return
				}
			}
			t.Fatal("no provider response")
		})
	}
}

func TestRuntimeAttachmentResolutionFailureLeavesQuestionPending(t *testing.T) {
	e, ctx, cmd := pendingRuntimeResponse(t, "question.requested")
	e.AttachmentPath = func(id string) (string, error) { return "", errors.New("not found") }
	for _, id := range []string{"missing", "../outside", ""} {
		cmd["attachmentsByQuestionId"] = Object{"q": []any{Object{"id": id, "type": "file", "name": "x", "sizeBytes": 1, "mimeType": "text/plain", "localPath": "/untrusted"}}}
		if _, err := e.Dispatch(ctx, cmd); err == nil {
			t.Fatalf("accepted attachment %q", id)
		}
	}
	if find(coreProjection(t, e), "runtimeRequests", Text(cmd["requestId"]))["status"] != "pending" {
		t.Fatal("resolved after attachment failure")
	}
}

func TestRuntimeAttachmentOnlyAndTextQuestionAnswers(t *testing.T) {
	e, ctx, cmd := pendingRuntimeResponse(t, "question.requested")
	e.AttachmentPath = func(id string) (string, error) { return "/managed/" + id + ".png", nil }
	image := func(id string) Object {
		return Object{"id": id, "type": "image", "name": "x.png", "mimeType": "image/png", "sizeBytes": 10}
	}
	cmd["answers"] = Object{"other": "details"}
	cmd["attachmentsByQuestionId"] = Object{"q": []any{image("a")}, "other": []any{image("b"), image("c")}}
	if _, err := e.Dispatch(ctx, cmd); err != nil {
		t.Fatal(err)
	}
	request := find(coreProjection(t, e), "runtimeRequests", Text(cmd["requestId"]))
	const prefix = `Attached image "x.png" (read only if needed): file:///managed/`
	want := Object{"q": prefix + "a.png", "other": "details\n\n" + prefix + "b.png\n" + prefix + "c.png"}
	if !reflect.DeepEqual(request["answers"], want) {
		t.Fatalf("got %#v", request["answers"])
	}
}

func TestRuntimeCodexSessionApproval(t *testing.T) {
	e, ctx, cmd := pendingRuntimeResponse(t, "approval.requested")
	cmd["decision"] = "acceptForSession"
	if _, err := e.Dispatch(ctx, cmd); err != nil {
		t.Fatal(err)
	}
	effects, err := e.Store.Effects(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, effect := range effects {
		if effect.Kind == "respond" && Obj(effect.Payload["result"])["decision"] == "acceptForSession" {
			return
		}
	}
	t.Fatal("missing Codex session approval")
}

func TestClaudeApprovalOnlyAllowsOnce(t *testing.T) {
	e, ctx, cmd := pendingDriverResponse(t, "approval.requested", "claudeAgent")
	id := Text(cmd["requestId"])
	item := find(coreProjection(t, e), "turnItems", "item:"+id)
	var decisions []string
	for _, option := range Arr(item["options"]) {
		decisions = append(decisions, Text(Obj(option)["decision"]))
	}
	if !reflect.DeepEqual(decisions, []string{"cancel", "decline", "accept"}) {
		t.Errorf("Claude approval decisions: %v", decisions)
	}
	// Reconfiguring the instance must not change a pending callback's protocol.
	e.Settings = func() Object { return Object{} }
	for _, decision := range []string{"acceptForSession", "acceptAlways"} {
		cmd["commandId"], cmd["decision"] = decision, decision
		if _, err := e.Dispatch(ctx, cmd); err == nil {
			t.Fatalf("accepted unsupported %s", decision)
		}
		if find(coreProjection(t, e), "runtimeRequests", id)["status"] != "pending" {
			t.Fatal("unsupported decision consumed request")
		}
	}
	cmd["commandId"], cmd["decision"] = "once", "accept"
	if _, err := e.Dispatch(ctx, cmd); err != nil {
		t.Fatal(err)
	}
	effects, err := e.Store.Effects(ctx)
	if err != nil {
		t.Fatal(err)
	}
	responses := 0
	for _, effect := range effects {
		if effect.Kind == "respond" {
			responses++
			result := Obj(effect.Payload["result"])
			if result["behavior"] != "allow" || result["updatedInput"] == nil || len(result) != 2 {
				t.Fatalf("unexpected Claude response: %#v", result)
			}
		}
	}
	if responses != 1 {
		t.Fatalf("got %d responses, want one", responses)
	}
}

func TestRuntimeApprovalFeedbackRecordedWithoutPrompt(t *testing.T) {
	e, ctx, cmd := pendingRuntimeResponse(t, "approval.requested")
	cmd["decision"], cmd["feedback"] = "decline", "Please reconsider"
	if _, err := e.Dispatch(ctx, cmd); err != nil {
		t.Fatal(err)
	}
	p := coreProjection(t, e)
	id := Text(cmd["requestId"])
	mid := "approval-feedback:" + id
	m, item := find(p, "messages", mid), find(p, "turnItems", "item:"+mid)
	if len(Arr(p["runs"])) != 1 || m["text"] != cmd["feedback"] || m["creationSource"] != "server" || item["inputIntent"] != "steer" || item["messageId"] != mid || item["nodeId"] != "node:"+id || find(p, "turnItems", "item:"+id)["status"] != "cancelled" {
		t.Fatalf("feedback: %#v %#v", m, item)
	}
}
