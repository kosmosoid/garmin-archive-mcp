package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kosmosoid/garmin-archive-mcp/internal/garmin"
)

const goodKey = "good-key"

type setupHarness struct {
	s       *setup
	out     bytes.Buffer
	calls   []string
	secrets []string
	// fail makes commands whose line contains a key fail that many times.
	fail map[string]int
}

// newSetup returns a wizard over a temp home without Claude. answers are the
// replies to yes/no questions.
func newSetup(t *testing.T, answers string, secrets ...string) *setupHarness {
	t.Helper()
	home := t.TempDir()
	h := &setupHarness{secrets: secrets, fail: map[string]int{"mcp get": 1}}
	h.s = &setup{
		in: bufio.NewReader(strings.NewReader(answers)), out: &h.out,
		home: home, binary: "/opt/bin/garmin-archive-mcp", uid: 501,
		keyFile: filepath.Join(home, ".config", "garmin", "connect-personal-api-key"),
		readSecret: func() (string, error) {
			if len(h.secrets) == 0 {
				return "", errors.New("eof")
			}
			k := h.secrets[0]
			h.secrets = h.secrets[1:]
			return k, nil
		},
		verify: func(key string) error {
			if key != goodKey {
				return &garmin.HTTPError{Status: 401}
			}
			return nil
		},
		lookPath: func(string) (string, error) { return "", errors.New("not found") },
		run: func(name string, args ...string) (string, error) {
			line := name + " " + strings.Join(args, " ")
			h.calls = append(h.calls, line)
			for k, n := range h.fail {
				if n > 0 && strings.Contains(line, k) {
					h.fail[k]--
					return "failed", errors.New("exit 1")
				}
			}
			return "", nil
		},
		sleep: func(time.Duration) {},
	}
	return h
}

func (h *setupHarness) withClaudeCode() {
	h.s.lookPath = func(n string) (string, error) {
		if n == "claude" {
			return "/bin/claude", nil
		}
		return "", errors.New("not found")
	}
}

