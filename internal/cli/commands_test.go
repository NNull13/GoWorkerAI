package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
)

const railsManifest = `apiVersion: goworker/v1
projects:
  repo: {root: /work/repo}
profiles:
  dev: {adapter: fake}
workflows:
  plain:
    projects: [repo]
    steps: [{id: a, type: agent, profile: dev}]
  strict:
    projects: [repo]
    rails: {approval: {policy: always}, paths: {deny: [go.mod]}}
    steps: [{id: a, type: agent, profile: dev}]
approvals: {timeout: 2h}
`

func TestConfigValidateJSONShowsEffectiveRails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "goworker.yaml")
	if err := os.WriteFile(path, []byte(railsManifest), 0o600); err != nil {
		t.Fatal(err)
	}
	adapters := manifest.Adapters{{Name: "fake"}}

	plain := captureRunStdout(t, func() error { return ConfigCommand(t.Context(), adapters, nil, []string{"validate", path}) })
	var basic map[string]any
	if err := json.Unmarshal(plain, &basic); err != nil || basic["valid"] != true || basic["rails"] != nil {
		t.Fatalf("validate output = %s, %v", plain, err)
	}

	out := captureRunStdout(t, func() error {
		return ConfigCommand(t.Context(), adapters, nil, []string{"validate", path, "--json"})
	})
	var result struct {
		Valid bool `json:"valid"`
		Rails map[string]map[string]struct {
			Approval struct{ Policy, Timeout string } `json:"approval"`
			Git      struct {
				ProtectedBranches []string `json:"protected_branches"`
				Push              string   `json:"push"`
			} `json:"git"`
			Paths struct{ Deny []string } `json:"paths"`
		} `json:"rails"`
	}
	if err := json.Unmarshal(out, &result); err != nil {
		t.Fatalf("decode %s: %v", out, err)
	}
	plainRails, strict := result.Rails["plain"]["repo"], result.Rails["strict"]["repo"]
	if !result.Valid || plainRails.Approval.Policy != "by_risk" || plainRails.Approval.Timeout != "2h0m0s" ||
		len(plainRails.Paths.Deny) != 3 || plainRails.Git.Push != "deny" || len(plainRails.Git.ProtectedBranches) != 2 {
		t.Fatalf("plain rails = %+v in %s", plainRails, out)
	}
	if strict.Approval.Policy != "always" || len(strict.Paths.Deny) != 4 || strict.Paths.Deny[3] != "go.mod" {
		t.Fatalf("strict rails = %+v in %s", strict, out)
	}

	if err := ConfigCommand(t.Context(), adapters, nil, []string{"validate", path, "--yaml"}); err == nil {
		t.Fatal("unknown flag accepted")
	}
}

func captureRunStdout(t *testing.T, run func() error) []byte {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stdout
	os.Stdout = w
	runErr := run()
	os.Stdout = saved
	w.Close()
	data, err := io.ReadAll(r)
	if err != nil || runErr != nil {
		t.Fatalf("output %s, read %v, run %v", data, err, runErr)
	}
	return data
}

func TestErrorTextDropsARepeatedCode(t *testing.T) {
	t.Parallel()
	repeated := &client.APIError{StatusCode: http.StatusBadRequest, Code: "INPUT_INVALID", Message: "INPUT_INVALID at inputs.brief: required input is missing"}
	for _, tt := range []struct {
		name string
		err  error
		want string
	}{
		{"code in the message", repeated, "INPUT_INVALID at inputs.brief: required input is missing"},
		{"plain message", &client.APIError{StatusCode: http.StatusNotFound, Code: "NOT_FOUND", Message: "task t_1 does not exist"}, "NOT_FOUND: task t_1 does not exist"},
		{"code only inside a word", &client.APIError{Code: "CONFLICT", Message: "CONFLICTING state"}, "CONFLICT: CONFLICTING state"},
		{"wrapped keeps its context", fmt.Errorf("submit: %w", repeated), "submit: INPUT_INVALID: INPUT_INVALID at inputs.brief: required input is missing"},
		{"not an API error", errors.New("boom"), "boom"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := ErrorText(tt.err); got != tt.want {
				t.Fatalf("ErrorText = %q, want %q", got, tt.want)
			}
		})
	}
	if got := ExitStatus(repeated); got != 2 {
		t.Fatalf("exit status = %d, want 2", got)
	}
}

