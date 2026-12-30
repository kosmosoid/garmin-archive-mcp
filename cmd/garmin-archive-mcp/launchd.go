package main

import (
	"bytes"
	_ "embed"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"text/template"
)

const launchdLabel = "com.garmin-archive-mcp.sync"

//go:embed plist.tmpl
var plistTmpl string

type plistData struct {
	Label, Binary, LogPath string
	DataDir                string
}

func xmlEscape(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// renderPlist renders the launchd agent definition. EnvironmentVariables is
// emitted only when dataDir is non-empty.
func renderPlist(binary, logPath, dataDir string) (string, error) {
	t, err := template.New("plist").Funcs(template.FuncMap{"x": xmlEscape}).Parse(plistTmpl)
	if err != nil {
		return "", err
	}
	var b bytes.Buffer
	err = t.Execute(&b, plistData{Label: launchdLabel, Binary: binary, LogPath: logPath, DataDir: dataDir})
	return b.String(), err
}

// installLaunchd writes the plist under home/Library/LaunchAgents and creates
// the log directory. It never runs launchctl; it prints the command instead.
func installLaunchd(home, binary, dataDir string, uid int, stdout io.Writer) error {
	logDir := filepath.Join(home, "Library", "Logs", "garmin-archive-mcp")
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(logDir, 0o700); err != nil {
		return err
	}
	content, err := renderPlist(binary, filepath.Join(logDir, "sync.log"), dataDir)
	if err != nil {
		return err
	}
	agents := filepath.Join(home, "Library", "LaunchAgents")
	if err := os.MkdirAll(agents, 0o755); err != nil {
		return err
	}
	plist := filepath.Join(agents, launchdLabel+".plist")
	if err := os.WriteFile(plist, []byte(content), 0o644); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Wrote %s\nTo enable it, run:\n  launchctl bootstrap gui/%d %s\n", plist, uid, plist)
	return nil
}

func runInstallLaunchd(stdout, stderr io.Writer) int {
	home, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	exe, err := os.Executable()
	if err == nil {
		exe, err = filepath.EvalSymlinks(exe)
	}
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	if err := installLaunchd(home, exe, os.Getenv("GARMIN_ARCHIVE_DATA_DIR"), os.Getuid(), stdout); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	return 0
}
