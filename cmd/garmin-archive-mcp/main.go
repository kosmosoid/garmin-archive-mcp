// Command garmin-archive-mcp archives Garmin Connect Personal API data and serves it via MCP.
package main

import (
	"fmt"
	"os"

	"github.com/kosmosoid/garmin-archive-mcp/internal/mcpserver"
)

const usage = `usage: garmin-archive-mcp <command>

commands:
  setup             save the API key, connect Claude and schedule syncs
  sync              download new data from Garmin Connect
  rebuild           rebuild the database from stored raw data
  mcp               serve the archive over MCP (stdio)
  status            show archive status
  install-launchd   install the scheduled sync job
  version           print the version
`

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr *os.File) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	switch args[0] {
	case "setup":
		return runSetup(stdout, stderr)
	case "sync":
		return runSync(args[1:], stderr)
	case "rebuild":
		return runRebuild(stderr)
	case "mcp":
		return runMCP(stderr)
	case "status":
		return runStatus(stdout, stderr)
	case "install-launchd":
		return runInstallLaunchd(stdout, stderr)
	case "version", "--version":
		fmt.Fprintln(stdout, mcpserver.Version)
		return 0
	default:
		fmt.Fprintf(stderr, "unknown command %q\n\n%s", args[0], usage)
		return 2
	}
}
