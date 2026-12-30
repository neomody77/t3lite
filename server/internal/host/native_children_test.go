package host

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"t3lite.local/server/internal/compat"
	"t3lite.local/server/internal/orchestration"
)

// Exercise the actual CLI bridge, not a synthetic Runner: a capability bit on
// its own must never be enough to enable a control for an unrelated process.
func TestClaudeNativeChildRoundTrip(t *testing.T) {
	t.Run("during turn", func(t *testing.T) { testClaudeChildStop(t, false) })
	t.Run("after parent reply", func(t *testing.T) { testClaudeChildStop(t, true) })
}

func testClaudeChildStop(t *testing.T, earlyReply bool) {
	const cli = `#!/usr/bin/env node
import readline from 'node:readline';
const early = EARLY_REPLY;
const finishBeta = () => send({type:'user',message:{content:[{type:'tool_result',tool_use_id:'tool-beta',content:'beta result'}]}});
const send = frame => process.stdout.write(JSON.stringify(frame)+'\n');
for await (const line of readline.createInterface({input:process.stdin})) {
 const value = JSON.parse(line);
 if (value.type === 'user') {
   send({type:'system',subtype:'init',session_id:'fixture-parent'});
   send({type:'stream_event',event:{type:'message_start',message:{id:'parent-message'}}});
   for (const id of ['alpha','beta']) {
     const tool = {type:'tool_use',id:'tool-'+id,name:'Agent',input:{description:id,prompt:'test '+id,run_in_background:id==='alpha'}};
     send({type:'assistant',message:{id:'parent-message',content:[tool]}});
   }
   send({type:'system',subtype:'task_started',tool_use_id:'tool-alpha',task_id:'private-native-alpha',is_backgrounded:true});
   send({type:'assistant',parent_tool_use_id:'tool-beta',message:{content:[{type:'tool_use',id:'private-read',name:'Read',input:{file_path:'sample.txt',offset:2,limit:5,unknown:'private-path'}}]}});
   send({type:'user',parent_tool_use_id:'tool-beta',message:{content:[{type:'tool_result',tool_use_id:'private-read',content:'sample preview',metadata:'private-output'}]}});
   if (early) {
     finishBeta();
     send({type:'assistant',message:{id:'interim',content:[{type:'text',text:'still working'}]}});
     send({type:'result',subtype:'success',is_error:false,session_id:'fixture-parent',result:'still working'});
   }
   send({type:'system',subtype:'task_progress',task_id:'private-native-alpha',last_tool_name:'Bash',summary:'private-sentinel'});
 } else {
   if (value.request?.subtype!=='stop_task'||value.request?.task_id!=='private-native-alpha') process.exit(2);
   send({type:'control_response',response:{subtype:'success',request_id:value.request_id,response:{}}});
   send({type:'system',subtype:'task_notification',task_id:'private-native-alpha',status:'stopped'});
   if (!early) finishBeta();
   send({type:'assistant',message:{id:'parent-answer',content:[{type:'text',text:'parent finished'}]}});
   send({type:'result',subtype:'success',is_error:false,session_id:'fixture-parent',result:'parent finished'});
   break;
 }
}
`
	base := t.TempDir()
	mock := filepath.Join(base, "mock-claude.mjs")
	script := strings.Replace(cli, "EARLY_REPLY", strconv.FormatBool(earlyReply), 1)
	if err := os.WriteFile(mock, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(base, "userdata"), 0700); err != nil {
		t.Fatal(err)
	}
	config, _ := json.Marshal(Object{"providerInstances": Object{"codex": Object{"driver": "codex", "enabled": false, "config": Object{}}, "claudeAgent": Object{"driver": "claudeAgent", "enabled": false, "config": Object{}}, "fixture": Object{"driver": "claudeAgent", "enabled": true, "config": Object{"binaryPath": mock}}}})
	if err := os.WriteFile(filepath.Join(base, "userdata/settings.json"), config, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	app, err := New(ctx, Config{BaseDir: base, Cwd: base, EnvironmentID: "child-fixture", BaseURL: "http://fixture.invalid", RPCScopes: compat.RPCScopes()})
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	if _, err = app.Engine.MutateProject(ctx, Object{"type": "project.create", "commandId": "project", "projectId": "project", "workspaceRoot": base, "title": "Fixture"}); err != nil {
		t.Fatal(err)
	}
	dispatch := func(cmd Object) {
		t.Helper()
		cmd["threadId"] = "thread"
		if _, err := app.Engine.Dispatch(ctx, cmd); err != nil {
			t.Fatal(err)
		}
	}
	dispatch(Object{"type": "thread.create", "commandId": "thread", "projectId": "project", "title": "Child test", "modelSelection": Object{"instanceId": "fixture", "model": "fixture"}, "runtimeMode": "full-access", "interactionMode": "default"})
	wake, unsub := app.Store.Subscribe()
	defer unsub()
	dispatch(Object{"type": "message.dispatch", "commandId": "send", "messageId": "initial", "text": "offline test", "attachments": []any{}, "dispatchMode": Object{"type": "queue_after_active"}})
	requested := false
	for {
		detail, err := app.Engine.GetThread(ctx, "thread")
		if err != nil {
			t.Fatal(err)
		}
		p := orchestration.Obj(detail["projection"])
		runs, children := orchestration.Arr(p["runs"]), orchestration.Arr(p["subagents"])
		if len(runs) == 1 {
			run := orchestration.Obj(runs[0])
			status := run["status"]
			if status == "failed" || status == "interrupted" {
				t.Fatalf("unexpected parent state %v", status)
			}
			if len(children) == 2 {
				first, second := orchestration.Obj(children[0]), orchestration.Obj(children[1])
				if !requested && first["canStop"] == true && strings.Contains(orchestration.Text(first["progress"]), "Bash") {
					if earlyReply && (status != "running" || first["status"] != "running" || second["status"] != "completed") {
						t.Fatalf("after early reply: parent=%v alpha=%v beta=%v", status, first["status"], second["status"])
					}
					if first["title"] != "alpha" || second["title"] != "beta" || second["canStop"] == true {
						t.Fatal("incorrect targets")
					}
					cmd := Object{"type": "subagent.stop", "commandId": "stop-one", "runId": run["id"], "subagentId": first["id"]}
					dispatch(cmd)
					dispatch(cmd)
					requested = true
				}
				if status == "completed" {
					if !requested || first["status"] != "cancelled" || second["status"] != "completed" || second["result"] != "beta result" {
						t.Fatalf("bad child outcomes: %v / %v", first["status"], second["status"])
					}
					steps := orchestration.Arr(second["activitySteps"])
					if len(steps) != 2 || orchestration.Obj(steps[0])["status"] != "running" || orchestration.Obj(steps[1])["status"] != "completed" {
						t.Fatal("missing tool lifecycle on completed sibling")
					}
					start := orchestration.Obj(orchestration.Obj(steps[0])["detail"])
					end := orchestration.Obj(orchestration.Obj(steps[1])["detail"])
					if start["filePath"] != "sample.txt" || end["output"] != "sample preview" {
						t.Fatal("missing child input or result preview")
					}
					other, _ := json.Marshal(first)
					if strings.Contains(string(other), "sample") {
						t.Fatal("child details crossed siblings")
					}
					for _, step := range steps {
						if orchestration.Obj(step)["label"] != "Read" || orchestration.Obj(step)["kind"] != "tool" {
							t.Fatal("wrong tool or sibling activity mixed in")
						}
					}
					messages := orchestration.Arr(p["messages"])
					wantMessages := 2
					if earlyReply {
						wantMessages++
						if len(messages) < 2 || orchestration.Obj(messages[1])["text"] != "still working" {
							t.Fatal("expected interim reply before final summary")
						}
					}
					if len(messages) != wantMessages || orchestration.Obj(messages[wantMessages-1])["text"] != "parent finished" {
						t.Fatal("child leaked into parent reply")
					}
					raw, _ := json.Marshal(p)
					if strings.Contains(string(raw), "private-") {
						t.Fatal("raw provider fields on the wire")
					}
					return
				}
			}
		}
		select {
		case <-ctx.Done():
			t.Fatalf("child bridge stalled: children=%d stop=%v", len(children), requested)
		case <-wake:
		}
	}
}
