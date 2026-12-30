package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"t3lite.local/server/internal/store"
)

func main() {
	baseDir := flag.String("base-dir", "", "T3Lite host base directory (contains userdata/go-state.sqlite)")
	flag.Parse()
	if *baseDir == "" {
		fmt.Fprintln(os.Stderr, "usage: t3lite-migrate-split --base-dir <path>")
		os.Exit(2)
	}
	start := time.Now()
	s, err := store.Open(*baseDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "open failed: %v\n", err)
		os.Exit(1)
	}
	defer s.Close()
	stats, err := s.MigrateSplitThreads(context.Background())
	if err != nil {
		fmt.Fprintf(os.Stderr, "migrate failed: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("done in %s: total=%d migrated=%d already_split=%d skipped=%d bytes_before=%d bytes_after=%d\n",
		time.Since(start).Round(time.Millisecond),
		stats.TotalThreads, stats.Migrated, stats.AlreadySplit, stats.Skipped,
		stats.BytesBefore, stats.BytesAfter,
	)
}
