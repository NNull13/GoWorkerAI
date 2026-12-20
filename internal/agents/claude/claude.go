//go:build unix

// Package claude is an agent adapter for Claude Code. It runs
//
//	claude -p --output-format stream-json --verbose --permission-mode dontAsk
//	  --allowedTools Read,Grep,Glob
//	  --disallowedTools Bash,Edit,Write,NotebookEdit,WebFetch,WebSearch
//	  --strict-mcp-config [--model M]
//
// in the step workspace with the prompt on standard input. No shell is
// involved. Only the read-only shell is supported until the access policy
// allows edits: dontAsk denies every tool that is not allowed, and the
// disallowed list is a second barrier. --strict-mcp-config with no
// --mcp-config keeps the user's MCP servers out of the run.
//
// Claude must be signed in through its own config under HOME; the child gets
// only the environment allowlist of package process. ANTHROPIC_API_KEY is not
// passed. Read and Grep are not confined to the workspace by the CLI.
//
// Event mapping: the init event becomes a session event, assistant text
// becomes a message, tool_use and tool_result blocks become tool_call and
// tool_result events, and the final result event becomes a usage event (with
// cost when the stream reports it) or an error event. Rate limit and other
// system events are dropped; unknown events and lines that are not JSON
// become message events carrying the raw line.
package claude

import (
	"cmp"
	"context"
	"encoding/json"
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

// Name is the adapter name profiles use.
const Name = "claude"

// ErrIncomplete means Claude exited 0 without a successful result event.
var ErrIncomplete = errors.New("claude ended without a successful result")

const (
	defaultTimeout = 30 * time.Minute
	versionTimeout = 10 * time.Second
	readOnly       = "read-only"
)

// Agent is the Claude Code adapter.
type Agent struct{ executable string }

var _ agents.Agent = (*Agent)(nil)

// New returns a Claude agent. An empty executable means claude from PATH;
// otherwise it must be an absolute path.
func New(executable string) (*Agent, error) {
	if err := checkExecutable(executable); err != nil {
		return nil, err
	}
	return &Agent{executable: executable}, nil
}

func checkExecutable(exe string) error {
	if exe != "" && !filepath.IsAbs(exe) {
		return fmt.Errorf("claude: executable %q must be an absolute path", exe)
	}
	return nil
}

// Run executes one Claude turn. Sandbox must be empty or "read-only".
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
	c.Log(fmt.Appendf(nil, "adapter: claude\nargv: %q\nworkspace: %s\nprompt: %d bytes\ntimeout: %s\n---\n",
		argv, step.Workspace, len(step.Prompt), timeout))

	o, err := process.Run(ctx, process.Spec{
		Argv: argv, Dir: step.Workspace, Stdin: step.Prompt, Timeout: timeout,
		Stdout: c.Stdout(), Stderr: c.Stderr(),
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
		err = fmt.Errorf("%w: %s", ErrIncomplete, cmp.Or(process.Clip(p.failure, 300), "missing result"))
	}
	return res, err
}

func summary(p *parser, errs, status string) string {
	var b strings.Builder
	if m := strings.TrimSpace(p.message); m != "" {
		b.WriteString(process.Clip(m, process.TailLimit) + "\n")
	}
	b.WriteString("[claude] " + p.status() + "\n")
	if errs = strings.TrimSpace(errs); errs != "" && !p.ok() {
		b.WriteString("[stderr]\n" + errs + "\n")
	}
	b.WriteString("[status] " + status)
	return process.Clip(b.String(), process.OutputLimit)
}

func (a *Agent) argv(s agents.Step) ([]string, error) {
	switch {
	case s.Timeout < 0:
		return nil, errors.New("claude: negative timeout")
	case s.Prompt == "":
		return nil, errors.New("claude: needs a prompt")
	case cmp.Or(s.Sandbox, readOnly) != readOnly:
		return nil, fmt.Errorf("claude: edit access arrives with the access policy; shell %q is not supported", s.Sandbox)
	case s.Model != "" && !validModel(s.Model):
		return nil, fmt.Errorf("claude: invalid model %q", s.Model)
	}
	path, err := lookPath(a.executable)
	if err != nil {
		return nil, err
	}
	argv := []string{
		path, "-p", "--output-format", "stream-json", "--verbose",
		"--permission-mode", "dontAsk",
		"--allowedTools", "Read,Grep,Glob",
		"--disallowedTools", "Bash,Edit,Write,NotebookEdit,WebFetch,WebSearch",
		"--strict-mcp-config",
		// Settings from the workspace (project and local) can define hooks
		// and permission rules, and -p skips the workspace trust prompt, so
		// only the operator's user settings load. Sessions are not saved.
		"--setting-sources", "user",
		"--no-session-persistence",
	}
	if s.Model != "" {
		argv = append(argv, "--model", s.Model)
	}
	return argv, nil
}

func lookPath(exe string) (string, error) {
	path, err := exec.LookPath(cmp.Or(exe, "claude"))
	if err != nil {
		return "", fmt.Errorf("claude: %w", err)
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

// Version runs "executable --version" and returns the first line it prints.
// An empty executable means claude from PATH.
func Version(ctx context.Context, executable string) (string, error) {
	out, errs, code, path, err := runShort(ctx, executable, "--version")
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", fmt.Errorf("claude: %s --version: exit %d: %s", path, code, strings.TrimSpace(errs))
	}
	v, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
	if v = strings.TrimSpace(v); v == "" {
		return "", fmt.Errorf("claude: %s --version printed nothing", path)
	}
	return v, nil
}

// AuthStatus reports whether Claude is signed in, without spending tokens and
// without revealing the account: "logged in (claude.ai)", "not logged in", or
// "unknown" when the CLI's answer cannot be read.
func AuthStatus(ctx context.Context, executable string) (string, error) {
	out, _, _, _, err := runShort(ctx, executable, "auth", "status", "--json")
	if err != nil {
		return "unknown", err
	}
	var st struct {
		LoggedIn   *bool  `json:"loggedIn"`
		AuthMethod string `json:"authMethod"`
	}
	if json.Unmarshal([]byte(out), &st) != nil || st.LoggedIn == nil {
		return "unknown", nil
	}
	switch {
	case !*st.LoggedIn:
		return "not logged in", nil
	case st.AuthMethod != "":
		return "logged in (" + process.Clip(st.AuthMethod, 40) + ")", nil
	}
	return "logged in", nil
}

// runShort runs the CLI with args, bounded by versionTimeout.
func runShort(ctx context.Context, executable string, args ...string) (out, errs string, code int, path string, err error) {
	if err = checkExecutable(executable); err != nil {
		return
	}
	if path, err = lookPath(executable); err != nil {
		return
	}
	c := process.NewCapture(nil, nil)
	o, err := process.Run(ctx, process.Spec{
		Argv: append([]string{path}, args...), Timeout: versionTimeout,
		Stdout: c.Stdout(), Stderr: c.Stderr(),
	})
	if err != nil {
		return
	}
	out, errs = c.Finish(o.Status(), nil)
	return out, errs, o.ExitCode(), path, agents.FromProcess(o.Err())
}
