package agents

import (
	"bytes"
	"context"
	"encoding/json"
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
	for part := range strings.SplitSeq(line, "\n") {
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
	probe := providerProbe{runner: runner, provider: provider, path: path, home: home}
	version := make(chan *string, 1)
	go func() { version <- probe.version(ctx) }()
	result.Auth = probe.auth(ctx)
	result.Version = <-version
	return result
}

// providerProbe runs the connection checks of one installed provider.
type providerProbe struct {
	runner               probeRunner
	provider, path, home string
}

// run runs the provider with args and returns its output, which stays empty
// unless capture is set. ok says that it ended by itself within the limits.
func (p providerProbe) run(ctx context.Context, capture bool, args ...string) (output string, code int, ok bool) {
	out := &probeOutput{}
	spec := p.spec(args)
	spec.Timeout = p.runner.timeout
	if capture {
		spec.Stdout = out
	}
	// agy prints its help on stderr, so its help check reads both streams.
	if p.provider == "antigravity" && len(args) == 2 && args[1] == "--help" {
		spec.Stderr = out
	}
	outcome, err := process.Run(ctx, spec)
	return out.buf.String(), outcome.ExitCode(), err == nil && outcome.Err() == nil && !out.overflow
}

func (p providerProbe) spec(args []string) process.Spec {
	spec := process.Spec{Argv: append([]string{p.path}, args...), Dir: p.home, TermGrace: 250 * time.Millisecond, KillWait: 500 * time.Millisecond, PipeDelay: 250 * time.Millisecond}
	if p.provider == "codex" {
		spec.EnvKeys = []string{"CODEX_HOME"}
	}
	return spec
}

func (p providerProbe) version(ctx context.Context) *string {
	output, code, ok := p.run(ctx, true, "--version")
	if !ok || code != 0 {
		return nil
	}
	switch p.provider {
	case "codex":
		return ParseVersion(output, "codex-cli ", "")
	case "claude":
		return ParseVersion(output, "", " (Claude Code)")
	default:
		return ParseVersion(output, "", "")
	}
}

// statusFlag finds --status as a whole flag in a help text.
var statusFlag = regexp.MustCompile(`(^|[^[:alnum:]_-])--status([^[:alnum:]_-]|$)`)

// auth asks the provider whether somebody is signed in.
func (p providerProbe) auth(ctx context.Context) AuthState {
	var code int
	var ok bool
	switch p.provider {
	case "codex":
		_, code, ok = p.run(ctx, false, "login", "status")
	case "claude":
		output, code, ok := p.run(ctx, true, "auth", "status", "--json")
		if !ok || (code != 0 && code != 1) {
			return AuthUnknown
		}
		return claudeAuth(output, code)
	case "antigravity":
		help, helpCode, helpOK := p.run(ctx, true, "login", "--help")
		if !helpOK || helpCode != 0 || !statusFlag.MatchString(help) {
			return AuthUnknown
		}
		_, code, ok = p.run(ctx, false, "login", "--status")
	}
	switch {
	case ok && code == 0:
		return AuthSignedIn
	case ok && code == 1:
		return AuthSignedOut
	default:
		return AuthUnknown
	}
}

// claudeAuth reads the JSON status of Claude. A session counts only when the
// exit status agrees with it.
func claudeAuth(output string, code int) AuthState {
	var status map[string]json.RawMessage
	var loggedIn *bool
	if json.Unmarshal([]byte(output), &status) != nil || json.Unmarshal(status["loggedIn"], &loggedIn) != nil || loggedIn == nil {
		return AuthUnknown
	}
	switch {
	case !*loggedIn:
		return AuthSignedOut
	case code == 0:
		return AuthSignedIn
	default:
		return AuthUnknown
	}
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
