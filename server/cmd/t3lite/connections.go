package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"t3lite.local/server/internal/connview"
)

func showConnections(out io.Writer, base string, jsonMode bool) error {
	report, err := connview.Query(base)
	if err != nil {
		return err
	}
	if jsonMode {
		return json.NewEncoder(out).Encode(report)
	}
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintf(w, "Queried %s\n", report.QueriedAt.Format(time.RFC3339Nano))
	fmt.Fprintln(w, "Master shows native bridges, worker shows application connections. Layers may overlap.")
	fmt.Fprintln(w, "Paths are sampled at query time. They do not prove the route of every packet.")
	if len(report.Unavailable) > 0 {
		fmt.Fprintf(w, "Unavailable (%s): stopped, older version or query failed.\n", strings.Join(report.Unavailable, ", "))
	}
	for _, proc := range report.Processes {
		fmt.Fprintf(w, "\n%s pid=%d sampled=%s connections=%d\n", proc.Role, proc.PID, proc.SampledAt.Format(time.RFC3339Nano), len(proc.Connections))
		if len(proc.Connections) == 0 {
			continue
		}
		fmt.Fprintln(w, "ID\tTRANSPORT\tPATH\tREAD_BYTES\tWRITTEN_BYTES\tSTARTED")
		for _, row := range proc.Connections {
			fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%d\t%s\n", row.ID, row.Transport, row.Path, row.ReadBytes, row.WrittenBytes, row.StartedAt.Format(time.RFC3339Nano))
		}
	}
	return w.Flush()
}
