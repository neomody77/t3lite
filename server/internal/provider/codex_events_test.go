package provider

import (
	"reflect"
	"testing"
)

func TestCodexItemMapping(t *testing.T) {
	type frame = map[string]any
	var kinds []string
	var payloads []frame
	s := codexSession{nativeThread: "thread", nativeTurn: "turn", tools: map[string]frame{}, streamedMessages: map[string]bool{}, emit: func(kind string, data frame) { kinds = append(kinds, kind); payloads = append(payloads, data) }}
	send := func(method string, data frame) {
		t.Helper()
		if err := s.handle(frame{"method": method, "params": data}); err != nil {
			t.Fatal(err)
		}
	}
	send("item/started", frame{"item": frame{"type": "agentMessage", "id": "a", "phase": "commentary"}})
	send("item/agentMessage/delta", frame{"itemId": "a", "delta": "A"})
	send("item/completed", frame{"item": frame{"type": "agentMessage", "id": "a", "text": "A!"}})
	send("item/commandExecution/outputDelta", frame{"itemId": "c", "delta": "out"})
	send("item/plan/delta", frame{"itemId": "p", "delta": "#"})
	send("item/completed", frame{"item": frame{"type": "plan", "id": "p", "text": "# Plan"}})
	send("turn/plan/updated", frame{"turnId": "turn", "plan": []any{frame{"step": "check", "status": "inProgress"}}})
	send("item/completed", frame{"item": frame{"type": "agentMessage", "id": "b", "phase": "final_answer", "text": "B"}})
	want := []string{"text.started", "text.delta", "text.completed", "tool.delta", "plan.delta", "plan.completed", "plan.updated", "text.completed"}
	if !reflect.DeepEqual(kinds, want) {
		t.Fatalf("events %v", kinds)
	}
	if payloads[0]["phase"] != "commentary" || payloads[2]["itemId"] != "a" || payloads[2]["text"] != "A!" || payloads[3]["type"] != "commandExecution" || payloads[5]["text"] != "# Plan" || payloads[7]["phase"] != "final_answer" {
		t.Fatalf("payloads %v", payloads)
	}
}