func (h *setupHarness) withDesktop(t *testing.T, config string) string {
	t.Helper()
	p := filepath.Join(h.s.home, "Library", "Application Support", "Claude", "claude_desktop_config.json")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if config != "" {
		if err := os.WriteFile(p, []byte(config), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return p
}

func TestSetup_FullRun(t *testing.T) {
	h := newSetup(t, "y\n\n", "bad", "  "+goodKey+" ")
	h.withClaudeCode()
	h.s.dataDir = "/data"
	if err := h.s.wizard(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(h.s.keyFile)
	if err != nil || strings.TrimSpace(string(b)) != goodKey {
		t.Fatalf("key file %q %v", b, err)
	}
	if st, _ := os.Stat(h.s.keyFile); st.Mode().Perm() != 0o600 {
		t.Errorf("key file mode %v", st.Mode())
	}
	plist := filepath.Join(h.s.home, "Library", "LaunchAgents", launchdLabel+".plist")
	want := []string{
		"/bin/claude mcp get garmin-archive-mcp",
		"/bin/claude mcp add garmin-archive-mcp --scope user --env GARMIN_ARCHIVE_DATA_DIR=/data -- /opt/bin/garmin-archive-mcp mcp",
		"launchctl bootout gui/501/" + launchdLabel,
		"launchctl bootstrap gui/501 " + plist,
	}
	if strings.Join(h.calls, "\n") != strings.Join(want, "\n") {
		t.Errorf("calls:\n%s", strings.Join(h.calls, "\n"))
	}
	if strings.Contains(h.out.String(), goodKey) {
		t.Error("the key was printed")
	}
}

func TestSetup_KeyRejectedChangesNothing(t *testing.T) {
	h := newSetup(t, "", "a", "b", "c", goodKey)
	if err := h.s.wizard(); err == nil {
		t.Fatal("want error")
	}
	if _, err := os.Stat(h.s.keyFile); !os.IsNotExist(err) || len(h.calls) != 0 {
		t.Fatalf("key file: %v, calls: %v", err, h.calls)
	}
}

func TestSetup_OutageIsNotABadKey(t *testing.T) {
	h := newSetup(t, "", goodKey, goodKey)
	h.s.verify = func(string) error { return garmin.ErrUpstream }
	if err := h.s.wizard(); !errors.Is(err, garmin.ErrUpstream) {
		t.Fatalf("err = %v", err)
	}
	if len(h.secrets) != 1 {
		t.Error("asked for the key again during an outage")
	}
}

func TestSetup_ExistingKeyIsReusedOrReplaced(t *testing.T) {
	h := newSetup(t, "n\n") // no secrets: prompting would fail
	writeKey(t, h, goodKey)
	if err := h.s.wizard(); err != nil {
		t.Fatal(err)
	}
	if len(h.calls) != 0 {
		t.Errorf("declined schedule still ran %v", h.calls)
	}
	h = newSetup(t, "n\n", goodKey)
	writeKey(t, h, "expired")
	if err := h.s.wizard(); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(h.s.keyFile); strings.TrimSpace(string(b)) != goodKey {
		t.Errorf("key file = %q", b)
	}
}

func writeKey(t *testing.T, h *setupHarness, key string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(h.s.keyFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.s.keyFile, []byte(key+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSetup_EnvironmentKeyIsSaved(t *testing.T) {
	h := newSetup(t, "n\n")
	h.s.envKey = goodKey
	if err := h.s.wizard(); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(h.s.keyFile); strings.TrimSpace(string(b)) != goodKey {
		t.Errorf("key file = %q", b)
	}
}

func TestSetup_BootstrapIsRetried(t *testing.T) {
	h := newSetup(t, "y\n", goodKey)
	h.fail["bootstrap"] = 2
	if err := h.s.wizard(); err != nil {
		t.Fatal(err)
	}
	h = newSetup(t, "y\n", goodKey)
	h.fail["bootstrap"] = 100
	if err := h.s.wizard(); err == nil {
		t.Fatal("want error")
	}
}

func TestSetup_DesktopKeepsOtherSettings(t *testing.T) {
	h := newSetup(t, "y\nn\n", goodKey)
	before := `{"mcpServers":{"other":{"command":"x","args":["a&b"]}},"big":12345678901234567890,"preferences":{"z":1,"a":[1.50]}}`
	p := h.withDesktop(t, before)
	if err := h.s.wizard(); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, after); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"other":{"command":"x","args":["a&b"]}`, `"big":12345678901234567890`, `"preferences":{"z":1,"a":[1.50]}`,
		`"garmin-archive-mcp":{"command":"/opt/bin/garmin-archive-mcp","args":["mcp"]}`} {
		if !strings.Contains(compact.String(), want) {
			t.Errorf("missing %s in %s", want, compact.String())
		}
	}
	if b, _ := os.ReadFile(p + ".before-garmin-archive-mcp"); string(b) != before {
		t.Errorf("backup = %q", b)
	}
	// A second run has nothing to change and does not ask about the app.
	again, err := desktopConfigWith(p, desktopServer{Command: h.s.binary, Args: []string{"mcp"}})
	if err != nil || again != nil {
		t.Errorf("second run: %s %v", again, err)
	}
}

func TestSetup_DesktopMissingOrBroken(t *testing.T) {
	h := newSetup(t, "y\nn\n", goodKey)
	p := h.withDesktop(t, "")
	if err := h.s.wizard(); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); !strings.Contains(string(b), serverName) {
		t.Errorf("config not created: %q", b)
	}
	for _, broken := range []string{"{broken", "null", "[]", `{"mcpServers":[]}`} {
		h = newSetup(t, "n\n", goodKey)
		p = h.withDesktop(t, broken)
		if err := h.s.wizard(); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(p); string(b) != broken {
			t.Errorf("config %q was changed to %q", broken, b)
		}
	}
}
