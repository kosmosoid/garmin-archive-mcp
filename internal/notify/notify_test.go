package notify

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kosmosoid/garmin-archive-mcp/internal/freshness"
	"github.com/kosmosoid/garmin-archive-mcp/internal/garmin"
	"github.com/kosmosoid/garmin-archive-mcp/internal/syncer"
)

type harness struct {
	n     *Notifier
	now   time.Time
	calls [][]string
}

func newHarness(t *testing.T) *harness {
	h := &harness{now: time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)}
	h.n = &Notifier{
		StatePath: filepath.Join(t.TempDir(), "notify-state.json"),
		Now:       func() time.Time { return h.now },
		Exec: func(name string, args ...string) error {
			h.calls = append(h.calls, append([]string{name}, args...))
			return nil
		},
	}
	return h
}

func TestNotify_AuthOncePerDay(t *testing.T) {
	h := newHarness(t)
	r := syncer.Result{Err: garmin.ErrAuth}
	f := freshness.Freshness{AuthFailed: true}
	h.n.AfterRun(r, f)
	h.now = h.now.Add(time.Hour)
	h.n.AfterRun(r, f)
	if len(h.calls) != 1 {
		t.Fatalf("calls=%d", len(h.calls))
	}
	h.now = h.now.Add(25 * time.Hour)
	h.n.AfterRun(r, f)
	if len(h.calls) != 2 {
		t.Fatalf("calls=%d", len(h.calls))
	}
	if h.calls[0][0] != "osascript" || h.calls[0][1] != "-e" {
		t.Fatalf("%v", h.calls[0])
	}
}

func TestNotify_ThreeFailures(t *testing.T) {
	h := newHarness(t)
	r := syncer.Result{Err: garmin.ErrUpstream}
	h.n.AfterRun(r, freshness.Freshness{ConsecutiveFailures: 2})
	if len(h.calls) != 0 {
		t.Fatal("notified too early")
	}
	h.n.AfterRun(r, freshness.Freshness{ConsecutiveFailures: 3})
	if len(h.calls) != 1 {
		t.Fatalf("calls=%d", len(h.calls))
	}
	// A success never notifies.
	h.n.AfterRun(syncer.Result{}, freshness.Freshness{})
	if len(h.calls) != 1 {
		t.Fatal("notified on success")
	}
}

func TestNotify_DatabaseUnavailableOncePerDay(t *testing.T) {
	h := newHarness(t)
	h.n.DatabaseUnavailable()
	h.now = h.now.Add(time.Hour)
	h.n.DatabaseUnavailable()
	if len(h.calls) != 1 {
		t.Fatalf("calls=%d", len(h.calls))
	}
	if !strings.Contains(h.calls[0][2], "database") {
		t.Errorf("script = %q", h.calls[0][2])
	}
}

func TestNotify_QuotesEscaped(t *testing.T) {
	got := escape("a \"b\" \\ c\nd")
	if got != "a \\\"b\\\" \\\\ c d" {
		t.Fatalf("%q", got)
	}
	if strings.Contains(escape("x\ny"), "\n") {
		t.Fatal("newline kept")
	}
}

func TestNotify_ExecFailureNotRecorded(t *testing.T) {
	h := newHarness(t)
	h.n.Exec = func(string, ...string) error { return errFake }
	r := syncer.Result{Err: garmin.ErrAuth}
	if err := h.n.AfterRun(r, freshness.Freshness{}); err == nil {
		t.Fatal("want error")
	}
	h.n.Exec = func(string, ...string) error { h.calls = append(h.calls, nil); return nil }
	h.n.AfterRun(r, freshness.Freshness{})
	if len(h.calls) != 1 {
		t.Fatal("failed send must be retried")
	}
}

type fakeErr struct{}

func (fakeErr) Error() string { return "fake" }

var errFake = fakeErr{}
