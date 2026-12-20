//go:build unix

// Package codex is an agent adapter for the Codex CLI. It runs
// "codex -a never -c approval_policy=\"never\" exec --json --sandbox MODE
// [--model M] -" in the step
// workspace with the prompt on standard input. No shell is involved.
//
// Codex must be authenticated through its own config under CODEX_HOME or HOME:
// the child gets only the environment allowlist of package process plus
// CODEX_HOME. The
// sandbox is enforced by Codex, not by this package.
//
// Event mapping: thread.started becomes a session event, a completed
// agent_message item becomes a message event, a started command_execution item
// a tool_call and its completion a tool_result, a completed file_change item a
// file_change, turn.completed with usage a usage event, turn.failed and error
// error events. Other well-formed events and lines that are not JSON become
// message events carrying the raw line. A transient error followed by
// turn.completed does not fail the run. Usage covers input, cached input,
// output and reasoning tokens; Codex reports no cost, so cost is unknown.
package codex

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/NNull13/GoWorkerAI/internal/agents"
	"github.com/NNull13/GoWorkerAI/internal/platform/process"
)

// ErrIncomplete means Codex exited 0 without a successful turn.completed event.
var ErrIncomplete = errors.New("codex ended without turn.completed")

const (
	defaultTimeout = 30 * time.Minute
	versionTimeout = 10 * time.Second
)

// envKeys are the extra parent environment keys the codex child may see.
var envKeys = []string{"CODEX_HOME"}

// Agent is the Codex adapter.
type Agent struct{ executable string }

var _ agents.Agent = (*Agent)(nil)

// New returns a Codex agent. An empty executable means codex from PATH;
// otherwise it must be an absolute path.
func New(executable string) (*Agent, error) {
	if executable != "" && !filepath.IsAbs(executable) {
		return nil, fmt.Errorf("codex: executable %q must be an absolute path", executable)
	}
	return &Agent{executable: executable}, nil
}

// Run executes one Codex turn. Sandbox is "read-only" (default) or
// "workspace-write"; "workspace" is accepted as an alias for the latter.
func (a *Agent) Run(ctx context.Context, step agents.Step, sink func(agents.Event)) (res agents.Result, err error) {
	res.ExitCode = -1
	argv, err := a.argv(step)
	if err == nil {
		err = process.CheckDir(step.Workspace)
	}
	if err != nil {
		return res, err
	}
	log, err := process.OpenLog(step.LogPath, 0)
	if err != nil {
		return res, err
	}
	p := newParser(sink)
	c := process.NewCapture(log, p.lines.Write)
	timeout := cmp.Or(step.Timeout, defaultTimeout)
	c.Log(fmt.Appendf(nil, "adapter: codex\nargv: %q\nworkspace: %s\nprompt: %d bytes\ntimeout: %s\n---\n",
		argv, step.Workspace, len(step.Prompt), timeout))

	o, err := process.Run(ctx, process.Spec{
		Argv: argv, Dir: step.Workspace, Stdin: step.Prompt, Timeout: timeout,
		Stdout: c.Stdout(), Stderr: c.Stderr(), EnvKeys: envKeys,
	})
	if err != nil {
		c.Finish(err.Error(), nil)
		return res, err
	}
	_, errs := c.Finish(o.Status(), p.lines.Flush)
	res.ExitCode = o.ExitCode()
	res.Message = process.Clip(strings.TrimSpace(p.message), process.TailLimit)
	res.SessionID = p.session
	res.Usage = p.usage
	res.Output = summary(p, errs, o.Status())
	if err = agents.FromProcess(o.Err()); err == nil && res.ExitCode == 0 && !p.ok() {
		err = ErrIncomplete
	}
	return res, err
}

func summary(p *parser, errs, status string) string {
	var b strings.Builder
	if m := strings.TrimSpace(p.message); m != "" {
		b.WriteString(process.Clip(m, process.TailLimit) + "\n")
	}
	b.WriteString("[codex] " + p.status() + "\n")
	if errs = strings.TrimSpace(errs); errs != "" && !p.ok() {
		b.WriteString("[stderr]\n" + errs + "\n")
	}
	b.WriteString("[status] " + status)
	return process.Clip(b.String(), process.OutputLimit)
}

