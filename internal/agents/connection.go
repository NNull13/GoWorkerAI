package agents

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
)

// AuthState describes the authentication state reported by a provider.
type AuthState string

// What a provider says about its session. AuthUnknown is any other answer.
const (
	AuthSignedIn  AuthState = "signed_in"
	AuthSignedOut AuthState = "signed_out"
	AuthUnknown   AuthState = "unknown"
)

// Connection contains the sanitized result of a provider probe.
type Connection struct {
	Installed bool
	Version   *string
	Auth      AuthState
}

var versionPattern = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(?:-(?:alpha|beta|rc|dev|nightly)(?:\.[0-9]+)?)?$`)

// ParseVersion extracts a version from the first nonblank output line.
func ParseVersion(line, prefix, suffix string) *string {
	for _, part := range strings.Split(line, "\n") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if !strings.HasPrefix(part, prefix) || !strings.HasSuffix(part, suffix) || len(part) < len(prefix)+len(suffix) {
			return nil
		}
		part = strings.TrimSuffix(strings.TrimPrefix(part, prefix), suffix)
		if len(part) > 64 || !versionPattern.MatchString(part) {
			return nil
		}
		return &part
	}
	return nil
}

// Probe runs the fixed connection checks for a provider executable.
func Probe(ctx context.Context, executable, provider string) Connection {
	return (probeRunner{timeout: 3 * time.Second}).probe(ctx, executable, provider)
}

type probeRunner struct{ timeout time.Duration }

func (runner probeRunner) probe(ctx context.Context, executable, provider string) (result Connection) {
	result = Connection{Auth: AuthUnknown}
	path, err := exec.LookPath(executable)
	if err != nil {
		return result
	}
	result.Installed = true
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return result
	}
	run := func(capture bool, args ...string) (string, int, bool) {
		out := &probeOutput{}
		spec := process.Spec{Argv: append([]string{path}, args...), Dir: home, Stdout: out, Timeout: runner.timeout, TermGrace: 250 * time.Millisecond, KillWait: 500 * time.Millisecond, PipeDelay: 250 * time.Millisecond}
		if !capture {
			spec.Stdout = nil
		}
		// agy prints its help on stderr, so its help check reads both streams.
		if provider == "antigravity" && len(args) == 2 && args[1] == "--help" {
			spec.Stderr = out
		}
		if provider == "codex" {
			spec.EnvKeys = []string{"CODEX_HOME"}
		}
		outcome, err := process.Run(ctx, spec)
		return out.buf.String(), outcome.ExitCode(), err == nil && outcome.Err() == nil && !out.overflow
	}
	versionDone := make(chan *string, 1)
	go func() {
		version, code, ok := run(true, "--version")
		var parsed *string
		if ok && code == 0 {
			switch provider {
			case "codex":
				parsed = ParseVersion(version, "codex-cli ", "")
			case "claude":
				parsed = ParseVersion(version, "", " (Claude Code)")
			default:
				parsed = ParseVersion(version, "", "")
			}
		}
		versionDone <- parsed
	}()
	defer func() { result.Version = <-versionDone }()
	var code int
	var ok bool
	switch provider {
	case "codex":
		_, code, ok = run(false, "login", "status")
	case "claude":
		var raw string
		raw, code, ok = run(true, "auth", "status", "--json")
		if ok && (code == 0 || code == 1) {
			var obj map[string]json.RawMessage
			decoder := json.NewDecoder(strings.NewReader(raw))
			if decoder.Decode(&obj) == nil && obj != nil {
				var extra any
				if errors.Is(decoder.Decode(&extra), io.EOF) {
					var logged bool
					v := obj["loggedIn"]
					if string(v) != "null" && json.Unmarshal(v, &logged) == nil {
						if logged && code == 0 {
							result.Auth = AuthSignedIn
						}
						if !logged {
							result.Auth = AuthSignedOut
						}
					}
				}
			}
		}
		return result
	case "antigravity":
		var help string
		help, code, ok = run(true, "login", "--help")
		if !ok || code != 0 || !regexp.MustCompile(`(^|[^[:alnum:]_-])--status([^[:alnum:]_-]|$)`).MatchString(help) {
			return result
		}
		_, code, ok = run(false, "login", "--status")
	}
	if ok {
		if code == 0 {
			result.Auth = AuthSignedIn
		}
		if code == 1 {
			result.Auth = AuthSignedOut
		}
	}
	return result
}

type probeOutput struct {
	buf      bytes.Buffer
	overflow bool
}

func (p *probeOutput) Write(b []byte) (int, error) {
	n := len(b)
	remaining := 16384 - p.buf.Len()
	if n > remaining {
		p.overflow = true
		b = b[:remaining]
	}
	_, _ = p.buf.Write(b)
	return n, nil
}
