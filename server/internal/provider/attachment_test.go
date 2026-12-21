package provider

import (
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func attachmentInputText(t *testing.T, driver string, input any) string {
	t.Helper()
	if driver == "claudeAgent" {
		text, ok := input.(string)
		if !ok {
			t.Fatalf("expected text, got %T", input)
		}
		return text
	}
	blocks, _ := input.([]any)
	if len(blocks) != 1 || obj(blocks[0])["type"] != "text" {
		t.Fatalf("expected a single text block, got %v", input)
	}
	return str(obj(blocks[0])["text"])
}

func attachmentBuilders(m *Manager) map[string]func(Request) (any, error) {
	return map[string]func(Request) (any, error){
		"codex":       func(r Request) (any, error) { return m.codexInput(r) },
		"claudeAgent": m.claudeInput,
		"acp":         func(r Request) (any, error) { return m.acpPromptBlocks(r) },
	}
}

// Measure only the adapter input and its JSON encoding, not upload or model execution.
func BenchmarkAttachmentInput(b *testing.B) {
	dir := b.TempDir()
	m, err := New(Config{BaseDir: dir})
	if err != nil {
		b.Fatal(err)
	}
	defer m.Close()
	for _, media := range []struct{ name, mime string }{{"shot.png", "image/png"}, {"clip.webm", "video/webm"}} {
		b.Run(media.name, func(b *testing.B) {
			benchmarkAttachmentFile(b, m, filepath.Join(dir, media.name), media.mime)
		})
	}
}

func benchmarkAttachmentFile(b *testing.B, m *Manager, path, mime string) {
	if err := os.WriteFile(path, nil, 0600); err != nil {
		b.Fatal(err)
	}
	req := Request{Prompt: "Check the notes", Attachments: []any{map[string]any{
		"path": path, "mimeType": mime, "name": filepath.Base(path),
	}}}
	for _, size := range []struct {
		name string
		n    int64
	}{{"1KiB", 1024}, {"50MiB", 50 << 20}} {
		if err := os.Truncate(path, size.n); err != nil {
			b.Fatal(err)
		}
		for driver, build := range attachmentBuilders(m) {
			b.Run(driver+"/"+size.name, func(b *testing.B) {
				b.ReportAllocs()
				var encoded []byte
				for b.Loop() {
					input, err := build(req)
					if err != nil {
						b.Fatal(err)
					}
					encoded, err = json.Marshal(input)
					if err != nil {
						b.Fatal(err)
					}
				}
				b.ReportMetric(float64(len(encoded)), "input-bytes/op")
			})
		}
	}
}

func TestAttachmentInputs(t *testing.T) {
	dir := t.TempDir()
	m, err := New(Config{BaseDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	files := []string{"图 片#%?\n\".png", "video.mp4", "large.pdf", "other.bin"}
	media := []string{"image/png", "video/mp4", "application/pdf", "application/octet-stream"}
	const size = 20 << 20
	var attachments []any
	for i, file := range files {
		path := filepath.Join(dir, file)
		if err := os.WriteFile(path, []byte("private contents"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(path, size); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0000); err != nil {
			t.Fatal(err)
		}
		attachments = append(attachments, map[string]any{[]string{"path", "filePath", "localPath", "path"}[i]: file, "mimeType": media[i], "name": file, "sizeBytes": 1, "data": "PRIVATE", "source": map[string]any{"data": "PRIVATE"}, "imageUrl": "data:PRIVATE"})
	}
	link := filepath.Join(dir, "symlink")
	if err := os.Symlink(files[0], link); err != nil {
		t.Fatal(err)
	}
	for driver, build := range attachmentBuilders(m) {
		t.Run(driver, func(t *testing.T) {
			for _, req := range []Request{{Prompt: "  plain\n"}, {Attachments: attachments[:1]}, {Prompt: "read", Context: map[string]any{"note": "keep"}, Attachments: attachments}} {
				input, err := build(req)
				if err != nil {
					t.Fatal(err)
				}
				text := attachmentInputText(t, driver, input)
				if len(req.Attachments) == 0 {
					if text != req.Prompt {
						t.Fatalf("prompt changed: %q", text)
					}
					continue
				}
				if !strings.HasPrefix(text, req.Prompt) || (req.Context != nil && !strings.Contains(text, "keep")) || strings.Contains(text, "PRIVATE") || strings.Contains(text, "private contents") || strings.Count(text, "file:///") != len(req.Attachments) {
					t.Fatalf("unexpected text %q", text)
				}
				lines := strings.Split(text, "\n")
				for i, line := range lines[len(lines)-len(req.Attachments):] {
					var ref struct {
						URI, MimeType, Name string
						SizeBytes           int64
					}
					if err := json.Unmarshal([]byte(line), &ref); err != nil {
						t.Fatal(err)
					}
					u, err := url.Parse(ref.URI)
					if err != nil || u.Scheme != "file" || u.Host != "" || u.RawQuery != "" || u.Fragment != "" || u.Path != filepath.Join(dir, files[i]) || ref.MimeType != media[i] || ref.SizeBytes != size || (i == 0 && ref.Name != "") || (i > 0 && ref.Name != files[i]) {
						t.Fatalf("bad reference %q", line)
					}
				}
			}
			for _, a := range []map[string]any{
				{"type": "image", "imageUrl": "data:image/png;base64,PRIVATE", "name": "PRIVATE"},
				{"type": "document", "source": map[string]any{"type": "base64", "data": "PRIVATE"}},
				{"type": "image", "data": "PRIVATE"}, {"type": "resource", "uri": "https://PRIVATE"},
				{"path": "https://PRIVATE"}, {"path": "missing-PRIVATE"}, {"path": dir}, {"path": link}, {"path": os.DevNull},
			} {
				if _, err := build(Request{Attachments: []any{attachments[0], a}}); err == nil || strings.Contains(err.Error(), "PRIVATE") {
					t.Fatalf("invalid attachment error: %v", err)
				}
			}
		})
	}
}

func TestForkAttachmentInput(t *testing.T) {
	for _, suffix := range []string{"ok", "unsupported"} {
		t.Run(suffix, func(t *testing.T) {
			m, req, capture := fixture(t, "codex", "codex-fork-"+suffix)
			req.Prompt = "portable history"
			req.Fork = &ForkSource{SessionID: "parent", TurnID: "boundary", NativePrompt: "native only"}
			req.Attachments = []any{map[string]any{"path": "mock-cli", "mimeType": "application/octet-stream"}}
			if err := m.Run(t.Context(), req, nil); err != nil {
				t.Fatal(err)
			}
			starts := 0
			for _, msg := range readCapture(t, capture) {
				if msg["method"] != "turn/start" {
					continue
				}
				starts++
				text := attachmentInputText(t, "codex", obj(msg["params"])["input"])
				want := req.Prompt
				if suffix == "ok" {
					want = req.Fork.NativePrompt
				}
				if !strings.HasPrefix(text, want+"\n\n") || strings.Count(text, "file:///") != 1 {
					t.Fatal(text)
				}
			}
			if starts != 1 {
				t.Fatalf("got %d turns", starts)
			}
		})
	}
}
