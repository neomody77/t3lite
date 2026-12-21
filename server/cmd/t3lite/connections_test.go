package main

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"t3lite.local/server/internal/connview"
)

func TestConnections(t *testing.T) {
	base := t.TempDir()
	stop := connview.Start(base, connview.Standalone)
	defer stop()
	e := connview.Track("rtc_rpc_8890", func() string { return "peer_relay" })
	defer e.Close()
	e.AddRead(13)
	e.AddWritten(27)
	var out bytes.Buffer
	if err := showConnections(&out, base, false); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"standalone", "rtc_rpc_8890", "peer_relay", "READ_BYTES", "WRITTEN_BYTES", "every packet"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in %q", want, out.String())
		}
	}
	out.Reset()
	if err := showConnections(&out, base, true); err != nil {
		t.Fatal(err)
	}
	var r connview.Report
	if err := json.Unmarshal(out.Bytes(), &r); err != nil || len(r.Processes) != 1 || len(r.Processes[0].Connections) != 1 || len(r.Unavailable) != 0 {
		t.Fatalf("unexpected report %s", out.String())
	}
	row := r.Processes[0].Connections[0]
	if row.ReadBytes != 13 || row.WrittenBytes != 27 || row.Path != "peer_relay" || row.StartedAt.IsZero() || r.QueriedAt.IsZero() || r.Processes[0].SampledAt.IsZero() {
		t.Fatal(r)
	}
	out.Reset()
	if err := showConnections(&out, filepath.Dir(base), false); err != nil || !strings.Contains(out.String(), "Unavailable") {
		t.Fatalf("wrong host: %s %v", out.String(), err)
	}
}
