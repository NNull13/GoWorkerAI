//go:build unix

// Package codex is an agent adapter for the Codex CLI. It runs
// "codex -a never -c approval_policy=\"never\" --disable memories
// --disable external_agent_memory_import [-c sandbox_workspace_write.network_access=true]
// exec --json --ephemeral --sandbox MODE [--model M] -" in the step
// workspace with the prompt on standard input. No shell is involved.
//
// Codex must be authenticated through its own config under CODEX_HOME or HOME:
// the child gets only the environment allowlist of package process plus
// CODEX_HOME. The
// sandbox is enforced by Codex, not by this package. Codex still reads the
// user's config.toml, so MCP servers configured there join the run.
//
// Event mapping: thread.started becomes a session event, a completed
// agent_message item becomes a message event, a started command_execution item
// a tool_call and its completion a tool_result, a completed file_change item a
// file_change, and turn.completed with usage a usage event; turn.failed and
// error events become error events. Other well-formed events and lines that
// are not JSON become message events carrying the raw line. A transient error
// followed by turn.completed does not fail the run. Usage covers input, cached input,
// output and reasoning tokens; Codex reports no cost, so cost is unknown.
package codex

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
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

// Run executes one Codex turn under the step's access and network policy.
func (a *Agent) Run(ctx context.Context, step agents.Step, sink func(agents.Event)) (res agents.Result, err error) {
	res.ExitCode = -1
	argv, err := a.argv(step)
	if err == nil {
		err = process.CheckDir(step.Workspace)
	}
	if err != nil {
		return res, err
	}
	if len(step.Skills) > 0 {
		cleanup, installErr := installSkills(step)
		if installErr != nil {
			return res, fmt.Errorf("codex: install skills: %w", installErr)
		}
		defer func() { err = errors.Join(err, cleanup()) }()
	}
	log, err := process.OpenLog(step.LogPath, 0)
	if err != nil {
		return res, err
	}
	p := newParser(sink)
	c := process.NewCapture(log, p.lines.Write)
	timeout := cmp.Or(step.Timeout, defaultTimeout)
	prompt := step.PromptWithRules(step.PersistSession && step.Session != "")
	c.Log(fmt.Appendf(nil, "adapter: codex\nargv: %q\nworkspace: %s\nprompt: %d bytes\ntimeout: %s\n---\n",
		argv, step.Workspace, len(prompt), timeout))

	o, err := process.Run(ctx, process.Spec{
		Argv: argv, Dir: step.Workspace, Stdin: prompt, Timeout: timeout,
		Env: step.Env, PathPrepend: step.PathPrepend, GoCache: step.BuildCache,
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
	res.Output = summary(res.Message, p, errs, o.Status())
	res.Failure = process.Clip(p.failure, 300)
	err = agents.FromProcess(o.Err())
	if err == nil && p.quota != nil {
		return res, p.quota
	}
	if err == nil && p.login != nil {
		return res, p.login
	}
	if err == nil && p.lost {
		return res, fmt.Errorf("%w: an output line over %d KiB was discarded, so the response it may have carried is lost", ErrIncomplete, process.MaxLine>>10)
	}
	if err == nil && res.ExitCode == 0 && !p.ok() {
		err = ErrIncomplete
	}
	return res, err
}

func summary(message string, p *parser, errs, status string) string {
	var b strings.Builder
	if message != "" {
		b.WriteString(message + "\n")
	}
	b.WriteString("[codex] " + p.status() + "\n")
	if errs = strings.TrimSpace(errs); errs != "" && !p.ok() {
		b.WriteString("[stderr]\n" + errs + "\n")
	}
	b.WriteString("[status] " + status)
	return process.Clip(b.String(), process.OutputLimit)
}

func (a *Agent) argv(s agents.Step) ([]string, error) {
	switch {
	case s.Timeout < 0:
		return nil, errors.New("codex: negative timeout")
	case s.PersistSession && s.Session != "" && !agents.ValidSessionID(s.Session):
		return nil, errors.New("codex: invalid session ID")
	case s.Prompt == "":
		return nil, errors.New("codex: needs a prompt")
	case s.Model != "" && !ValidModel(s.Model):
		return nil, fmt.Errorf("codex: invalid model %q", s.Model)
	case s.Effort != "" && !slices.Contains(workflows.Efforts, s.Effort):
		return nil, fmt.Errorf("codex: invalid effort %q", s.Effort)
	}
	sandbox, config, err := policyFlags(s.Access, s.Network)
	if err != nil {
		return nil, err
	}
	if s.BuildCache != "" && sandbox == "workspace-write" {
		roots, _ := json.Marshal([]string{s.BuildCache})
		config = append(config, "-c", "sandbox_workspace_write.writable_roots="+string(roots))
	}
	if s.Effort != "" {
		config = append(config, "-c", "model_reasoning_effort="+strconv.Quote(s.Effort))
	}
	path, err := lookPath(a.executable)
	if err != nil {
		return nil, err
	}
	argv := append([]string{path, "-a", "never", "-c", `approval_policy="never"`, "--disable", "memories", "--disable", "external_agent_memory_import"}, config...)
	values := map[string]string{}
	for _, entry := range s.Env {
		k, v, ok := strings.Cut(entry, "=")
		if ok && (k == "GOWORKER_SOCKET" || k == "GOWORKER_AGENT_TOKEN_FILE") {
			values[k] = v
		}
	}
	if values["GOWORKER_SOCKET"] != "" && values["GOWORKER_AGENT_TOKEN_FILE"] != "" {
		if len(s.PathPrepend) == 0 || !filepath.IsAbs(s.PathPrepend[0]) {
			return nil, errors.New("codex: agent command directory must be absolute")
		}
		argv = append(argv, "-c", "mcp_servers.goworker.command="+strconv.Quote(filepath.Join(s.PathPrepend[0], "goworker")), "-c", `mcp_servers.goworker.args=["agent","mcp"]`, "-c", "mcp_servers.goworker.env={GOWORKER_SOCKET="+strconv.Quote(values["GOWORKER_SOCKET"])+",GOWORKER_AGENT_TOKEN_FILE="+strconv.Quote(values["GOWORKER_AGENT_TOKEN_FILE"])+"}", "-c", `mcp_servers.goworker.default_tools_approval_mode="approve"`)
	}
	for _, server := range s.MCPServers {
		if len(server.Env) > 0 {
			return nil, fmt.Errorf("codex: direct MCP server %s declares env, which is not supported", server.Name)
		}
		name, _ := json.Marshal(server.Name)
		command, _ := json.Marshal(server.Command)
		args, _ := json.Marshal(server.Args)
		if server.Args == nil {
			args = []byte("[]")
		}
		prefix := "mcp_servers." + string(name) + "."
		argv = append(argv, "-c", prefix+"command="+string(command), "-c", prefix+"args="+string(args), "-c", prefix+`default_tools_approval_mode="approve"`)
	}
	resume := s.PersistSession && s.Session != ""
	if resume {
		argv = append(argv, "-c", "sandbox_mode="+strconv.Quote(sandbox), "exec", "resume", "--json")
	} else {
		argv = append(argv, "exec", "--json")
		if !s.PersistSession {
			argv = append(argv, "--ephemeral")
		}
		argv = append(argv, "--sandbox", sandbox)
	}
	if s.Model != "" {
		argv = append(argv, "--model", s.Model)
	}
	if resume {
		argv = append(argv, s.Session)
	}
	return append(argv, "-"), nil
}

// policyFlags maps an access and network pair to the Codex sandbox mode and
// the extra -c overrides. Codex cannot write files without also running
// commands, so edit has no mapping, and its read-only sandbox has no network
// switch. No policy reaches danger-full-access.
func policyFlags(access string, network bool) (sandbox string, config []string, err error) {
	switch policy := (workflows.Policy{Access: cmp.Or(access, workflows.AccessReadOnly), Network: network}); policy {
	case workflows.Policy{Access: workflows.AccessReadOnly}:
		return "read-only", nil, nil
	case workflows.Policy{Access: workflows.AccessEditAndRun}:
		return "workspace-write", nil, nil
	case workflows.Policy{Access: workflows.AccessEditAndRun, Network: true}:
		return "workspace-write", []string{"-c", "sandbox_workspace_write.network_access=true"}, nil
	default:
		return "", nil, fmt.Errorf("codex: unsupported access %q with network %t", policy.Access, policy.Network)
	}
}

// Flags returns the policy flags the adapter passes for the access and
// network pair, or an error if it cannot enforce the pair.
func Flags(access string, network bool) ([]string, error) {
	sandbox, config, err := policyFlags(access, network)
	if err != nil {
		return nil, err
	}
	return append([]string{"--sandbox", sandbox}, config...), nil
}

// Policies returns the access and network pairs the adapter can enforce.
func Policies() []workflows.Policy {
	return []workflows.Policy{
		{Access: workflows.AccessReadOnly},
		{Access: workflows.AccessEditAndRun},
		{Access: workflows.AccessEditAndRun, Network: true},
	}
}

func lookPath(exe string) (string, error) {
	path, err := exec.LookPath(cmp.Or(exe, "codex"))
	if err != nil {
		return "", fmt.Errorf("codex: %w", err)
	}
	return path, nil
}

// ValidModel reports whether a model name is safe to pass as a CLI argument.
func ValidModel(m string) bool {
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
	if err := agents.FromProcess(o.Err()); err != nil {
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
	if err := agents.FromProcess(o.Err()); err != nil {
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
