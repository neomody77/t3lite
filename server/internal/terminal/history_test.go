package terminal

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestCloseRespectsDeleteHistory(t *testing.T) {
	m, p := terminalFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ch, e := m.Subscribe(ctx, "terminal.attach", p)
	if e != nil {
		t.Fatal(e)
	}
	<-ch
	p["data"] = "printf '__KEEP_HISTORY__\\n'\n"
	invoke(t, m, "terminal.write", p)
	eventUntil(t, ctx, ch, func(e map[string]any) bool {
		return e["type"] == "output" && strings.Contains(e["data"].(string), "__KEEP_HISTORY__")
	})
	invoke(t, m, "terminal.close", p)
	reopened := invoke(t, m, "terminal.open", p).(map[string]any)
	if !strings.Contains(reopened["history"].(string), "__KEEP_HISTORY__") {
		t.Fatal("close discarded retained history")
	}
	p["deleteHistory"] = true
	invoke(t, m, "terminal.close", p)
	p["resume"], p["restartIfNotRunning"] = true, true
	resumed, err := m.Subscribe(ctx, "terminal.attach", p)
	if err != nil {
		t.Fatal(err)
	}
	if frame := receiveFrame(t, ctx, resumed); frame["type"] != "closed" || frame["terminalId"] != p["terminalId"] || frame["threadId"] != p["threadId"] {
		t.Fatalf("expected closed on resume, got %v", frame)
	}
	if _, err := m.Dispatch(ctx, "terminal.getSnapshot", p); err == nil {
		t.Fatal("resume recreated closed session")
	}
	reopened = invoke(t, m, "terminal.open", p).(map[string]any)
	if resumedSnapshot := receiveFrame(t, ctx, resumed)["snapshot"].(map[string]any); resumedSnapshot["pid"] != reopened["pid"] {
		t.Fatal("resumed stream missed explicit reopen")
	}
	if reopened["history"] != "" {
		t.Fatal("deleteHistory did not delete retained history")
	}
}
