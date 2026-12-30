// Package notify raises macOS notifications for sync failures.
package notify

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/kosmosoid/garmin-archive-mcp/internal/freshness"
	"github.com/kosmosoid/garmin-archive-mcp/internal/garmin"
	"github.com/kosmosoid/garmin-archive-mcp/internal/syncer"
)

const (
	typeAuth    = "auth"
	typeFailing = "failing"
	minInterval = 24 * time.Hour
)

// Notifier sends at most one notification per type per 24 hours.
type Notifier struct {
	StatePath string
	Now       func() time.Time
	// Exec runs a command; nil means os/exec. Tests must inject a fake.
	Exec func(name string, args ...string) error
}

// AfterRun notifies about an auth failure or repeated failures.
func (n *Notifier) AfterRun(r syncer.Result, f freshness.Freshness) error {
	switch {
	case errors.Is(r.Err, garmin.ErrAuth):
		return n.send(typeAuth, "The Garmin API key has expired or was revoked. Create a new one at connect.garmin.com/app/settings/personalApiToken")
	case f.ConsecutiveFailures >= 3:
		return n.send(typeFailing, fmt.Sprintf("Garmin sync has failed %d times in a row", f.ConsecutiveFailures))
	}
	return nil
}

// DatabaseUnavailable notifies that sync cannot open its database (so no
// failed run can be recorded and counted).
func (n *Notifier) DatabaseUnavailable() error {
	return n.send(typeFailing, "Garmin sync cannot start: the database cannot be opened")
}

func (n *Notifier) send(kind, text string) error {
	now := n.Now()
	state := map[string]time.Time{}
	if b, err := os.ReadFile(n.StatePath); err == nil {
		// A corrupt state file just means we may notify again.
		_ = json.Unmarshal(b, &state)
	}
	if t, ok := state[kind]; ok && now.Sub(t) < minInterval {
		return nil
	}
	run := n.Exec
	if run == nil {
		run = func(name string, args ...string) error { return exec.Command(name, args...).Run() }
	}
	script := fmt.Sprintf("display notification \"%s\" with title \"garmin-archive-mcp\"", escape(text))
	if err := run("osascript", "-e", script); err != nil {
		return fmt.Errorf("notify: %w", err)
	}
	state[kind] = now
	b, err := json.Marshal(state)
	if err != nil {
		return err
	}
	return os.WriteFile(n.StatePath, b, 0o600)
}

// escape makes text safe inside an AppleScript double-quoted string.
func escape(s string) string {
	s = strings.NewReplacer("\\", "\\\\", "\"", "\\\"").Replace(s)
	return strings.NewReplacer("\n", " ", "\r", " ").Replace(s)
}
