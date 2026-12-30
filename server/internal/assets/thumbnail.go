package assets

import (
	"bytes"
	"context"
	"image/jpeg"
	"io"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"time"
)

const maxThumbnailBytes = 128 << 10

var thumbnailSlots = make(chan struct{}, 2)

type thumbnailKey struct {
	device, inode  uint64
	size, modified int64
}

func thumbnailRevision(info os.FileInfo) thumbnailKey {
	d, i := identity(info)
	return thumbnailKey{d, i, info.Size(), info.ModTime().UnixNano()}
}

type thumbnailCache struct {
	mu      sync.Mutex
	entries [64]struct {
		key  thumbnailKey
		data []byte
	}
	next int
}

func (c *thumbnailCache) lookup(key thumbnailKey) []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range c.entries {
		if c.entries[i].key == key {
			return c.entries[i].data
		}
	}
	return nil
}

func (c *thumbnailCache) serve(w http.ResponseWriter, r *http.Request, f *os.File, info os.FileInfo) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	key := thumbnailRevision(info)
	data := c.lookup(key)
	if data == nil {
		ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
		defer cancel()
		select {
		case thumbnailSlots <- struct{}{}:
			data = c.generate(ctx, f, key)
			<-thumbnailSlots
		case <-ctx.Done():
		}
		if data == nil {
			http.NotFound(w, r)
			return
		}
	}
	w.Header().Set("Content-Type", "image/jpeg")
	http.ServeContent(w, r, "thumbnail.jpg", time.Time{}, bytes.NewReader(data))
}

func ffmpegPath() string {
	if path, err := exec.LookPath("ffmpeg"); err == nil {
		return path
	}
	if runtime.GOOS == "darwin" {
		for _, path := range []string{"/opt/homebrew/bin/ffmpeg", "/usr/local/bin/ffmpeg"} {
			if _, err := exec.LookPath(path); err == nil {
				return path
			}
		}
	}
	return ""
}

type thumbnailOutput []byte

func (out *thumbnailOutput) Write(p []byte) (int, error) {
	if len(p) > maxThumbnailBytes-len(*out) {
		return 0, io.ErrShortWrite
	}
	*out = append(*out, p...)
	return len(p), nil
}

func (c *thumbnailCache) generate(ctx context.Context, f *os.File, key thumbnailKey) []byte {
	if data := c.lookup(key); data != nil {
		return data
	}
	// fd: keeps stdin seekable for MP4. Exclude playlists, image sequences and
	// other demuxers that can open secondary inputs, and deny file/network URLs.
	cmd := exec.CommandContext(ctx, ffmpegPath(), "-nostdin", "-v", "error",
		"-protocol_whitelist", "fd", "-format_whitelist", "jpeg_pipe,png_pipe,webp_pipe,bmp_pipe,tiff_pipe,gif,apng,mov,mp4,m4a,3gp,3g2,mj2,matroska,webm,avi,mpeg,mpegts,flv,mp3,flac,ogg,wav,asf",
		"-threads", "1", "-max_pixels", "50000000", "-i", "fd:",
		"-map", "0:v:0", "-map_metadata", "-1", "-frames:v", "1", "-filter_threads", "1",
		"-vf", "scale=min(320\\,iw):min(320\\,ih):force_original_aspect_ratio=decrease,setsar=1",
		"-threads", "1", "-c:v", "mjpeg", "-q:v", "5", "-f", "image2pipe", "pipe:1")
	var out thumbnailOutput
	cmd.Stdin, cmd.Stdout = f, &out
	if cmd.Run() != nil {
		return nil
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(out))
	if err != nil || cfg.Width > 320 || cfg.Height > 320 {
		return nil
	}
	if info, err := f.Stat(); err != nil || thumbnailRevision(info) != key {
		return nil
	}
	data := bytes.Clone(out)
	if key.inode != 0 {
		c.mu.Lock()
		c.entries[c.next].key, c.entries[c.next].data = key, data
		c.next = (c.next + 1) % len(c.entries)
		c.mu.Unlock()
	}
	return data
}
