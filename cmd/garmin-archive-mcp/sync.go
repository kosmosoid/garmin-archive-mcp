package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/kosmosoid/garmin-archive-mcp/internal/catalog"
	"github.com/kosmosoid/garmin-archive-mcp/internal/config"
	"github.com/kosmosoid/garmin-archive-mcp/internal/derive"
	"github.com/kosmosoid/garmin-archive-mcp/internal/freshness"
	"github.com/kosmosoid/garmin-archive-mcp/internal/garmin"
	"github.com/kosmosoid/garmin-archive-mcp/internal/notify"
	"github.com/kosmosoid/garmin-archive-mcp/internal/store"
	"github.com/kosmosoid/garmin-archive-mcp/internal/syncer"
)

const (
	defaultBaseURL     = "https://personal.connectapi.garmin.com"
	metaRebuildPending = "rebuild_pending"
)

func runSync(args []string, stderr *os.File) int {
	// launchd stops jobs with SIGTERM: cancel the run so it is still recorded.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return syncMain(ctx, args, stderr, nil)
}

// syncMain is the sync command. notifyExec runs the notification command
// (nil means osascript via os/exec).
func syncMain(ctx context.Context, args []string, stderr io.Writer, notifyExec func(string, ...string) error) int {
	fs := flag.NewFlagSet("sync", flag.ContinueOnError)
	fs.SetOutput(stderr)
	since := fs.String("since", "", "backfill lower bound, YYYY-MM-DD")
	full := fs.Bool("full", false, "re-download existing keys and ignore backfill cursors")
	reconcile := fs.Bool("reconcile", false, "reconcile the whole activity list")
	budget := fs.Int("budget", 500, "maximum number of API requests for this run")
	keyFile := fs.String("api-key-file", "", "file holding the Garmin Personal API key")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *budget <= 0 {
		fmt.Fprintln(stderr, "invalid --budget: must be greater than 0")
		return 2
	}
	o := syncer.Options{Full: *full, Reconcile: *reconcile}
	if *since != "" {
		d, err := catalog.ParseDate(*since)
		if err != nil {
			fmt.Fprintf(stderr, "invalid --since %q: want YYYY-MM-DD\n", *since)
			return 2
		}
		o.Since = &d
	}

	paths, err := config.DefaultPaths()
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	notifier := &notify.Notifier{StatePath: paths.NotifyState, Now: time.Now, Exec: notifyExec}
	key, keyErr := config.ResolveAPIKey(*keyFile, os.Getenv)
	db, err := store.Open(paths.DB)
	if err != nil {
		// No run can be recorded, so the failure counter cannot fire: notify directly.
		fmt.Fprintln(stderr, "error:", err)
		if nerr := notifier.DatabaseUnavailable(); nerr != nil {
			fmt.Fprintln(stderr, "warning:", nerr)
		}
		return 1
	}
	defer db.Close()
	if keyErr != nil {
		// A missing or unreadable key is recorded as a failed run with an
		// auth failure, so status, MCP freshness and the notification see it.
		fmt.Fprintln(stderr, "error:", keyErr)
		res := syncer.Result{Err: fmt.Errorf("%w: %v", garmin.ErrAuth, keyErr)}
		started := time.Now()
		if err := db.StartRun(started); err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		if err := db.FinishRun(started, time.Now(), false, 0, res.Err.Error(), true); err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		afterRun(stderr, db, notifier, res)
		return 1
	}

	base := os.Getenv("GARMIN_PERSONAL_API_BASE_URL")
	if base == "" {
		base = defaultBaseURL
	}
	hc := &http.Client{Timeout: 60 * time.Second}
	client := &garmin.Client{
		BaseURL: base,
		Auth:    &garmin.Authenticator{BaseURL: base, APIKey: key, CachePath: paths.Token, HTTP: hc},
		HTTP:    hc,
		Limiter: garmin.DefaultLimiter(),
		Budget:  *budget,
	}

	started := time.Now()
	// The run row is written only once the lock is held, so a blocked run leaves no trace.
	runStarted := false
	o.BeforeSync = func() error {
		if err := db.StartRun(started); err != nil {
			return fmt.Errorf("record run start: %w", err)
		}
		runStarted = true
		return nil
	}
	// Rebuild while the sync lock is still held, so a rebuild never
	// interleaves with another sync or rebuild.
	// A rebuild that is skipped (interrupted run) or fails is retried by the
	// next sync even if that one changes nothing.
	var rebuildErr error
	o.AfterSync = func(res *syncer.Result) {
		pending, _, _ := db.Meta(metaRebuildPending)
		if res.Changed == 0 && pending != "1" {
			return
		}
		if ctx.Err() == nil {
			if rebuildErr = derive.Rebuild(ctx, db, paths); rebuildErr == nil {
				if err := db.SetMeta(metaRebuildPending, "0"); err != nil {
					rebuildErr = err
				}
				return
			}
		}
		if err := db.SetMeta(metaRebuildPending, "1"); err != nil && rebuildErr == nil {
			rebuildErr = err
		}
	}
	// Tables are normally built once, at the end of a run. Until the first sync
	// succeeds they are also built along the way, so that a new user sees recent
	// data within minutes instead of after the whole run.
	if f, err := freshness.Compute(db.DB, started); err == nil && f.LastSuccessUTC == nil {
		o.Checkpoint = func() {
			if ctx.Err() != nil {
				return
			}
			if err := derive.Rebuild(ctx, db, paths); err != nil {
				fmt.Fprintln(stderr, "warning: rebuild:", err) // retried at the end of the run
			}
		}
	}
	res := syncer.Run(ctx, client, db, paths, o)
	if !runStarted {
		fmt.Fprintln(stderr, "error:", res.Err)
		return 1
	}

	errMsg := ""
	if res.Err != nil {
		errMsg = res.Err.Error()
	}
	if err := db.FinishRun(started, time.Now(), res.Err == nil, res.Requests, errMsg, errors.Is(res.Err, garmin.ErrAuth)); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	exhausted := "no"
	if res.BudgetExhausted {
		exhausted = "yes"
	}
	fmt.Fprintf(stderr, "sync: requests=%d changed=%d budget_exhausted=%s\n", res.Requests, res.Changed, exhausted)
	afterRun(stderr, db, notifier, res)
	code := 0
	if res.Err != nil {
		fmt.Fprintln(stderr, "error:", res.Err)
		code = 1
	}
	if rebuildErr != nil {
		fmt.Fprintln(stderr, "error: rebuild:", rebuildErr)
		code = 1
	}
	return code
}

// afterRun raises a notification for an auth failure or repeated failures.
func afterRun(stderr io.Writer, db *store.DB, n *notify.Notifier, res syncer.Result) {
	f, err := freshness.Compute(db.DB, time.Now())
	if err != nil {
		fmt.Fprintln(stderr, "warning: freshness:", err)
		return
	}
	if err := n.AfterRun(res, f); err != nil {
		fmt.Fprintln(stderr, "warning:", err)
	}
}
