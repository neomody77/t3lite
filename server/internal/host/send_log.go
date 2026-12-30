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
	maxLiveSendLogBytes   = 20 << 20
)

func (s *Server) saveSendLogPayload(body []byte, live bool) (Object, int, string, string) {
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
			return nil, http.StatusBadRequest, "invalid_request", "invalid JSONL entry"
		}
		cleaned.WriteString(line)
		cleaned.WriteByte('\n')
		lineCount++
	}
	if err := scanner.Err(); err != nil {
		return nil, http.StatusBadRequest, "invalid_request", "invalid send log payload"
	}
	if lineCount == 0 {
		return nil, http.StatusBadRequest, "invalid_request", "send log is empty"
	}

	dir := filepath.Join(s.Config.BaseDir, "userdata", "logs", "client-send-logs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, http.StatusInternalServerError, "send_log_save_failed", "could not create log directory"
	}
	now := time.Now().UTC()
	if live {
		name := fmt.Sprintf("live-%s.jsonl", now.Format("20060102"))
		target := filepath.Join(dir, name)
		if info, statErr := os.Stat(target); statErr == nil && info.Size()+int64(cleaned.Len()) > maxLiveSendLogBytes {
			_ = os.Remove(target)
		}
		f, openErr := os.OpenFile(target, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if openErr != nil {
			return nil, http.StatusInternalServerError, "send_log_save_failed", "could not open live send log"
		}
		_, writeErr := f.Write(cleaned.Bytes())
		closeErr := f.Close()
		if writeErr != nil || closeErr != nil {
			return nil, http.StatusInternalServerError, "send_log_save_failed", "could not append live send log"
		}
		return Object{"ok": true, "id": name, "lines": lineCount, "savedAt": now.Format(time.RFC3339)}, http.StatusOK, "", ""
	}
	var suffix [4]byte
	_, _ = rand.Read(suffix[:])
	name := fmt.Sprintf("send-log-%s-%s.jsonl", now.Format("20060102-150405"), hex.EncodeToString(suffix[:]))
	target := filepath.Join(dir, name)
	tmp := target + ".tmp"
	if err := os.WriteFile(tmp, cleaned.Bytes(), 0o600); err != nil {
		return nil, http.StatusInternalServerError, "send_log_save_failed", "could not write send log"
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(tmp)
		return nil, http.StatusInternalServerError, "send_log_save_failed", "could not commit send log"
	}
	pruneOldSendLogs(dir, maxSendLogFiles)
	return Object{"ok": true, "id": name, "lines": lineCount, "savedAt": now.Format(time.RFC3339)}, http.StatusOK, "", ""
}

func (s *Server) httpUploadSendLog(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxSendLogUploadBytes))
	if err != nil {
		s.httpError(w, http.StatusRequestEntityTooLarge, "invalid_request", "send log exceeds 2 MB limit")
		return
	}
	result, status, code, msg := s.saveSendLogPayload(body, r.URL.Query().Get("mode") == "live")
	if status != http.StatusOK {
		s.httpError(w, status, code, msg)
		return
	}
	jsonResponse(w, http.StatusOK, result)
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
