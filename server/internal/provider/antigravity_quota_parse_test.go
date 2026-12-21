package provider

import (
	"fmt"
	"strings"
	"testing"
)

func TestParseAntigravityQuota(t *testing.T) {
	const text = `### Session
- Context: 0 / 1048576 tokens (0%)
- Total tokens: 0

### Quota
- **Gemini Models**
  - Weekly Limit Remaining: 17% (resets 2026-12-20 23:33 +08)
  - Five Hour Limit Remaining: 92% (resets 2026-12-19 11:23 +08)
- **Claude and GPT models**
  - Weekly Limit Remaining: 62% (resets 2026-12-26 06:37 +08)
  - Five Hour Limit Remaining: 13% (resets 2026-12-19 11:37 +08)`
	want := []struct {
		kind, label   string
		minutes, used int
		reset         string
	}{
		{"weekly", "Gemini Models · Weekly", 10080, 83, "2026-12-20T15:33:00Z"},
		{"session", "Gemini Models · Five Hour", 300, 8, "2026-12-19T03:23:00Z"},
		{"weekly", "Claude and GPT models · Weekly", 10080, 38, "2026-12-25T22:37:00Z"},
		{"session", "Claude and GPT models · Five Hour", 300, 87, "2026-12-19T03:37:00Z"},
	}
	got := parseAntigravityQuota(text)
	if len(got) != len(want) {
		t.Fatalf("got %d windows, want %d", len(got), len(want))
	}
	ids := map[string]bool{}
	for i, w := range want {
		window := got[i]
		id, _ := window["id"].(string)
		if id == "" || ids[id] {
			t.Errorf("window %d has an empty or duplicate ID", i)
		}
		ids[id] = true
		if window["kind"] != w.kind || window["label"] != w.label || window["windowDurationMins"] != w.minutes || window["usedPercent"] != w.used || window["resetsAt"] != w.reset {
			t.Errorf("window %d does not match expected usage or reset", i)
		}
	}
	single := parseAntigravityQuota("### Quota\r\n- **Claude and GPT models**\r\n  - Five Hour Limit Remaining: 100%")
	if len(single) != 1 || single[0]["id"] != got[3]["id"] || single[0]["usedPercent"] != 0 {
		t.Fatal("expected stable session ID and zero usage")
	}
	if _, ok := single[0]["resetsAt"]; ok {
		t.Error("unexpected reset for a limit without a timestamp")
	}
}

func TestParseAntigravityQuotaScope(t *testing.T) {
	const text = `### Session
- **Outside**
  - Weekly Limit Remaining: 1%
### Quota
  - Weekly Limit Remaining: 2%
- **Gemini Models**
  - Weekly Limit Remaining: 101%
  - Weekly Limit Remaining: -1%
  - Weekly Limit Remaining: 3% unexpected
  - Weekly Limit Remaining: 0% (resets 2026-02-30 11:23 +08)
  - Weekly Limit Remaining: 10%
- malformed group
  - Five Hour Limit Remaining: 50%
### Other
- **Outside**
  - Five Hour Limit Remaining: 4%`
	got := parseAntigravityQuota(text)
	if len(got) != 1 || got[0]["usedPercent"] != 100 {
		t.Fatal("expected only the first valid quota limit")
	}
	if _, ok := got[0]["resetsAt"]; ok {
		t.Error("invalid calendar date should be omitted")
	}
	if len(parseAntigravityQuota(strings.Replace(text, "### Quota", "### Quota details", 1))) != 0 {
		t.Error("accepted a non-quota section")
	}
}

func TestParseAntigravityQuotaBounds(t *testing.T) {
	var text strings.Builder
	text.WriteString("### Quota\n")
	for i := 0; i < 33; i++ {
		fmt.Fprintf(&text, "- **Group %d**\n  - Weekly Limit Remaining: 99%%\n", i)
	}
	if len(parseAntigravityQuota(text.String())) != 32 {
		t.Error("expected the window count to be capped at 32")
	}
	if len(parseAntigravityQuota(text.String()+strings.Repeat("x", 64*1024))) != 0 {
		t.Error("accepted oversized input")
	}
}
