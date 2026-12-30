package main

import (
	"context"
	"fmt"
	"os"

	"github.com/kosmosoid/garmin-archive-mcp/internal/config"
	"github.com/kosmosoid/garmin-archive-mcp/internal/derive"
	"github.com/kosmosoid/garmin-archive-mcp/internal/store"
	"github.com/kosmosoid/garmin-archive-mcp/internal/syncer"
)

// runRebuild recomputes the derived tables from the raw archive and re-parses
// every FIT file (sync only re-parses FIT files that changed).
func runRebuild(stderr *os.File) int {
	paths, err := config.DefaultPaths()
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	db, err := store.Open(paths.DB)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	defer db.Close()
	// Hold the sync lock so a rebuild never interleaves with a running sync.
	release, err := syncer.AcquireLock(paths.Lock)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	defer release()
	if err := derive.RebuildFull(context.Background(), db, paths); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	fmt.Fprintln(stderr, "rebuild: done")
	return 0
}