func TestDaemonDownNamesTheCommandToStartIt(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	defaultDir, err := client.DefaultStateDir()
	if err != nil {
		t.Fatal(err)
	}
	missing := &client.TransportError{Err: &net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("connect", syscall.ENOENT)}}
	refused := &client.TransportError{Err: &net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}}
	timedOut := &client.TransportError{Err: os.ErrDeadlineExceeded}
	for _, tt := range []struct {
		name     string
		err      error
		stateDir string
		want     string
	}{
		{"socket missing, default directory", missing, defaultDir, "the daemon is not running; start it with: goworker serve"},
		{"socket refuses, default directory", refused, defaultDir, "the daemon is not running; start it with: goworker serve"},
		{"another directory", missing, "/srv/gw", "the daemon is not running for the state directory /srv/gw; start it with: goworker --state-dir /srv/gw serve"},
		{"directory that needs quoting", refused, "/srv/my gw", "the daemon is not running for the state directory /srv/my gw; start it with: goworker --state-dir '/srv/my gw' serve"},
		{"wrapped in context", fmt.Errorf("list: %w", missing), "/srv/gw", "the daemon is not running for the state directory /srv/gw; start it with: goworker --state-dir /srv/gw serve"},
		{"any other transport failure", timedOut, "/srv/gw", timedOut.Error()},
		{"not a transport failure", errors.New("boom"), "/srv/gw", "boom"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := DaemonDown(tt.err, tt.stateDir)
			if got.Error() != tt.want {
				t.Fatalf("DaemonDown = %q, want %q", got, tt.want)
			}
			if ExitStatus(got) != ExitStatus(tt.err) || !errors.Is(got, errors.Unwrap(tt.err)) && !errors.Is(got, tt.err) {
				t.Fatalf("exit %d, wrapped = %v; want the original error kept (exit %d)", ExitStatus(got), errors.Is(got, tt.err), ExitStatus(tt.err))
			}
		})
	}
	if got := ExitStatus(DaemonDown(missing, "/srv/gw")); got != 5 {
		t.Fatalf("exit status = %d, want 5", got)
	}
	var transport *client.TransportError
	if !errors.As(DaemonDown(missing, "/srv/gw"), &transport) || !errors.Is(DaemonDown(missing, "/srv/gw"), syscall.ENOENT) {
		t.Fatal("the transport error and its cause must stay reachable")
	}
}

func TestPrintWarnings(t *testing.T) {
	tests := []struct {
		name     string
		warnings []string
		want     string
	}{
		{"none", nil, ""},
		{"one", []string{"project p has no check"}, "warning: project p has no check\n"},
		{"several, in order", []string{"b", "a"}, "warning: b\nwarning: a\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout string
			stderr := captureStderr(t, func() { stdout = captureStdout(t, func() { printWarnings(tt.warnings) }) })
			if stderr != tt.want || stdout != "" {
				t.Errorf("stderr = %q, stdout = %q, want %q and nothing on stdout", stderr, stdout, tt.want)
			}
		})
	}
}

func TestInputFilesWithByteOrderMark(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		content string
		wantErr bool
	}{
		{"plain", `{"a":1}`, false},
		{"byte order mark and CRLF", "\ufeff{\"a\":1}\r\n", false},
		{"empty", "", true},
		{"only a byte order mark", "\ufeff", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "input.json")
			if err := os.WriteFile(path, []byte(tt.content), 0o600); err != nil {
				t.Fatal(err)
			}
			data, err := readInput(path)
			if (err != nil) != tt.wantErr {
				t.Fatalf("readInput error = %v, want error %t", err, tt.wantErr)
			}
			if err == nil && !json.Valid(data) {
				t.Fatalf("data = %q", data)
			}
			feedback, err := ReadFeedback(path)
			if err != nil || strings.HasPrefix(feedback, "\ufeff") {
				t.Fatalf("feedback = %q, %v: want no byte order mark", feedback, err)
			}
		})
	}
	if _, err := readInput(t.TempDir()); err == nil {
		t.Fatal("a directory was accepted as input")
	}
}
