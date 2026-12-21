package orchestration

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"unicode/utf16"

	"t3lite.local/server/internal/store"
)

const searchDate = "2025-01-01T00:00:00.000Z"

func searchFixture(t *testing.T) (*Engine, context.Context) {
	t.Helper()
	return fixtureEngine(t, func(context.Context, RunRequest, func(RunEvent) error) error { return nil })
}

func seedSearch(t *testing.T, e *Engine, edit func(Object) []Object) {
	t.Helper()
	_, err := e.Store.Update(t.Context(), ID(), Object{}, func(tx *store.Tx) (any, error) {
		p, err := tx.Get("thread", "thread")
		if err != nil {
			return nil, err
		}
		for _, row := range edit(p) {
			if err := tx.Put("thread", Text(Obj(row["thread"])["id"]), row); err != nil {
				return nil, err
			}
		}
		return nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func searchItem(kind, id, text string) Object {
	item := Object{"type": kind, "id": "item-" + id, "messageId": id, "text": text, "runId": "run"}
	if kind == "proposed_plan" {
		item["markdown"] = text
		delete(item, "text")
	}
	return Object{"sourceItemId": "source-" + id, "item": item}
}

func TestSearchFindAnchor(t *testing.T) {
	e, ctx := searchFixture(t)
	seedSearch(t, e, func(p Object) []Object {
		p["visibleTurnItems"] = []any{searchItem("user_message", "u", "Echo echo"), searchItem("assistant_message", "gap", "nothing"), searchItem("assistant_message", "a", "echo"), searchItem("proposed_plan", "plan", "future"), searchItem("command", "cmd", "echo")}
		return []Object{p}
	})
	for _, tc := range []struct {
		id                       string
		occ, offset, index, want int
		entry                    string
		occurrence               int
	}{
		{"u", 0, -1, -1, 2, "a", 0},
		{"a", 0, 1, -1, 0, "u", 0},
		{"u", 1, 1, -1, 2, "a", 0},
		{"a", 0, -1, -1, 1, "u", 1},
		{"gap", 0, 0, -1, 2, "a", 0},
		{"u", 99, 0, -1, 2, "a", 0},
		{"a", 99, 0, -1, 0, "u", 0},
		{"missing", 0, -5, -1, 1, "u", 1},
		{"u", 0, -1, 99, 2, "a", 0},
		{"a", 0, 1, 0, 0, "u", 0},
	} {
		input := Object{"threadId": "thread", "query": "echo", "start": Object{"entryId": tc.id, "occurrence": tc.occ}, "offset": tc.offset}
		if tc.index >= 0 {
			input["index"] = tc.index
		}
		got, err := e.Find(ctx, input)
		m := Obj(got["match"])
		if err != nil || got["totalMatches"] != 3 || got["activeIndex"] != tc.want || m["entryId"] != tc.entry || m["occurrence"] != tc.occurrence || m["runId"] != "run" {
			t.Fatalf("%+v: %v %v", tc, got, err)
		}
	}
	got, err := e.Find(ctx, Object{"threadId": "thread", "query": "future"})
	if err != nil || Obj(got["match"])["entryId"] != "item-plan" {
		t.Fatal(got, err)
	}
	got, err = e.Find(ctx, Object{"threadId": "thread", "query": "absent", "index": 42})
	if err != nil || got["match"] != nil || got["activeIndex"] != 0 {
		t.Fatal(got, err)
	}
}

func searchProjection(base Object, id, title, body string) Object {
	thread := Obj(base["thread"])
	row := Object{}
	for k, v := range thread {
		row[k] = v
	}
	row["id"] = id
	row["title"] = title
	row["settledOverride"] = "settled"
	row["settledAt"] = searchDate
	return Object{"thread": row, "messages": []any{searchMessage(id, "user", body)}}
}

func searchMessage(id, role, text string) Object {
	return Object{"id": id, "role": role, "text": text, "createdBy": "user", "createdAt": searchDate, "updatedAt": searchDate}
}

func TestSearchThreadsBudgets(t *testing.T) {
	e, ctx := searchFixture(t)
	seedSearch(t, e, func(p Object) []Object {
		rows := []Object{searchProjection(p, "title", "needle", "none"), searchProjection(p, "body", "other", strings.Repeat("前", 300)+" **needle** "+strings.Repeat("𐐀", 300))}
		for i, lineage := range []Object{{"sideChat": true},
			{"relationshipToParent": "subagent"}} {
			r := searchProjection(p, fmt.Sprint(i), "needle", "needle")
			Obj(r["thread"])["lineage"] = lineage
			rows = append(rows, r)
		}
		return rows
	})
	input := Object{"query": "needle", "limit": 1, "olderSettledBefore": "2025-01-02T00:00:00.000Z"}
	got, err := e.SearchThreads(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	matches := got["matches"].([]Object)
	threads := got["threads"].([]Object)
	if len(matches) != 1 || matches[0]["threadId"] != "body" || len(threads) != 2 || threads[0]["id"] != "title" || threads[1]["id"] != "body" {
		t.Fatalf("matches %v, shells %d", matches, len(threads))
	}
	snippet := Text(matches[0]["snippet"])
	if !strings.HasPrefix(snippet, "…needle ") || !strings.HasSuffix(snippet, "…") || len(utf16.Encode([]rune(snippet))) > 240 || strings.Contains(snippet, "�") {
		t.Fatal(snippet)
	}
	input["titlesOnly"] = true
	got, err = e.SearchThreads(ctx, input)
	if err != nil || len(got["matches"].([]Object)) != 0 || len(got["threads"].([]Object)) != 1 {
		t.Fatal(got, err)
	}
	input["titlesOnly"] = false
	input["olderSettledBefore"] = searchDate
	got, err = e.SearchThreads(ctx, input)
	if err != nil || len(got["threads"].([]Object)) != 0 || len(got["matches"].([]Object)) != 1 {
		t.Fatal(got, err)
	}
	delete(input, "olderSettledBefore")
	got, err = e.SearchThreads(ctx, input)
	if err != nil || got["threads"] != nil || got["snapshotSequence"] != nil {
		t.Fatal(got, err)
	}
}

func TestSearchThreadsRank(t *testing.T) {
	e, ctx := searchFixture(t)
	seedSearch(t, e, func(p Object) []Object {
		r := searchProjection(p, "best", "other", "red fox")
		r["messages"] = append(Arr(r["messages"]), searchMessage("assistant", "assistant", "red fox"), searchMessage("prefix", "user", "red foxes"))
		return []Object{r, searchProjection(p, "near", "other", "fox and red"), searchProjection(p, "link", "other", "[other](red) fox")}
	})
	got, err := e.SearchThreads(ctx, Object{"query": "red fox"})
	if err != nil {
		t.Fatal(err)
	}
	m := got["matches"].([]Object)
	if len(m) != 2 || m[0]["messageId"] != "best" || m[0]["quality"] != 1.25 || m[0]["hits"] != 2 || m[1]["quality"] != 1.1 {
		t.Fatal(m)
	}
}

func TestSearchCodec(t *testing.T) {
	e, ctx := searchFixture(t)
	seedSearch(t, e, func(p Object) []Object {
		r := searchProjection(p, "thread", "needle", "needle")
		r["visibleTurnItems"] = []any{searchItem("assistant_message", "msg", "needle")}
		return []Object{r}
	})
	list, err := e.SearchThreads(ctx, Object{"query": "needle", "olderSettledBefore": "2026-01-01T00:00:00.000Z"})
	if err != nil {
		t.Fatal(err)
	}
	find, err := e.Find(ctx, Object{"threadId": "thread", "query": "needle"})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal([]Object{list, find})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("node", "--input-type=module", "-e", `
import * as C from '../../packages/contracts/src/index.ts';
import * as S from 'effect/Schema';
import {readFileSync} from 'node:fs';
import assert from 'node:assert/strict';
const values = JSON.parse(readFileSync(0,'utf8'));
const [list,find] = [C.OrchestrationV2SearchThreadsResult,C.OrchestrationV2SearchThreadResult].map((schema,i)=>{
  const codec = S.toCodecJson(schema);
  const roundtrip = value => S.encodeSync(codec)(S.decodeUnknownSync(codec)(value));
  const encoded = roundtrip(values[i]);
  assert.deepEqual(roundtrip(encoded), encoded);
  return encoded;
});
assert.deepEqual(list.matches, values[0].matches);
assert.equal(list.threads[0].id, 'thread');
assert.deepEqual(find, values[1]);
`)
	cmd.Dir = "../../../clients/web"
	cmd.Stdin = strings.NewReader(string(data))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v %.1500s", err, out)
	}
}

func TestSearchNavigationWindow(t *testing.T) {
	e, ctx := searchFixture(t)
	seedSearch(t, e, func(p Object) []Object {
		rows := []any{searchItem("user_message", "first", strings.Repeat("ab", 100000))}
		for i := 1; i < 20; i++ {
			rows = append(rows, searchItem("assistant_message", fmt.Sprint(i), "ab"))
		}
		p["visibleTurnItems"] = rows
		return []Object{p}
	})
	got, err := e.Find(ctx, Object{"threadId": "thread", "query": "ab", "index": 99999})
	if err != nil {
		t.Fatal(err)
	}
	nav := got["navigation"].([]findEntry)
	if got["totalMatches"] != 100019 || len(nav) != 17 || nav[0].EntryID != "12" || nav[8].Count != 100000 || nav[9].Start != 100000 || nav[16].EntryID != "8" {
		t.Fatal(got)
	}
}

func TestSearchOlderCapsAndScope(t *testing.T) {
	e, ctx := searchFixture(t)
	seedSearch(t, e, func(p Object) []Object {
		rows := []Object{searchProjection(p, "both", "needle", "needle")}
		for i := 0; i < 18; i++ {
			rows = append(rows, searchProjection(p, fmt.Sprintf("title-%d", i), "needlework", ""))
		}
		for i := 0; i < 7; i++ {
			rows = append(rows, searchProjection(p, fmt.Sprintf("body-%d", i), "other", "needle"))
		}
		for _, kind := range []string{"deletedAt", "archivedAt", "lineage"} {
			row := searchProjection(p, kind, "needle", "needle")
			Obj(row["thread"])[kind] = searchDate
			if kind == "lineage" {
				Obj(row["thread"])[kind] = Object{"sideChat": true}
			}
			rows = append(rows, row)
		}
		return rows
	})
	input := Object{"query": "needle", "olderSettledBefore": "2026-01-01T00:00:00.000Z", "projectIds": []any{"project"}}
	got, err := e.SearchThreads(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	threads := got["threads"].([]Object)
	if len(threads) != 20 || threads[0]["id"] != "both" || len(got["matches"].([]Object)) != 8 {
		t.Fatalf("shells=%d matches=%v", len(threads), got["matches"])
	}
	for _, row := range threads[15:] {
		if !strings.HasPrefix(Text(row["id"]), "body-") {
			t.Fatal(row["id"])
		}
	}
	input["projectIds"] = []any{}
	got, err = e.SearchThreads(ctx, input)
	if err != nil || len(got["threads"].([]Object)) != 0 || len(got["matches"].([]Object)) != 8 {
		t.Fatal(got, err)
	}
}

func TestSearchMessageEligibility(t *testing.T) {
	e, ctx := searchFixture(t)
	seedSearch(t, e, func(p Object) []Object {
		r := searchProjection(p, "thread", "other", "Café 搜索 /api/hooks/example/private_token")
		generated := searchMessage("generated", "user", "cafe")
		generated["createdBy"] = "system"
		streaming := searchMessage("streaming", "assistant", "cafe")
		streaming["streaming"] = true
		r["messages"] = append(Arr(r["messages"]), generated, streaming, searchMessage("placeholder", "user", "Ultrathink: "+attachmentPrompt))
		return []Object{r}
	})
	for _, query := range []string{"cafe", "搜索", "ca", "attached files", "private_token"} {
		got, err := e.SearchThreads(ctx, Object{"query": query})
		if err != nil {
			t.Fatal(err)
		}
		rows := got["matches"].([]Object)
		if query == "cafe" || query == "搜索" {
			if len(rows) != 1 || rows[0]["hits"] != 1 || !strings.Contains(Text(rows[0]["snippet"]), "[withheld]") {
				t.Fatal(query, rows)
			}
		} else if len(rows) > 0 {
			t.Fatal(query, rows)
		}
	}
}

func TestSearchMessageBudgetNewestFirst(t *testing.T) {
	e, ctx := searchFixture(t)
	seedSearch(t, e, func(p Object) []Object {
		r := searchProjection(p, "thread", "other", "needle")
		r["messages"] = append(Arr(r["messages"]), searchMessage("middle", "assistant", "needle"), searchMessage("latest", "assistant", "needle"))
		return []Object{r}
	})
	err := e.Store.View(ctx, func(tx *store.Tx) error {
		for _, budget := range []messageBudget{{scans: 1, hits: 3, bytes: 1024}, {scans: 3, hits: 1, bytes: 1024}} {
			row, _, err := newPaletteQuery("needle").bestMessage(ctx, tx, Object{"id": "thread"}, &budget)
			if err != nil {
				return err
			}
			if row.match["messageId"] != "latest" || row.match["hits"] != 1 {
				return fmt.Errorf("unexpected newest hit %v", row.match)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
