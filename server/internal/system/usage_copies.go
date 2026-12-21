package system

func mergeArchivedUsage(records []Object) []Object {
	out := make([]Object, 0, len(records))
	byKey := map[string]Object{}
	for _, record := range records {
		key := text(record["dedupeKey"])
		if key == "" {
			out = append(out, record)
			continue
		}
		key = text(record["provider"]) + "\x00" + text(record["sessionId"]) + "\x00" + key
		held := byKey[key]
		if held == nil {
			held = copyObject(record)
			if obj(held["totals"]) == nil {
				held["totals"] = Object{}
			}
			byKey[key] = held
			out = append(out, held)
			continue
		}
		for _, channel := range []string{"uncachedInputTokens", "cachedInputTokens", "cacheCreationTokens", "outputTokens", "reasoningTokens"} {
			obj(held["totals"])[channel] = max(number(obj(held["totals"])[channel]), number(obj(record["totals"])[channel]))
		}
		if cost := record["reportedCostUsd"]; cost != nil && (held["reportedCostUsd"] == nil || number(cost) > number(held["reportedCostUsd"])) {
			held["reportedCostUsd"] = cost
		}
	}
	return out
}