func (a *Agent) argv(s agents.Step) ([]string, error) {
	sandbox := cmp.Or(s.Sandbox, "read-only")
	if sandbox == "workspace" { // the manifest's native shell mode
		sandbox = "workspace-write"
	}
	switch {
	case s.Timeout < 0:
		return nil, errors.New("codex: negative timeout")
	case s.Prompt == "":
		return nil, errors.New("codex: needs a prompt")
	case sandbox != "read-only" && sandbox != "workspace-write":
		return nil, fmt.Errorf("codex: unsupported sandbox %q", s.Sandbox)
	case s.Model != "" && !validModel(s.Model):
		return nil, fmt.Errorf("codex: invalid model %q", s.Model)
	}
	path, err := lookPath(a.executable)
	if err != nil {
		return nil, err
	}
	argv := []string{path, "-a", "never", "-c", `approval_policy="never"`, "exec", "--json", "--sandbox", sandbox}
	if s.Model != "" {
		argv = append(argv, "--model", s.Model)
	}
	return append(argv, "-"), nil
}

func lookPath(exe string) (string, error) {
	path, err := exec.LookPath(cmp.Or(exe, "codex"))
	if err != nil {
		return "", fmt.Errorf("codex: %w", err)
	}
	return path, nil
}

func validModel(m string) bool {
	if strings.HasPrefix(m, "-") {
		return false
	}
	for _, r := range m {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// Auth reports whether Codex is logged in by running "codex login status",
// which spends no tokens. It returns "authenticated" or "not authenticated";
// any other outcome (missing subcommand, timeout, start failure) is an error
// and the caller should report the state as unknown.
func Auth(ctx context.Context, executable string) (string, error) {
	if executable != "" && !filepath.IsAbs(executable) {
		return "", fmt.Errorf("codex: executable %q must be an absolute path", executable)
	}
	path, err := lookPath(executable)
	if err != nil {
		return "", err
	}
	c := process.NewCapture(nil, nil)
	o, err := process.Run(ctx, process.Spec{
		Argv: []string{path, "login", "status"}, Timeout: versionTimeout,
		Stdout: c.Stdout(), Stderr: c.Stderr(), EnvKeys: envKeys,
	})
	if err != nil {
		return "", err
	}
	_, errs := c.Finish(o.Status(), nil)
	if err = agents.FromProcess(o.Err()); err != nil {
		return "", err
	}
	switch o.ExitCode() {
	case 0:
		return "authenticated", nil
	case 1:
		return "not authenticated", nil
	}
	return "", fmt.Errorf("codex: login status: %s: %s", o.Status(), process.Clip(strings.TrimSpace(errs), 200))
}

// Version runs "executable --version" and returns the first line it prints.
// An empty executable means codex from PATH.
func Version(ctx context.Context, executable string) (v string, err error) {
	if executable != "" && !filepath.IsAbs(executable) {
		return "", fmt.Errorf("codex: executable %q must be an absolute path", executable)
	}
	path, err := lookPath(executable)
	if err != nil {
		return "", err
	}
	c := process.NewCapture(nil, nil)
	o, err := process.Run(ctx, process.Spec{
		Argv: []string{path, "--version"}, Timeout: versionTimeout,
		Stdout: c.Stdout(), Stderr: c.Stderr(), EnvKeys: envKeys,
	})
	if err != nil {
		return "", err
	}
	out, errs := c.Finish(o.Status(), nil)
	if err = agents.FromProcess(o.Err()); err != nil {
		return "", err
	}
	if o.ExitCode() != 0 {
		return "", fmt.Errorf("codex: %s --version: %s: %s", path, o.Status(), strings.TrimSpace(errs))
	}
	v, _, _ = strings.Cut(strings.TrimSpace(out), "\n")
	if v = strings.TrimSpace(v); v == "" {
		return "", fmt.Errorf("codex: %s --version printed nothing", path)
	}
	return v, nil
}
