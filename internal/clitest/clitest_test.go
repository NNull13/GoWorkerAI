//go:build unix

package clitest

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteRunsTheBody(t *testing.T) {
	const body = `printf '%s|' "$0" "$@"
cat <<'STREAM'
heredoc $0
STREAM
cat
echo problem >&2
exit 7`
	for _, tt := range []struct {
		name   string
		shared bool
	}{
		{"plain script", false},
		{"shared launcher", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "tool")
			if err := write(path, body, tt.shared); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(path, "a b", "")
			cmd.Stdin = strings.NewReader("input")
			var stdout, stderr strings.Builder
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			err := cmd.Run()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 7 {
				t.Fatalf("run = %v, want exit status 7", err)
			}
			if want := path + "|a b||heredoc $0\ninput"; stdout.String() != want {
				t.Errorf("stdout = %q, want %q", stdout.String(), want)
			}
			if stderr.String() != "problem\n" {
				t.Errorf("stderr = %q", stderr.String())
			}
		})
	}
}

func TestEnsureLauncher(t *testing.T) {
	for _, tt := range []struct{ name, existing string }{
		{"missing", ""},
		{"current", launcher},
		{"changed", "#!/bin/sh\nexit 1\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "launcher")
			if tt.existing != "" {
				if err := os.WriteFile(path, []byte(tt.existing), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if got, err := ensureLauncher(path); err != nil || got != path {
				t.Fatalf("launcher = %q, %v", got, err)
			}
			data, err := os.ReadFile(path)
			if err != nil || string(data) != launcher {
				t.Fatalf("content = %q, %v", data, err)
			}
			info, err := os.Stat(path)
			if err != nil || info.Mode().Perm() != 0o700 {
				t.Fatalf("mode = %v, %v", info, err)
			}
			entries, err := os.ReadDir(dir)
			if err != nil || len(entries) != 1 {
				t.Fatalf("leftover files: %v, %v", entries, err)
			}
		})
	}
}
