package orchestration

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf16"

	"t3lite.local/server/internal/attachmentref"
	"t3lite.local/server/internal/store"
)

const (
	olderTitleLimit   = 15
	olderMessageLimit = 5
	searchScanLimit   = 20000
	searchHitLimit    = 2000
	searchByteLimit   = 32 << 20
)

type rankedThread struct {
	id             string
	older          bool
	match          Object
	quality, score float64
	picked, exact  int
	whole          bool
}

func titleClass(q float64) int {
	switch {
	case q >= 1.5:
		return 3
	case q >= .7:
		return 2
	case q >= .4:
		return 1
	}
	return 0
}

func betterTitle(a, b rankedThread) int {
	x, y := titleClass(a.quality), titleClass(b.quality)
	return cmp.Or(
		min(y, 2)-min(x, 2),
		cmp.Compare(b.exact, a.exact),
		y-x,
		cmp.Compare(b.picked, a.picked),
		cmp.Compare(boolInt(b.whole), boolInt(a.whole)),
		cmp.Compare(b.score, a.score),
	)
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func betterMessage(a, b rankedThread) int {
	return cmp.Or(
		boolInt(b.quality >= .8)-boolInt(a.quality >= .8),
		cmp.Compare(b.picked, a.picked),
		cmp.Compare(b.quality, a.quality),
		cmp.Compare(b.score, a.score),
		strings.Compare(Text(b.match["messageCreatedAt"]), Text(a.match["messageCreatedAt"])),
	)
}

func keepSearchHit(rows []rankedThread, row rankedThread, limit int, compare func(rankedThread, rankedThread) int) []rankedThread {
	i, _ := slices.BinarySearchFunc(rows, row, compare)
	for i < len(rows) && compare(rows[i], row) == 0 {
		i++
	}
	if i >= limit {
		return rows
	}
	rows = slices.Insert(rows, i, row)
	return rows[:min(limit, len(rows))]
}

func searchUse(thread Object, latest time.Time, query string, now int) (float64, int, int) {
	const day = 86400000
	decay := func(at int) float64 { return math.Exp2(-float64(max(0, now-at)) / (14 * day)) }
	opens := Obj(thread["opens"])
	score, _ := opens["score"].(float64)
	boost := min(2.5, 1+decay(int(latest.UnixMilli()))+.5*math.Log2(1+score*decay(integer(opens["openedAt"]))))
	query = strings.TrimSpace(clip(query, 32))
	exact, picked := 0, 0
	for _, v := range Arr(opens["picks"]) {
		p := Obj(v)
		at := integer(p["at"])
		if now-at > 21*day {
			continue
		}
		if p["query"] == query {
			exact = max(exact, at)
		} else if len([]rune(query)) >= 3 && strings.HasPrefix(Text(p["query"]), query) {
			picked = max(picked, at)
		}
	}
	if exact != 0 {
		picked = exact
	}
	return boost, picked, exact
}

func (q paletteQuery) title(thread Object, project, environment string) (float64, bool) {
	type weighted struct {
		field  searchField
		weight float64
	}
	fields := []weighted{}
	add := func(value string, weight float64) {
		if value != "" {
			fields = append(fields, weighted{newSearchField(value), weight})
		}
	}
	title := Text(thread["title"])
	add(title, 1)
	add(Text(thread["branch"]), .6)
	add(project, .25)
	add(environment, .25)
	for _, v := range append(slices.Clone(Arr(thread["pullRequests"])), thread["linkedPullRequest"], thread["branchPullRequest"]) {
		pr := Obj(v)
		if n := integer(pr["number"]); n > 0 {
			add(fmt.Sprintf("#%d", n), 1)
			add(Text(pr["title"]), .5)
		}
	}
	total, whole := 0.0, true
	for _, token := range q.tokens {
		best := 0.0
		for i, field := range fields {
			quality, _ := field.field.token(token, false)
			if quality == .3 && (i != 0 || title == "") {
				continue
			}
			best = max(best, quality*field.weight)
			if best == 1 {
				break
			}
		}
		if best == 0 {
			return 0, false
		}
		whole = whole && token.length >= 3 && best >= 1
		total += best
	}
	quality := total / float64(len(q.tokens))
	folded := paletteFold(title)
	if folded == q.value {
		quality += .5
	} else if len(q.tokens) > 1 && strings.Contains(folded, q.value) {
		quality += .25
	}
	return quality, whole
}

type messageBudget struct{ scans, hits, bytes int }

func (b *messageBudget) available() bool { return b.scans > 0 && b.hits > 0 && b.bytes > 0 }

const attachmentPrompt = attachmentref.BootstrapPrompt

func (q paletteQuery) bestMessage(ctx context.Context, tx *store.Tx, thread Object, b *messageBudget) (rankedThread, time.Time, error) {
	row := rankedThread{id: Text(thread["id"])}
	var latest time.Time
	hits := 0
	var decodeErr error
	err := tx.SearchMessages(ctx, row.id, b.scans, func(raw []byte) bool {
		b.scans--
		b.bytes -= len(raw)
		if b.bytes < 0 {
			return false
		}
		var m struct {
			ID, Role, Text, UpdatedAt, CreatedBy string
			CreatedAt                            *string
			Streaming                            bool
		}
		if decodeErr = json.Unmarshal(raw, &m); decodeErr != nil {
			return false
		}
		user := m.Role == "user" && (m.CreatedBy == "" || m.CreatedBy == "user")
		created := ""
		if m.CreatedAt != nil {
			created = *m.CreatedAt
		}
		if user {
			at := parseTime(cmp.Or(m.UpdatedAt, created))
			if at.After(latest) {
				latest = at
			}
		}
		if m.Streaming || !user && m.Role != "assistant" {
			return b.available()
		}
		text := m.Text
		if len(text) >= 11 && strings.EqualFold(text[:11], "Ultrathink:") {
			text = strings.TrimSpace(text[11:])
		}
		if text == attachmentPrompt {
			return b.available()
		}
		text = searchWebhook.ReplaceAllString(searchLink.ReplaceAllString(m.Text, "$1"), "${1}[withheld]")
		quality, snippet := q.message(text)
		if quality == 0 {
			return b.available()
		}
		b.hits--
		if quality < row.quality {
			return b.available()
		}
		if quality > row.quality {
			hits = 0
		}
		hits++
		if quality == row.quality && (row.match["source"] == "user" && !user ||
			row.match["source"] == m.Role && Text(row.match["messageCreatedAt"]) >= created) {
			return b.available()
		}
		row.quality = quality
		row.match = Object{"threadId": row.id, "projectId": thread["projectId"], "source": m.Role, "quality": quality, "snippet": snippet, "messageCreatedAt": nil}
		if m.CreatedAt != nil {
			row.match["messageCreatedAt"] = created
		}
		if m.ID != "" {
			row.match["messageId"] = m.ID
		}
		return b.available()
	})
	if row.match != nil {
		row.match["hits"] = hits
	}
	return row, latest, errors.Join(err, decodeErr)
}

func (e *Engine) SearchThreads(ctx context.Context, input Object) (Object, error) {
	raw := strings.TrimSpace(Text(input["query"]))
	if clip(raw, 200) != raw || len(utf16.Encode([]rune(raw))) < 2 {
		return nil, errors.New("invalid search query")
	}
	limit := 50
	if input["limit"] != nil {
		limit = integer(input["limit"])
	}
	if limit < 1 || limit > 50 {
		return nil, errors.New("invalid search limit")
	}
	before := parseTime(input["olderSettledBefore"])
	if input["olderSettledBefore"] != nil && before.IsZero() {
		return nil, errors.New("invalid settled cutoff")
	}
	projects := map[string]bool{}
	for _, id := range Arr(input["projectIds"]) {
		projects[Text(id)] = true
	}
	q := newPaletteQuery(raw)
	budget := messageBudget{searchScanLimit, searchHitLimit, searchByteLimit}
	if q.long == 0 || input["titlesOnly"] == true {
		budget.scans = 0
	}
	matches := []Object{}
	result := Object{"matches": matches}
	if !budget.available() && before.IsZero() {
		return result, nil
	}
	now := int(time.Now().UnixMilli())
	var titles, messages []rankedThread
	done := errors.New("search budget exhausted")
	err := e.Store.View(ctx, func(tx *store.Tx) error {
		err := tx.SearchCandidates(ctx, searchScanLimit, func(thread Object, project string) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			at := parseTime(thread["settledAt"])
			older := thread["settledOverride"] == "settled" && !at.IsZero() && at.Before(before) && (input["projectIds"] == nil || projects[Text(thread["projectId"])])
			var latest time.Time
			if budget.available() {
				row, activity, err := q.bestMessage(ctx, tx, thread, &budget)
				if err != nil {
					return err
				}
				latest = activity
				if row.match != nil {
					boost, picked, _ := searchUse(thread, latest, q.value, now)
					row.older = older
					row.picked = picked
					row.score = boost * (1 + math.Log2(1+float64(integer(row.match["hits"]))))
					messages = keepSearchHit(messages, row, limit, betterMessage)
				}
			}
			if before.IsZero() && !budget.available() {
				return done
			}
			if older && len(q.tokens) > 0 {
				quality, whole := q.title(thread, project, Text(input["environmentLabel"]))
				if quality > 0 {
					if latest.IsZero() {
						latest = parseTime(thread["createdAt"])
					}
					boost, picked, exact := searchUse(thread, latest, q.value, now)
					titles = keepSearchHit(titles, rankedThread{id: Text(thread["id"]), quality: quality, whole: whole, score: quality * boost, picked: picked, exact: exact}, olderTitleLimit, betterTitle)
				}
			}
			return nil
		})
		if err != nil && err != done {
			return err
		}
		ids := []string{}
		for _, row := range titles {
			ids = append(ids, row.id)
		}
		for _, row := range messages {
			matches = append(matches, row.match)
			if row.older && len(ids) < len(titles)+olderMessageLimit && !slices.Contains(ids, row.id) {
				ids = append(ids, row.id)
			}
		}
		result["matches"] = matches
		if !before.IsZero() {
			threads := []Object{}
			for _, id := range ids {
				p, err := tx.Get("thread", id)
				if err != nil {
					return err
				}
				threads = append(threads, ShellThread(p))
			}
			result["threads"] = threads
			result["snapshotSequence"] = tx.Sequence()
		}
		return nil
	})
	return result, err
}
