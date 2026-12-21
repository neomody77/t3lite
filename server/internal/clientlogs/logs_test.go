package clientlogs

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func sample(action string) map[string]any {
	return map[string]any{"action": action, "events": []any{map[string]any{"atMs": float64(900000), "event": "message", "route": "rtc"}}}
}
func TestWhitelist(t *testing.T) {
	for _, bad := range []map[string]any{{"action": "wait", "events": []any{}}, {"action": "upload"}, {"action": "upload", "events": make([]any, 101)}, {"action": "wait", "token": "secret"}, {"action": "upload", "events": []any{}, "id": "secret"}, {"action": "show"}} {
		if action, _ := parse(bad); action != "" {
			t.Fatal("unexpected acceptance")
		}
	}
	for k, values := range map[string][]any{"atMs": {-1.0, 900001.0, 0.5, "0", nil}, "event": {"text", nil}, "route": {"wss://private", nil}, "body": {"secret"}} {
		for _, value := range values {
			p := sample("upload")
			p["events"].([]any)[0].(map[string]any)[k] = value
			if a, _ := parse(p); a != "" {
				t.Fatalf("accepted %s", k)
			}
		}
	}
	p := sample("upload")
	items := p["events"].([]any)
	for len(items) < 100 {
		items = append(items, items[0])
	}
	p["events"] = items
	if _, events := parse(p); len(events) != 100 {
		t.Fatal("boundary rejected")
	}
	p["events"] = append(items, items[0])
	if action, _ := parse(p); action != "" {
		t.Fatal("oversize accepted")
	}
}
func startWait(t *testing.T, h *Hub, c *Client) (string, context.CancelFunc, <-chan Result) {
	t.Helper()
	ctx, cancel := context.WithCancel(c.ctx)
	t.Cleanup(cancel)
	ch := make(chan Result, 1)
	go func() { ch <- h.Handle(ctx, c, map[string]any{"action": "wait"}) }()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if l := h.local(command{Action: "list"}); len(l.Grants) == 1 {
			return l.Grants[0], cancel, ch
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("no grant")
	return "", nil, nil
}
func TestConsent(t *testing.T) {
	ctx := t.Context()
	h := newHub()
	valid := func() bool { return true }
	a, b := Bind(ctx, valid), Bind(ctx, valid)
	if len(h.local(command{Action: "list"}).Grants) != 0 || h.Handle(ctx, a, sample("respond")).Status != "denied" {
		t.Fatal("enabled by default")
	}
	id, cancel, ch := startWait(t, h, a)
	cancel()
	if (<-ch).Status != "expired" || h.local(command{"pull", id}).Status != "unavailable" {
		t.Fatal("canceled grant")
	}
	id, _, ch = startWait(t, h, b)
	q := h.local(command{"pull", id})
	if q.Status != "requested" || (<-ch).Status != "requested" || h.local(command{"pull", id}).Status != "unavailable" {
		t.Fatal("pull replay")
	}
	if h.Handle(ctx, a, sample("respond")).Status != "denied" {
		t.Fatal("cross socket")
	}
	r := h.Handle(ctx, b, sample("respond"))
	if r.Status != "stored" || r.Code != q.Code || h.Handle(ctx, b, sample("respond")).Status != "denied" {
		t.Fatal("response replay")
	}
	h.Drop(b)
	if h.local(command{"show", q.Code}).Status != "unavailable" {
		t.Fatal("retained on disconnect")
	}
}
func TestExpiration(t *testing.T) {
	ctx := t.Context()
	h := newHub()
	now := time.Now()
	h.now = func() time.Time { return now }
	c := Bind(ctx, func() bool { return true })
	id, _, ch := startWait(t, h, c)
	h.local(command{"pull", id})
	<-ch
	now = now.Add(responseWindow)
	if h.Handle(ctx, c, sample("respond")).Status != "denied" {
		t.Fatal("late response")
	}
	r := h.Handle(ctx, c, sample("upload"))
	if r.Status != "stored" || h.Handle(ctx, c, sample("upload")).Status != "denied" {
		t.Fatal("manual upload rate")
	}
	now = now.Add(lifetime)
	if h.local(command{"show", r.Code}).Status != "unavailable" {
		t.Fatal("expired report")
	}
}
func TestPrivateEndpoint(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "userdata")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "environment-id"), []byte("one\n"), 0600); err != nil {
		t.Fatal(err)
	}
	h := Start(base, "one")
	other := Start(base, "two")
	defer h.Close()
	defer other.Close()
	if h == nil || other == nil {
		t.Fatal("endpoint failed")
	}
	ctx := t.Context()
	valid := true
	c := Bind(ctx, func() bool { return valid })
	p := sample("upload")
	r := h.Handle(ctx, c, p)
	p["events"].([]any)[0].(map[string]any)["event"] = "secret"
	foreign := other.Handle(ctx, Bind(ctx, func() bool { return true }), sample("upload"))
	l, err := Query(base, "list", "")
	if err != nil || len(l.Reports) != 1 || l.Reports[0] != r.Code {
		t.Fatalf("list %v %v", l, err)
	}
	if _, err = Query(base, "show", foreign.Code); err == nil {
		t.Fatal("cross environment")
	}
	show, err := Query(base, "show", r.Code)
	data, _ := json.Marshal(show)
	if err != nil || len(show.Events) != 1 || strings.Contains(string(data), "secret") {
		t.Fatal("unexpected report")
	}
	h.mu.Lock()
	valid = false
	h.mu.Unlock()
	if _, err = Query(base, "show", r.Code); err == nil {
		t.Fatal("revoked")
	}
	replacement := Start(base, "one")
	if replacement == nil {
		t.Fatal("overlap failed")
	}
	defer replacement.Close()
	_, _, waiting := startWait(t, replacement, Bind(ctx, func() bool { return true }))
	h.Close()
	if list, err := Query(base, "list", ""); err != nil || len(list.Grants) != 1 {
		t.Fatal("old worker interfered with replacement")
	}
	replacement.Close()
	select {
	case result := <-waiting:
		if result.Status != "expired" {
			t.Fatal("shutdown consent")
		}
	case <-time.After(time.Second):
		t.Fatal("wait survived shutdown")
	}
	if _, err = Query(base, "list", ""); err == nil {
		t.Fatal("endpoint still running")
	}
}
