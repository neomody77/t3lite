package host

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	maxSendLogUploadBytes = 2 << 20
	maxSendLogFiles       = 20
)

func (s *Server) httpUploadSendLog(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxSendLogUploadBytes))
	if err != nil {
		s.httpError(w, http.StatusRequestEntityTooLarge, "invalid_request", "send log exceeds 2 MB limit")
		return
	}
	var cleaned bytes.Buffer
	lineCount := 0
	scanner := bufio.NewScanner(bytes.NewReader(body))
	scanner.Buffer(make([]byte, 0, 16*1024), 256*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(line), &obj); err != nil {
			s.httpError(w, http.StatusBadRequest, "invalid_request", "invalid JSONL entry")
			return
		}
		cleaned.WriteString(line)
		cleaned.WriteByte('\n')
		lineCount++
	}
	if err := scanner.Err(); err != nil {
		s.httpError(w, http.StatusBadRequest, "invalid_request", "invalid send log payload")
		return
	}
	if lineCount == 0 {
		s.httpError(w, http.StatusBadRequest, "invalid_request", "send log is empty")
		return
	}

	dir := filepath.Join(s.Config.BaseDir, "userdata", "logs", "client-send-logs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		s.httpError(w, http.StatusInternalServerError, "send_log_save_failed", "could not create log directory")
		return
	}
	now := time.Now().UTC()
	var suffix [4]byte
	_, _ = rand.Read(suffix[:])
	name := fmt.Sprintf("send-log-%s-%s.jsonl", now.Format("20060102-150405"), hex.EncodeToString(suffix[:]))
	target := filepath.Join(dir, name)
	tmp := target + ".tmp"
	if err := os.WriteFile(tmp, cleaned.Bytes(), 0o600); err != nil {
		s.httpError(w, http.StatusInternalServerError, "send_log_save_failed", "could not write send log")
		return
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(tmp)
		s.httpError(w, http.StatusInternalServerError, "send_log_save_failed", "could not commit send log")
		return
	}
	pruneOldSendLogs(dir, maxSendLogFiles)
	jsonResponse(w, http.StatusOK, Object{
		"ok":      true,
		"id":      name,
		"lines":   lineCount,
		"savedAt": now.Format(time.RFC3339),
	})
}

func pruneOldSendLogs(dir string, keep int) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	var names []string
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasPrefix(entry.Name(), "send-log-") && strings.HasSuffix(entry.Name(), ".jsonl") {
			names = append(names, entry.Name())
		}
	}
	if len(names) <= keep {
		return
	}
	sort.Strings(names)
	for _, name := range names[:len(names)-keep] {
		_ = os.Remove(filepath.Join(dir, name))
	}
}
