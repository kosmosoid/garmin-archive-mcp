package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPlist_ContainsBinaryPathAndInterval(t *testing.T) {
	s, err := renderPlist("/opt/bin/garmin-archive-mcp", "/home/u/Library/Logs/garmin-archive-mcp/sync.log", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"<string>/opt/bin/garmin-archive-mcp</string>", "<string>sync</string>", "<integer>1800</integer>", "<key>RunAtLoad</key>", "sync.log"} {
		if !strings.Contains(s, want) {
			t.Errorf("plist missing %q", want)
		}
	}
	if strings.Contains(s, "EnvironmentVariables") {
		t.Error("EnvironmentVariables must be absent without data dir")
	}
	s, _ = renderPlist("/b", "/l", "/data & co")
	if !strings.Contains(s, "<key>GARMIN_ARCHIVE_DATA_DIR</key>") || !strings.Contains(s, "/data &amp; co") {
		t.Errorf("env not rendered/escaped:\n%s", s)
	}
}

func TestInstallLaunchd_WritesPlistAndLogDir(t *testing.T) {
	home := t.TempDir()
	var out bytes.Buffer
	if err := installLaunchd(home, "/opt/garmin-archive-mcp", "", 501, &out); err != nil {
		t.Fatal(err)
	}
	plist := filepath.Join(home, "Library", "LaunchAgents", "com.garmin-archive-mcp.sync.plist")
	if _, err := os.Stat(plist); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(home, "Library", "Logs", "garmin-archive-mcp"))
	if err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("log dir: %v %v", err, st)
	}
	if !strings.Contains(out.String(), "launchctl bootstrap gui/501 "+plist) {
		t.Errorf("output: %s", out.String())
	}
}
