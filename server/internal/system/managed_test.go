package system

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func managedFixture(t *testing.T, format, unsafe string, wrongHash bool) *Service {
	t.Helper()
	content := []byte("fixture-owned-executable\n")
	var data bytes.Buffer
	name := "bin/fixture"
	if unsafe == "traversal" {
		name = "../escape"
	}
	switch format {
	case "raw":
		data.Write(content)
	case "zip":
		w := zip.NewWriter(&data)
		f, e := w.Create(name)
		if e != nil {
			t.Fatal(e)
		}
		_, _ = f.Write(content)
		if e = w.Close(); e != nil {
			t.Fatal(e)
		}
	default:
		var archive bytes.Buffer
		w := tar.NewWriter(&archive)
		header := &tar.Header{Name: name, Mode: 0700, Size: int64(len(content)), Typeflag: tar.TypeReg}
		if unsafe == "symlink" {
			header.Typeflag = tar.TypeSymlink
			header.Linkname = "../../outside"
			header.Size = 0
		}
		if e := w.WriteHeader(header); e != nil {
			t.Fatal(e)
		}
		if header.Typeflag == tar.TypeReg {
			_, _ = w.Write(content)
		}
		if e := w.Close(); e != nil {
			t.Fatal(e)
		}
		if format == "tar.gz" {
			z := gzip.NewWriter(&data)
			_, _ = z.Write(archive.Bytes())
			if e := z.Close(); e != nil {
				t.Fatal(e)
			}
		} else {
			data.Write(archive.Bytes())
		}
	}
	digest := sha256.Sum256(data.Bytes())
	hash := hex.EncodeToString(digest[:])
	if wrongHash {
		hash = strings.Repeat("0", 64)
	}
	target := map[string]string{"amd64": "x86_64", "arm64": "aarch64"}[runtime.GOARCH]
	var api *httptest.Server
	api = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/registry":
			index := Object{"version": "1.0.0", "agents": []Object{{"id": "fixture-agent", "name": "Fixture", "version": "1.0.0", "description": "Fixture", "distribution": Object{"binary": Object{runtime.GOOS + "-" + target: Object{"archive": api.URL + "/agent." + format, "cmd": "bin/fixture", "sha256": hash}}}}}}
			_ = json.NewEncoder(w).Encode(index)
		default:
			_, _ = w.Write(data.Bytes())
		}
	}))
	t.Cleanup(api.Close)
	s := testService(t)
	s.config.RegistryURL = api.URL + "/registry"
	return s
}
func TestManagedAgentArchivesChecksumOwnershipAndRemoval(t *testing.T) {
	for _, format := range []string{"raw", "tar", "tar.gz", "zip"} {
		t.Run(format, func(t *testing.T) {
			s := managedFixture(t, format, "", false)
			result := dispatch(t, s, "server.prepareAcpRegistryAgent", Object{"agentId": "fixture-agent"}).(Object)
			if result["prepared"] != true {
				t.Fatal("fixture binary not prepared")
			}
			receipt, e := s.PreparedAgent("fixture-agent")
			if e != nil {
				t.Fatal(e)
			}
			executable := text(receipt["executablePath"])
			if !withinBase(filepath.Join(s.config.BaseDir, "tools", "go-acp-registry"), executable) {
				t.Fatal("managed binary escaped its owned root")
			}
			b, e := os.ReadFile(executable)
			if e != nil || string(b) != "fixture-owned-executable\n" {
				t.Fatal("declared executable not extracted")
			}
			dispatch(t, s, "server.prepareAcpRegistryAgent", Object{"agentId": "fixture-agent"})
			again, e := s.PreparedAgent("fixture-agent")
			if e != nil || again["installRoot"] != receipt["installRoot"] {
				t.Fatal("already-prepared binary was reinstalled")
			}
			removed := dispatch(t, s, "server.uninstallAcpRegistryManagedBinary", Object{"agentId": "fixture-agent"}).(Object)
			if removed["removed"] != true {
				t.Fatal("owned binary not removed")
			}
			if _, e := os.Stat(executable); !os.IsNotExist(e) {
				t.Fatal("owned executable remains after removal")
			}
			removed = dispatch(t, s, "server.uninstallAcpRegistryManagedBinary", Object{"agentId": "fixture-agent"}).(Object)
			if removed["removed"] != false {
				t.Fatal("missing install reported as removed")
			}
		})
	}
	for _, test := range []struct {
		name, format, unsafe string
		wrong                bool
		reason               string
	}{{"checksum", "tar", "", true, "checksum_mismatch"}, {"traversal", "tar", "traversal", false, "archive_invalid"}, {"symlink", "tar", "symlink", false, "archive_invalid"}, {"zip traversal", "zip", "traversal", false, "archive_invalid"}} {
		t.Run(test.name, func(t *testing.T) {
			s := managedFixture(t, test.format, test.unsafe, test.wrong)
			_, h, e := s.Dispatch(t.Context(), "server.prepareAcpRegistryAgent", Object{"agentId": "fixture-agent"})
			if !h || e == nil {
				t.Fatal("unsafe archive accepted")
			}
			typed, ok := e.(*Error)
			if !ok || typed.Wire()["reason"] != test.reason {
				t.Fatalf("wrong refusal: %v", e)
			}
			if _, e := s.PreparedAgent("fixture-agent"); e == nil {
				t.Fatal("failed extraction wrote a success receipt")
			}
		})
	}
}
func TestUsageCopyMergeKeepsChannelMaxima(t *testing.T) {
	first := Object{"provider": "codex", "sessionId": "s", "model": "m", "timestampMs": 1000, "dedupeKey": "turn", "reportedCostUsd": 0.01, "totals": Object{"uncachedInputTokens": 10, "outputTokens": 30}}
	second := Object{"provider": "codex", "sessionId": "s", "model": "m", "timestampMs": 2000, "dedupeKey": "turn", "reportedCostUsd": 0.02, "totals": Object{"uncachedInputTokens": 20, "outputTokens": 5}}
	records := mergeArchivedUsage([]Object{first, second})
	if len(records) != 1 || number(obj(records[0]["totals"])["uncachedInputTokens"]) != 20 || number(obj(records[0]["totals"])["outputTokens"]) != 30 || number(records[0]["reportedCostUsd"]) != 0.02 || number(records[0]["timestampMs"]) != 1000 {
		t.Fatalf("incorrect partial copy merge: %v", records)
	}
}
func managedOracleFixtures(t *testing.T) []oracleFixture {
	s := managedFixture(t, "zip", "", false)
	p := Object{"agentId": "fixture-agent"}
	prepared := dispatch(t, s, "server.prepareAcpRegistryAgent", p)
	removed := dispatch(t, s, "server.uninstallAcpRegistryManagedBinary", p)
	return []oracleFixture{{Method: "server.prepareAcpRegistryAgent", Value: prepared}, {Method: "server.uninstallAcpRegistryManagedBinary", Value: removed}}
}
