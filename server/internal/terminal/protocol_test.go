package terminal

import "testing"

func TestHistoryDoesNotReplayClippedControlSequenceAsText(t *testing.T) {
	s := &session{}
	s.appendHistory("\x1b]long-title", 5)
	s.appendHistory("still-title", 5)
	if s.history != "" {
		t.Fatalf("unfinished OSC replayed as text: %q", s.history)
	}
	s.appendHistory("\aok", 5)
	if s.history != "ok" {
		t.Fatalf("OSC completion lost output: %q", s.history)
	}
}

func TestPTYDecodesSplitUTF8AndInvalidByteWithoutLosingChinese(t *testing.T) {
	text, pending := decodeChunk([]byte{0xff, 0xe4, 0xb8}, false)
	if text != "�" || len(pending) != 2 {
		t.Fatalf("first chunk: %q, %v", text, pending)
	}
	text, pending = decodeChunk(append(pending, []byte{0xad, 0xe6, 0x96, 0x87}...), false)
	if text != "中文" || len(pending) != 0 {
		t.Fatalf("second chunk: %q, %v", text, pending)
	}
}
