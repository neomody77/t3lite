package store

import (
	"path/filepath"
	"testing"
)

func TestThreadBoardMessages(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	ctx := t.Context()
	m1, err := st.AppendBoardMessage(ctx, BoardMessage{
		ThreadID: "t1",
		Sender:   "coordinator",
		Mentions: []string{"coder"},
		Text:     "Start task T1",
		Group:    "core",
	})
	if err != nil {
		t.Fatal(err)
	}
	if m1.Seq != 1 {
		t.Fatalf("expected seq=1, got %d", m1.Seq)
	}

	m2, err := st.AppendBoardMessage(ctx, BoardMessage{
		ThreadID: "t1",
		Sender:   "coder",
		Mentions: []string{"reviewer"},
		Text:     "Ready for review",
	})
	if err != nil {
		t.Fatal(err)
	}
	if m2.Seq != 2 {
		t.Fatalf("expected seq=2, got %d", m2.Seq)
	}

	// Different thread must be isolated.
	if _, err := st.AppendBoardMessage(ctx, BoardMessage{
		ThreadID: "t2",
		Sender:   "other",
		Text:     "Unrelated",
	}); err != nil {
		t.Fatal(err)
	}

	all, err := st.ListBoardMessages(ctx, "t1", 0, 10)
	if err != nil || len(all) != 2 || all[0].Sender != "coordinator" || all[1].Sender != "coder" {
		t.Fatalf("unexpected board list: err=%v msgs=%#v", err, all)
	}
	after, err := st.ListBoardMessages(ctx, "t1", 1, 10)
	if err != nil || len(after) != 1 || after[0].Seq != 2 {
		t.Fatalf("unexpected afterSeq=1 list: err=%v msgs=%#v", err, after)
	}
}
