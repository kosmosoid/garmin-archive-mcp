package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/kosmosoid/garmin-archive-mcp/internal/config"
	"github.com/kosmosoid/garmin-archive-mcp/internal/mcpserver"
)

// runMCP serves the archive over MCP on stdin/stdout; diagnostics go to stderr.
func runMCP(stderr *os.File) int {
	paths, err := config.DefaultPaths()
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := mcpserver.Serve(ctx, paths.DB); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	return 0
}
