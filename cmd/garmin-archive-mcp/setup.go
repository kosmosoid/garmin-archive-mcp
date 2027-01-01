package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/kosmosoid/garmin-archive-mcp/internal/config"
	"github.com/kosmosoid/garmin-archive-mcp/internal/garmin"
)

const (
	serverName = "garmin-archive-mcp"
	keyPageURL = "https://connect.garmin.com/app/settings/personalApiToken"
	keyTries   = 3
)

// setup is the interactive first-run wizard. Everything that touches the
// terminal, the network or other programs is injectable for tests.
type setup struct {
	in         *bufio.Reader
	out        io.Writer
	home       string
	binary     string
	dataDir    string // GARMIN_ARCHIVE_DATA_DIR, empty for the default
	keyFile    string
	envKey     string
	uid        int
	readSecret func() (string, error)
	verify     func(key string) error
	lookPath   func(string) (string, error)
	run        func(name string, args ...string) (string, error)
	sleep      func(time.Duration)
}

func runSetup(stdout, stderr *os.File) int {
	fail := func(err error) int {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	if runtime.GOOS != "darwin" {
		return fail(errors.New("setup supports macOS only"))
	}
	stdin := int(os.Stdin.Fd())
	if !term.IsTerminal(stdin) {
		return fail(errors.New("setup asks questions: run it in a terminal"))
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return fail(err)
	}
	exe, err := executablePath()
	if err != nil {
		return fail(err)
	}
	keyFile, err := config.DefaultKeyFile()
	if err != nil {
		return fail(err)
	}
	paths, err := config.DefaultPaths()
	if err != nil {
		return fail(err)
	}
	base := os.Getenv("GARMIN_PERSONAL_API_BASE_URL")
	if base == "" {
		base = defaultBaseURL
	}
	s := &setup{
		in:         bufio.NewReader(os.Stdin),
		out:        stdout,
		home:       home,
		binary:     exe,
		dataDir:    os.Getenv("GARMIN_ARCHIVE_DATA_DIR"),
		keyFile:    keyFile,
		envKey:     strings.TrimSpace(os.Getenv("GARMIN_PERSONAL_API_KEY")),
		uid:        os.Getuid(),
		readSecret: func() (string, error) { return readHidden(stdin, stdout) },
		verify: func(key string) error {
			a := &garmin.Authenticator{BaseURL: base, APIKey: key, CachePath: paths.Token, HTTP: &http.Client{Timeout: 60 * time.Second}}
			_, err := a.Token(context.Background(), true)
			return err
		},
		lookPath: exec.LookPath,
		run: func(name string, args ...string) (string, error) {
			b, err := exec.Command(name, args...).CombinedOutput()
			return strings.TrimSpace(string(b)), err
		},
		sleep: time.Sleep,
	}
	if s.dataDir != "" {
		// Claude and launchd start the program from other directories.
		if s.dataDir, err = filepath.Abs(s.dataDir); err != nil {
			return fail(err)
		}
	}
	if err := s.wizard(); err != nil {
		return fail(err)
	}
	return 0
}

// readHidden reads a line without echo and restores the terminal on Ctrl-C.
func readHidden(fd int, out io.Writer) (string, error) {
	state, err := term.GetState(fd)
	if err != nil {
		return "", err
	}
	sig := make(chan os.Signal, 1)
	done := make(chan struct{})
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	defer close(done)
	defer signal.Stop(sig)
	go func() {
		select {
		case <-sig:
			_ = term.Restore(fd, state)
			fmt.Fprintln(out)
			os.Exit(130)
		case <-done:
		}
	}()
	b, err := term.ReadPassword(fd)
	fmt.Fprintln(out)
	return string(b), err
}

func (s *setup) wizard() error {
	s.say("This sets up garmin-archive-mcp: your Garmin key, Claude and automatic syncing.")
	s.say("\n1. Garmin API key")
	if err := s.setupKey(); err != nil {
		return err
	}
	s.say("\n2. Claude")
	if err := s.setupClaude(); err != nil {
		return err
	}
	s.say("\n3. Automatic syncing")
	scheduled, err := s.setupSchedule()
	if err != nil {
		return err
	}
	s.say("\nDone.")
	if scheduled {
		s.say("Your data is downloading in the background. The last days appear within")
		s.say("a few minutes; years of history take several runs, one every 30 minutes.")
		s.say("Check progress:  %s status", s.command())
	} else {
		s.say("Download your data:  %s sync", s.command())
		s.say("Repeat it until \"%s status\" shows \"done\" everywhere.", s.command())
	}
	return nil
}

func (s *setup) say(format string, args ...any) { fmt.Fprintf(s.out, format+"\n", args...) }

// command is how the user can start this program from a shell.
func (s *setup) command() string {
	if p, err := s.lookPath(serverName); err == nil {
		if r, err := filepath.EvalSymlinks(p); err == nil && r == s.binary {
			return serverName
		}
	}
	return shellQuote(s.binary)
}

func shellQuote(p string) string {
	if !strings.ContainsAny(p, " '\"$`\\()&;*?[]<>|~#!") {
		return p
	}
	return "'" + strings.ReplaceAll(p, "'", `'\''`) + "'"
}

// confirm asks a yes/no question; an empty answer means yes.
func (s *setup) confirm(question string) (bool, error) {
	for {
		fmt.Fprintf(s.out, "%s [Y/n] ", question)
		line, err := s.in.ReadString('\n')
		if err != nil {
			return false, errors.New("setup was interrupted")
		}
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "", "y", "yes":
			return true, nil
		case "n", "no":
			return false, nil
		}
	}
}

