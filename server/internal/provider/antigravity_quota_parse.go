package provider

import (
	"bufio"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	antigravityQuotaGroup = regexp.MustCompile(`^- \*\*([A-Za-z0-9][A-Za-z0-9 &+./()-]{0,79})\*\*$`)
	antigravityQuotaLimit = regexp.MustCompile(`^  - (Weekly|Five Hour) Limit Remaining: (100|[1-9]?[0-9])%(?: \(resets ([0-9]{4}-[0-9]{2}-[0-9]{2} [0-9]{2}:[0-9]{2} [+-](?:[01][0-9]|2[0-3]))\))?$`)
)

// parseAntigravityQuota reads only the first ACP Quota section. Ignore session
// token counts and never include unrecognized status text in the result.
func parseAntigravityQuota(text string) []map[string]any {
	if len(text) > 64*1024 {
		return nil
	}
	var windows []map[string]any
	seen := make(map[string]bool)
	scanner := bufio.NewScanner(strings.NewReader(text))
	inQuota := false
	group := ""
	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), " \t")
		if !inQuota {
			inQuota = line == "### Quota"
			continue
		}
		if strings.HasPrefix(line, "#") {
			break
		}
		if line == "" {
			continue
		}
		if !strings.HasPrefix(line, "  - ") {
			group = ""
			if match := antigravityQuotaGroup.FindStringSubmatch(line); match != nil {
				group = strings.Join(strings.Fields(match[1]), " ")
			}
			continue
		}
		if group == "" {
			continue
		}
		match := antigravityQuotaLimit.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		kind, minutes := "weekly", 10080
		if match[1] == "Five Hour" {
			kind, minutes = "session", 300
		}
		id := "antigravity:" + strings.ToLower(group) + ":" + kind
		// The shared exhaustion matcher uses these prefixes to keep pools independent.
		switch strings.ToLower(group) {
		case "gemini models":
			id = "gemini-" + kind
		case "claude and gpt models":
			id = "3p-" + kind
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		remaining, _ := strconv.Atoi(match[2]) // bounded to 0..100 by the pattern
		window := map[string]any{
			"id": id, "kind": kind, "label": group + " · " + match[1],
			"usedPercent": 100 - remaining, "windowDurationMins": minutes,
		}
		if match[3] != "" {
			if reset, err := time.Parse("2006-01-02 15:04 -07", match[3]); err == nil {
				window["resetsAt"] = reset.UTC().Format(time.RFC3339)
			}
		}
		windows = append(windows, window)
		if len(windows) == 32 {
			break
		}
	}
	return windows
}
