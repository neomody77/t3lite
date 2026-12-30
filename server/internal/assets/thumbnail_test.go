package assets

import (
	"bytes"
	"errors"
	"image/jpeg"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func signedThumbnailFixture(t *testing.T, s *Service, name string) string {
	t.Helper()
	result, err := s.CreateURL(t.Context(), Object{"_tag": "workspace-file", "threadId": "thread-test", "path": name})
	if err != nil {
		t.Fatal(err)
	}
	return text(result["relativeUrl"])
}

func TestThumbnailFailureAndScope(t *testing.T) {
	s, mux, root := fixture(t)
	const body = "#EXTM3U\n#EXT-X-TARGETDURATION:1\n#EXTINF:1,\nother.ts\n#EXT-X-ENDLIST\n"
	if err := os.WriteFile(filepath.Join(root, "broken.jpg"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	u := signedThumbnailFixture(t, s, "broken.jpg")
	if w := request(mux, "GET", u, ""); w.Code != 200 || w.Body.String() != body {
		t.Fatal("original changed")
	}
	for _, path := range []string{u + "/thumbnail", u + "/thumbnail/other", u + "/other", u + "/thumbnail/", strings.Replace(u, "/assets/", "/assets/x", 1) + "/thumbnail", strings.Replace(u, "broken.jpg", "other.jpg", 1) + "/thumbnail"} {
		if w := request(mux, "GET", path, ""); w.Code != 404 || strings.Contains(w.Body.String(), body) {
			t.Fatalf("unexpected response %d", w.Code)
		}
	}
	w := httptest.NewRecorder()
	var scope string
	s.ServeDirect(w, httptest.NewRequest("GET", u+"/thumbnail", nil), func(got string) error {
		scope = got
		return errors.New("denied")
	})
	if scope != "filesystem:read" || w.Code != 403 {
		t.Fatalf("scope %q, status %d", scope, w.Code)
	}
}

func TestThumbnailMedia(t *testing.T) {
	ffmpeg := ffmpegPath()
	if ffmpeg == "" {
		t.Skip("requires ffmpeg")
	}
	s, mux, root := fixture(t)
	makeMedia := func(name string, args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), ffmpeg, append(args, filepath.Join(root, name))...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v: %s", name, err, out)
		}
	}
	makeMedia("cover art.png", "-f", "lavfi", "-i", "color=red:s=640x360", "-frames:v", "1")
	makeMedia("video.mp4", "-f", "lavfi", "-i", "color=blue:s=640x360", "-frames:v", "2", "-c:v", "mpeg4")
	makeMedia("audio.m4a", "-f", "lavfi", "-i", "anullsrc", "-i", filepath.Join(root, "cover art.png"), "-t", "0.1", "-map", "0:a", "-map", "1:v", "-c:v", "copy", "-disposition:v", "attached_pic")
	for _, name := range []string{"cover art.png", "video.mp4", "audio.m4a"} {
		t.Run(name, func(t *testing.T) {
			u := signedThumbnailFixture(t, s, name) + "/thumbnail?test=1"
			w := request(mux, "GET", u, "")
			img, err := jpeg.Decode(bytes.NewReader(w.Body.Bytes()))
			if w.Code != 200 || w.Header().Get("Content-Type") != "image/jpeg" || w.Body.Len() > maxThumbnailBytes || err != nil || img.Bounds().Dx() != 320 || img.Bounds().Dy() != 180 {
				t.Fatalf("status %d, bytes %d, decode %v", w.Code, w.Body.Len(), err)
			}
			denied := httptest.NewRecorder()
			s.ServeDirect(denied, httptest.NewRequest("GET", u, nil), func(string) error { return errors.New("revoked") })
			if denied.Code != 403 {
				t.Fatal("cached thumbnail bypassed permission")
			}
			path := filepath.Join(root, name)
			original, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("invalid media"), 0600); err != nil {
				t.Fatal(err)
			}
			if got := request(mux, "GET", u, ""); got.Code != 404 {
				t.Fatal("cached thumbnail survived in-place edit")
			}
			if err := os.Rename(path, path+".old"); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, original, 0600); err != nil {
				t.Fatal(err)
			}
			if got := request(mux, "GET", u, ""); got.Code != 404 {
				t.Fatal("cached thumbnail survived file replacement")
			}
		})
	}
}