// keyRejected reports whether Garmin refused the key itself, as opposed to a
// network problem or an outage.
func keyRejected(err error) bool {
	var he *garmin.HTTPError
	return errors.As(err, &he) && he.Status >= 400 && he.Status < 500 && he.Status != http.StatusTooManyRequests
}

// setupKey makes sure the default key file holds a key that Garmin accepts.
// A key from the environment is copied there, because launchd and Claude do
// not see shell variables.
func (s *setup) setupKey() error {
	if b, err := os.ReadFile(s.keyFile); err == nil && strings.TrimSpace(string(b)) != "" {
		switch err := s.verify(strings.TrimSpace(string(b))); {
		case err == nil:
			if err := os.Chmod(s.keyFile, 0o600); err != nil {
				return err
			}
			s.say("The saved key works.")
			return nil
		case !keyRejected(err):
			return fmt.Errorf("could not check the key with Garmin: %w", err)
		}
		s.say("Garmin no longer accepts the saved key.")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if s.envKey != "" {
		switch err := s.verify(s.envKey); {
		case err == nil:
			return s.saveKey(s.envKey)
		case !keyRejected(err):
			return fmt.Errorf("could not check the key with Garmin: %w", err)
		}
		s.say("Garmin does not accept the key in GARMIN_PERSONAL_API_KEY.")
	}
	s.say("Create a key on this page and copy it:")
	s.say("  %s", keyPageURL)
	for range keyTries {
		fmt.Fprint(s.out, "Paste the key and press Enter (it stays hidden): ")
		key, err := s.readSecret()
		if err != nil {
			return errors.New("setup was interrupted")
		}
		if key = strings.TrimSpace(key); key == "" {
			continue
		}
		if err := s.verify(key); err != nil {
			if !keyRejected(err) {
				return fmt.Errorf("could not check the key with Garmin: %w", err)
			}
			s.say("Garmin did not accept this key. Check that you copied all of it.")
			continue
		}
		return s.saveKey(key)
	}
	return errors.New("no working key; nothing else was changed")
}

func (s *setup) saveKey(key string) error {
	if err := config.SaveAPIKey(s.keyFile, key); err != nil {
		return fmt.Errorf("save the key: %w", err)
	}
	s.say("The key works. Saved to %s", s.keyFile)
	return nil
}

// setupClaude offers to connect every Claude app found on this Mac.
func (s *setup) setupClaude() error {
	found := false
	if claude, err := s.lookPath("claude"); err == nil {
		found = true
		if err := s.setupClaudeCode(claude); err != nil {
			return err
		}
	}
	desktop := filepath.Join(s.home, "Library", "Application Support", "Claude")
	if st, err := os.Stat(desktop); err == nil && st.IsDir() {
		found = true
		if err := s.setupClaudeDesktop(filepath.Join(desktop, "claude_desktop_config.json")); err != nil {
			return err
		}
	}
	if !found {
		s.say("Claude was not found on this Mac. Install Claude Code or the Claude app, then run setup again.")
	}
	return nil
}

func (s *setup) setupClaudeCode(claude string) error {
	if out, err := s.run(claude, "mcp", "get", serverName); err == nil {
		if strings.Contains(out, s.binary) {
			s.say("Claude Code is already connected.")
		} else {
			s.say("Claude Code already has a %s entry that starts another copy of the program.", serverName)
			s.say("To replace it, run \"claude mcp remove %s\" and then setup again.", serverName)
		}
		return nil
	}
	ok, err := s.confirm("Connect Claude Code?")
	if err != nil || !ok {
		return err
	}
	args := []string{"mcp", "add", serverName, "--scope", "user"}
	if s.dataDir != "" {
		args = append(args, "--env", "GARMIN_ARCHIVE_DATA_DIR="+s.dataDir)
	}
	args = append(args, "--", s.binary, "mcp")
	if out, err := s.run(claude, args...); err != nil {
		s.say("Claude Code could not be connected: %s", out)
		return nil
	}
	s.say("Claude Code is connected. Restart open sessions to see it.")
	return nil
}

func (s *setup) setupClaudeDesktop(path string) error {
	entry := desktopServer{Command: s.binary, Args: []string{"mcp"}}
	if s.dataDir != "" {
		entry.Env = map[string]string{"GARMIN_ARCHIVE_DATA_DIR": s.dataDir}
	}
	updated, err := desktopConfigWith(path, entry)
	if err != nil {
		s.say("The Claude app settings could not be read, so they were left alone: %v", err)
		return nil
	}
	if updated == nil {
		s.say("The Claude app is already connected.")
		return nil
	}
	ok, err := s.confirm("Connect the Claude app?")
	if err != nil || !ok {
		return err
	}
	backup, err := replaceWithBackup(path, updated)
	if err != nil {
		s.say("The Claude app could not be connected: %v", err)
		return nil
	}
	s.say("The Claude app is connected. Quit and reopen it to see the change.")
	if backup != "" {
		s.say("Its previous settings were copied to %s", backup)
	}
	return nil
}

// setupSchedule installs and starts the launchd agent; the agent runs its
// first sync immediately.
func (s *setup) setupSchedule() (bool, error) {
	ok, err := s.confirm("Sync every 30 minutes in the background?")
	if err != nil || !ok {
		return false, err
	}
	plist, err := writeLaunchAgent(s.home, s.binary, s.dataDir)
	if err != nil {
		return false, err
	}
	domain := fmt.Sprintf("gui/%d", s.uid)
	// An agent from an earlier setup must be unloaded first; an error only
	// means there was none.
	_, _ = s.run("launchctl", "bootout", domain+"/"+launchdLabel)
	var out string
	for range 5 {
		if out, err = s.run("launchctl", "bootstrap", domain, plist); err == nil {
			s.say("Syncing is on.")
			return true, nil
		}
		// bootout returns before the old agent is fully gone.
		s.sleep(time.Second)
	}
	return false, fmt.Errorf("launchctl bootstrap: %s", out)
}
