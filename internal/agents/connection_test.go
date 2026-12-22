package agents

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestParseVersion(t *testing.T) {
	for _, tt := range []struct{ line, prefix, suffix, want string }{
		{"\n codex-cli 1.2.3-rc.4 \n", "codex-cli ", "", "1.2.3-rc.4"},
		{"1.2.3 (Claude Code)", "", " (Claude Code)", "1.2.3"},
		{"1.2.3-extra", "", "", ""},
		{strings.Repeat("1", 65) + ".2.3", "", "", ""},
		{"invalid\n1.2.3", "", "", ""},
	} {
		got := ParseVersion(tt.line, tt.prefix, tt.suffix)
		if tt.want == "" {
			if got != nil {
				t.Errorf("%q: got %q", tt.line, *got)
			}
			continue
		}
		if got == nil || *got != tt.want {
			t.Errorf("%q: got %v, want %q", tt.line, got, tt.want)
		}
	}
}

func TestProbeFixtures(t *testing.T) {
	cases := []struct {
		provider, script string
		auth             AuthState
		version          bool
	}{
		{"codex", `case "$*" in --version) echo 'codex-cli 1.2.3';; 'login status') exit 0;; *) exit 9;; esac`, AuthSignedIn, true},
		{"codex", `case "$*" in --version) echo 'codex-cli 1.2.3';; 'login status') exit 1;; *) exit 9;; esac`, AuthSignedOut, true},
		{"codex", `exit 3`, AuthUnknown, false},
		// A sign-in check that dies keeps the version that was already read.
		{"codex", `case "$*" in --version) echo 'codex-cli 1.2.3';; *) kill -KILL $$;; esac`, AuthUnknown, true},
		{"claude", `case "$*" in --version) echo '1.2.3 (Claude Code)';; 'auth status --json') echo '{"loggedIn":true,"email":"person@example.com","token":"secret-token-value"}';; *) exit 9;; esac`, AuthSignedIn, true},
		{"claude", `echo '{"loggedIn":false}'; exit 1`, AuthSignedOut, false},
		{"claude", `echo '{"loggedIn":null}'`, AuthUnknown, false},
		{"claude", `echo '{"loggedIn":"true"}'`, AuthUnknown, false},
		{"claude", `echo '{"loggedIn":true} {}'`, AuthUnknown, false},
		{"antigravity", `case "$*" in --version) echo 1.2.3;; 'login --help') echo '  --status  check';; 'login --status') exit 0;; *) exit 9;; esac`, AuthSignedIn, true},
		{"antigravity", `case "$*" in 'login --help') echo --status;; 'login --status') exit 1;; esac`, AuthSignedOut, false},
		{"antigravity", `echo no-option`, AuthUnknown, false},
		{"claude", `head -c 17000 /dev/zero | tr '\0' x`, AuthUnknown, false},
	}
	for _, tc := range cases {
		t.Run(tc.provider+strconv.Itoa(len(tc.script)), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "cli")
			if err := os.WriteFile(path, []byte("#!/bin/sh\n"+tc.script+"\n"), 0700); err != nil {
				t.Fatal(err)
			}
			got := (probeRunner{timeout: 30 * time.Second}).probe(context.Background(), path, tc.provider)
			if !got.Installed || got.Auth != tc.auth || (got.Version != nil) != tc.version {
				t.Fatalf("got %+v", got)
			}
			text := fmt.Sprintf("%+v", got)
			if strings.Contains(text, "person@example.com") || strings.Contains(text, "secret-token-value") {
				t.Fatal("secret in result")
			}
		})
	}
}

func TestProbeTimeout(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cli")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nsleep 10\n"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	got := Probe(ctx, path, "codex")
	if !got.Installed || got.Auth != AuthUnknown || got.Version != nil {
		t.Fatalf("got %+v", got)
	}
}

func TestProbeProcessTimeout(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cli")
	// Every invocation blocks until the probe kills it, so the outcome does not
	// depend on how fast the machine starts the process.
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexec sleep 30\n"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, provider := range []string{"codex", "claude", "antigravity"} {
		t.Run(provider, func(t *testing.T) {
			got := (probeRunner{timeout: 50 * time.Millisecond}).probe(context.Background(), path, provider)
			if !got.Installed || got.Auth != AuthUnknown || got.Version != nil {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

func TestProbeArgv(t *testing.T) {
	for _, tc := range []struct{ provider, want, version string }{
		{"codex", "--version\nlogin status\n", "codex-cli 1.2.3"},
		{"claude", "--version\nauth status --json\n", "1.2.3 (Claude Code)"},
		{"antigravity", "--version\nlogin --help\nlogin --status\n", "1.2.3"},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "cli")
			record := filepath.Join(dir, "argv")
			scriptBody := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %q\ncase \"$*\" in\n--version) echo %q;;\n'login --help') echo --status;;\n'auth status --json') echo '{\"loggedIn\":true}';;\nesac\n", record, tc.version)
			if err := os.WriteFile(path, []byte(scriptBody), 0700); err != nil {
				t.Fatal(err)
			}
			got := (probeRunner{timeout: 30 * time.Second}).probe(context.Background(), path, tc.provider)
			b, err := os.ReadFile(record)
			if err != nil {
				t.Fatal(err)
			}
			// Version and sign-in probes run concurrently, so only the set of
			// commands is fixed; agy's help check must still precede its status.
			gotLines := strings.Split(strings.TrimSpace(string(b)), "\n")
			wantLines := strings.Split(strings.TrimSpace(tc.want), "\n")
			if slices.Index(gotLines, "login --help") > slices.Index(gotLines, "login --status") {
				t.Fatalf("agy status ran before its help check: %q", b)
			}
			slices.Sort(gotLines)
			slices.Sort(wantLines)
			if !slices.Equal(gotLines, wantLines) || got.Auth != AuthSignedIn || got.Version == nil {
				t.Fatalf("argv %q connection %+v", b, got)
			}
		})
	}
}

func TestProbeOverflow(t *testing.T) {
	for _, provider := range []string{"codex", "claude", "antigravity"} {
		t.Run(provider, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "cli")
			scriptBody := "#!/bin/sh\nhead -c 17000 /dev/zero | tr '\\0' x\n"
			if err := os.WriteFile(path, []byte(scriptBody), 0700); err != nil {
				t.Fatal(err)
			}
			got := (probeRunner{timeout: 30 * time.Second}).probe(context.Background(), path, provider)
			if got.Version != nil || (provider != "codex" && got.Auth != AuthUnknown) {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

func TestProbeAntigravityHelpOnStderr(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agy")
	scriptBody := "#!/bin/sh\ncase \"$*\" in\n--version) echo 1.6.1;;\n'login --help') echo '  --status  Check status' >&2;;\n'login --status') exit 0;;\nesac\n"
	if err := os.WriteFile(path, []byte(scriptBody), 0700); err != nil {
		t.Fatal(err)
	}
	if got := (probeRunner{timeout: 30 * time.Second}).probe(context.Background(), path, "antigravity"); got.Auth != AuthSignedIn {
		t.Fatalf("got %+v", got)
	}
}
