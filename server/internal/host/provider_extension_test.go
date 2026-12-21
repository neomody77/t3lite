package host

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"t3lite.local/server/internal/compat"
	"t3lite.local/server/internal/config"
	"t3lite.local/server/internal/orchestration"
)

func TestProviderNotificationHostBridgeDoesNotCancel(t *testing.T) {
	for _, scenario := range []string{"normal-extension", "retry-warning", "foreign-child", "real-failure", "unsupported-request"} {
		t.Run(scenario, func(t *testing.T) {
			base := t.TempDir()
			workspace := filepath.Join(base, "workspace")
			if err := os.MkdirAll(filepath.Join(base, "userdata"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(workspace, 0700); err != nil {
				t.Fatal(err)
			}
			capture := filepath.Join(base, "native-methods.jsonl")
			mock := filepath.Join(base, "mock-codex.mjs")
			js := `#!/usr/bin/env node
import fs from 'node:fs';import readline from 'node:readline';
const scenario=SCENARIO,capture=CAPTURE;
const send=v=>process.stdout.write(JSON.stringify(v)+'\n');
const notify=(method,params)=>send({method,params});
function complete(){notify('item/agentMessage/delta',{threadId:'native-parent',turnId:'native-turn',itemId:'message-1',delta:'host bridge completed after extension'});notify('turn/completed',{threadId:'native-parent',turn:{id:'native-turn',status:'completed'}});}
for await(const line of readline.createInterface({input:process.stdin,crlfDelay:Infinity})){
 const v=JSON.parse(line);fs.appendFileSync(capture,JSON.stringify({method:v.method??null,id:v.id??null,rejected:v.error?.code??null})+'\n');
 if(v.method==='initialize')send({id:v.id,result:{}});
 else if(v.method==='thread/start'||v.method==='thread/resume')send({id:v.id,result:{thread:{id:'native-parent'}}});
 else if(v.method==='turn/start'){
  send({id:v.id,result:{turn:{id:'native-turn'}}});
  if(scenario==='normal-extension')notify('thread/status/changed',{threadId:'native-parent',status:{type:'active'},private:'HOST_RAW_EXTENSION_SENTINEL'});
  if(scenario==='retry-warning')notify('error',{threadId:'native-parent',turnId:'native-turn',willRetry:true,error:{message:'HOST_RAW_EXTENSION_SENTINEL'}});
  if(scenario==='foreign-child')notify('turn/completed',{threadId:'native-child',turn:{id:'child-turn',status:'failed'},private:'HOST_RAW_EXTENSION_SENTINEL'});
  if(scenario==='real-failure'){notify('error',{threadId:'native-parent',turnId:'native-turn',willRetry:false,error:{message:'real fixture failure remains fatal'}});continue;}
  if(scenario==='unsupported-request'){send({id:'unsupported-native',method:'fixture/requestUnknownControl',params:{threadId:'native-parent',turnId:'native-turn'}});continue;}
  complete();
 }else if(v.id==='unsupported-native'&&v.error?.code===-32601)complete();
 else if(v.method==='turn/interrupt')send({id:v.id,result:{}});
}
`
			scenarioJSON, _ := json.Marshal(scenario)
			captureJSON, _ := json.Marshal(capture)
			js = strings.ReplaceAll(strings.ReplaceAll(js, "SCENARIO", string(scenarioJSON)), "CAPTURE", string(captureJSON))
			if err := os.WriteFile(mock, []byte(js), 0700); err != nil {
				t.Fatal(err)
			}
			settings := Object{"providerInstances": Object{"codex": Object{"driver": "codex", "enabled": false, "config": Object{}}, "claudeAgent": Object{"driver": "claudeAgent", "enabled": false, "config": Object{}}, "fixture": Object{"driver": "codex", "enabled": true, "config": Object{"binaryPath": mock}}}}
			raw, _ := json.Marshal(settings)
			if os.WriteFile(filepath.Join(base, "userdata/settings.json"), raw, 0600) != nil {
				t.Fatal("fixture settings failed")
			}
			streams := map[string]bool{}
			for method, info := range compat.RPCMethods() {
				streams[method] = info.Stream
			}
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			app, err := New(ctx, Config{BaseDir: base, Cwd: workspace, EnvironmentID: "provider-extension-fixture", BaseURL: "http://fixture.invalid", RPCScopes: compat.RPCScopes(), RPCStreams: streams})
			if err != nil {
				t.Fatal(err)
			}
			defer app.Close()
			if _, err = app.Engine.MutateProject(ctx, Object{"type": "project.create", "commandId": "project", "projectId": "project", "workspaceRoot": workspace, "title": "Offline provider fixture"}); err != nil {
				t.Fatal(err)
			}
			if _, err = app.Engine.Dispatch(ctx, Object{"type": "thread.create", "commandId": "thread", "threadId": "thread", "projectId": "project", "title": "Offline provider fixture", "modelSelection": Object{"instanceId": "fixture", "model": "fixture"}, "runtimeMode": "full-access", "interactionMode": "default"}); err != nil {
				t.Fatal(err)
			}
			wake, unsub := app.Store.Subscribe()
			defer unsub()
			if _, err = app.Engine.Dispatch(ctx, Object{"type": "message.dispatch", "commandId": "send-once", "threadId": "thread", "messageId": "user-message", "text": "offline extension fixture", "attachments": []any{}, "dispatchMode": Object{"type": "queue_after_active"}}); err != nil {
				t.Fatal(err)
			}
			var projection Object
			for {
				detail, err := app.Engine.GetThread(ctx, "thread")
				if err != nil {
					t.Fatal(err)
				}
				projection = orchestration.Obj(detail["projection"])
				runs := orchestration.Arr(projection["runs"])
				if len(runs) == 1 {
					status := orchestration.Text(orchestration.Obj(runs[0])["status"])
					if status == "completed" || status == "failed" || status == "interrupted" {
						break
					}
				}
				select {
				case <-ctx.Done():
					t.Fatal("offline host bridge timeout")
				case <-wake:
				}
			}
			want := "completed"
			if scenario == "real-failure" {
				want = "failed"
			}
			status := orchestration.Text(orchestration.Obj(orchestration.Arr(projection["runs"])[0])["status"])
			if status != want {
				t.Fatalf("host bridge status=%s want=%s", status, want)
			}
			assistant := 0
			for _, v := range orchestration.Arr(projection["messages"]) {
				m := orchestration.Obj(v)
				if m["role"] == "assistant" && m["text"] == "host bridge completed after extension" {
					assistant++
				}
			}
			if want == "completed" && assistant != 1 {
				t.Fatal("host bridge cancelled/lost normal delta or duplicated result")
			}
			events, err := app.Store.Events(ctx, 0, "thread", 4096)
			if err != nil {
				t.Fatal(err)
			}
			fixtures := []Object{{"name": scenario + "-snapshot", "projection": projection}}
			for _, event := range events {
				if event.Kind == "domain" {
					fixtures = append(fixtures, Object{"name": scenario + "-event", "stream": Object{"kind": "event", "sequence": event.Sequence, "event": event.Body}})
				}
			}
			raw, _ = json.Marshal(fixtures)
			if strings.Contains(string(raw), "HOST_RAW_EXTENSION_SENTINEL") {
				t.Fatal("raw native extension payload leaked")
			}
			methods, err := os.ReadFile(capture)
			if err != nil {
				t.Fatal(err)
			}
			starts, rejected, interrupts := 0, 0, 0
			for _, line := range strings.Split(string(methods), "\n") {
				var m Object
				if json.Unmarshal([]byte(line), &m) != nil {
					continue
				}
				if m["method"] == "turn/start" {
					starts++
				}
				if m["method"] == "turn/interrupt" {
					interrupts++
				}
				if m["id"] == "unsupported-native" && m["rejected"] == float64(-32601) {
					rejected++
				}
			}
			if starts != 1 {
				t.Fatal("host replayed native run")
			}
			if want == "completed" && interrupts != 0 {
				t.Fatal("normal extension triggered native interrupt")
			}
			if scenario == "unsupported-request" && rejected != 1 {
				t.Fatal("unknown native request was silently accepted or lost")
			}
			if os.Getenv("T3LITE_TS_ORACLE") == "1" {
				_, file, _, _ := runtime.Caller(0)
				payload := filepath.Join(base, "codec.json")
				if os.WriteFile(payload, raw, 0600) != nil {
					t.Fatal("codec fixture write failed")
				}
				oracle := exec.Command("node", filepath.Join(filepath.Dir(file), "../orchestration/testdata/failure-oracle.mjs"), payload)
				oracle.Dir = filepath.Clean(filepath.Join(filepath.Dir(file), "../../..", "clients/web"))
				if out, err := oracle.CombinedOutput(); err != nil {
					t.Fatalf("original codec rejected offline host fixture: %v %.1000s", err, out)
				}
			}
		})
	}
}

func TestRemovedProviderNotAdvertised(t *testing.T) {
	dir := t.TempDir()
	settings, err := config.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte(`{"providerInstances":{"google_work":{"driver":"antigravity","enabled":true,"config":{"customModels":["saved"]}},"work_codex":{"driver":"codex","enabled":false,"config":{}}}}`)
	if err = os.WriteFile(filepath.Join(dir, "userdata", "settings.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	settings, err = config.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{Settings: settings}
	instances := s.providerInstances()
	if instances["google_work"] == nil {
		t.Fatal("saved native Antigravity instance missing")
	}
	if def := orchestration.Obj(instances["antigravity"]); def == nil || def["driver"] != "antigravity" || def["enabled"] != false {
		t.Fatalf("expected default disabled antigravity slot, got %#v", def)
	}
	if def := orchestration.Obj(instances["pi"]); def == nil || def["driver"] != "pi" || def["enabled"] != false {
		t.Fatalf("expected default disabled pi slot, got %#v", def)
	}
	if instances["work_codex"] == nil || instances["codex"] == nil || instances["claudeAgent"] == nil {
		t.Fatal("unrelated providers removed")
	}
	if orchestration.Obj(settings.Get()["providerInstances"])["google_work"] == nil {
		t.Fatal("saved provider data deleted")
	}
}
