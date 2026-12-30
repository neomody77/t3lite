package host

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUploadSendLogValidatesSavesAndPrunes(t *testing.T) {
	base := t.TempDir()
	s := &Server{Config: Config{BaseDir: base}}

	// Valid JSONL
	payload := "{\"v\":1,\"at\":1000,\"stage\":\"intent\"}\n\n{\"v\":1,\"at\":1100,\"stage\":\"recv_first\"}\n"
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/diagnostics/send-log", strings.NewReader(payload))
	s.httpUploadSendLog(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		OK    bool   `json:"ok"`
		ID    string `json:"id"`
		Lines int    `json:"lines"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !resp.OK || resp.Lines != 2 || !strings.HasSuffix(resp.ID, ".jsonl") {
		t.Fatalf("unexpected response: %+v", resp)
	}
	saved, err := os.ReadFile(filepath.Join(base, "userdata", "logs", "client-send-logs", resp.ID))
	if err != nil {
		t.Fatalf("read saved file: %v", err)
	}
	if strings.Count(string(saved), "\n") != 2 {
		t.Fatalf("expected 2 lines saved, got %q", string(saved))
	}

	// Reject empty
	recEmpty := httptest.NewRecorder()
	s.httpUploadSendLog(recEmpty, httptest.NewRequest(http.MethodPost, "/api/diagnostics/send-log", bytes.NewReader(nil)))
	if recEmpty.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty, got %d", recEmpty.Code)
	}

	// Reject invalid JSONL
	recBad := httptest.NewRecorder()
	s.httpUploadSendLog(recBad, httptest.NewRequest(http.MethodPost, "/api/diagnostics/send-log", strings.NewReader("not-json\n")))
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid json, got %d", recBad.Code)
	}

	// Live append mode writes to live-YYYYMMDD.jsonl
	recLive1 := httptest.NewRecorder()
	s.httpUploadSendLog(recLive1, httptest.NewRequest(http.MethodPost, "/api/diagnostics/send-log?mode=live", strings.NewReader("{\"v\":1,\"at\":2000,\"stage\":\"intent\"}\n")))
	recLive2 := httptest.NewRecorder()
	s.httpUploadSendLog(recLive2, httptest.NewRequest(http.MethodPost, "/api/diagnostics/send-log?mode=live", strings.NewReader("{\"v\":1,\"at\":2100,\"stage\":\"recv_first\"}\n")))
	if recLive1.Code != http.StatusOK || recLive2.Code != http.StatusOK {
		t.Fatalf("expected 200 for live appends, got %d and %d", recLive1.Code, recLive2.Code)
	}
	var liveResp struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(recLive2.Body.Bytes(), &liveResp); err != nil {
		t.Fatalf("decode live response: %v", err)
	}
	if !strings.HasPrefix(liveResp.ID, "live-") || !strings.HasSuffix(liveResp.ID, ".jsonl") {
		t.Fatalf("unexpected live filename: %q", liveResp.ID)
	}
	liveBytes, err := os.ReadFile(filepath.Join(base, "userdata", "logs", "client-send-logs", liveResp.ID))
	if err != nil {
		t.Fatalf("read live file: %v", err)
	}
	if strings.Count(string(liveBytes), "\n") != 2 {
		t.Fatalf("expected 2 appended live lines, got %q", string(liveBytes))
	}
}
