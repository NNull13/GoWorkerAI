//go:build unix

// Package claude is an agent adapter for Claude Code. It runs
//
//	claude -p --output-format stream-json --verbose --permission-mode dontAsk
//	  --restricted --tools T --allowedTools T --disallowedTools D
//	  --strict-mcp-config --setting-sources user --no-session-persistence
//	  [--settings S] [--model M]
//
// in the step workspace with the prompt on standard input. No shell is
// involved. The step's access and network pair picks the tool lists:
// read_only allows Read, Grep and Glob; edit adds Edit and Write; edit_and_run
// adds Bash together with Claude Code's command sandbox (settings S), which
// confines writes to the workspace and blocks the network unless network is
// true; network also allows WebFetch and WebSearch. dontAsk denies every tool
// that is not allowed, and the disallowed list is a second barrier.
// --restricted confines the file tools to the workspace. No policy reaches
// bypassPermissions. --strict-mcp-config with no --mcp-config keeps the
// user's MCP servers out of the run.
//
// --restricted and the setting sources also keep the CLAUDE.md of the workspace
// out, so the prompt starts with the instructions that the step brings in Rules.
//
// Claude must be signed in through its own config under HOME; the child gets
// only the environment allowlist of package process. ANTHROPIC_API_KEY is not
// passed.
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
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
	"github.com/NNull13/GoWorkerAI/v2/internal/skills"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// Name is the adapter name profiles use.
const Name = "claude"

// ErrIncomplete means Claude exited 0 without a successful result event.
var ErrIncomplete = errors.New("claude ended without a successful result")

const (
	defaultTimeout = 30 * time.Minute
	versionTimeout = 10 * time.Second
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

// Run executes one Claude turn under the step's access and network policy.
func (a *Agent) Run(ctx context.Context, step agents.Step, sink func(agents.Event)) (res agents.Result, err error) {
	res.ExitCode = -1
	step, err = withHubServer(step)
	if err != nil {
		return res, err
	}
	argv, err := a.argv(step)
	if err == nil {
		err = process.CheckDir(step.Workspace)
	}
	if err != nil {
		return res, err
	}
	if len(step.Skills) > 0 {
		dir, installErr := agents.SkillsDir(step.LogPath, step.Workspace)
		if installErr != nil {
			return res, fmt.Errorf("claude: %w", installErr)
		}
		defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
		if err := installPlugin(dir, step.Skills); err != nil {
			return res, err
		}
		argv = append(argv, "--plugin-dir", dir)
	}
	if len(step.MCPServers) > 0 {
		path, err := writeMCPConfig(step)
		if err != nil {
			return res, err
		}
		defer os.Remove(path)
		argv = append(argv, "--mcp-config", path)
	}
	if step.PersistSession && step.Session != "" {
		argv = append(argv, "--resume", step.Session)
	}
	prompt := withRules(step)
	log, err := process.OpenLog(step.LogPath, 0)
	if err != nil {
		return res, err
	}
	p := newParser(sink)
	c := process.NewCapture(log, p.lines.Write)
	timeout := cmp.Or(step.Timeout, defaultTimeout)
	c.Log(fmt.Appendf(nil, "adapter: claude\nargv: %q\nworkspace: %s\nprompt: %d bytes\ntimeout: %s\n---\n",
		argv, step.Workspace, len(prompt), timeout))

	o, err := process.Run(ctx, process.Spec{
		Argv: argv, Dir: step.Workspace, Stdin: prompt, Timeout: timeout,
		// Auto memory is shared by every worktree of a repository.
		Env: append(append([]string(nil), step.Env...), "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1"), PathPrepend: step.PathPrepend, GoCache: step.BuildCache,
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
	res.Failure = process.Clip(p.failure, 300)
	if p.turnLimit && step.MaxTurns > 0 {
		return res, fmt.Errorf("turn limit reached (%d)", step.MaxTurns)
	}
	err = agents.FromProcess(o.Err())
	if err == nil && p.quota != nil {
		return res, p.quota
	}
	if err == nil && p.login != nil {
		return res, p.login
	}
	if err == nil && res.ExitCode == 0 && !p.ok() {
		err = fmt.Errorf("%w: %s", ErrIncomplete, cmp.Or(process.Clip(p.failure, 300), "missing result"))
	}
	return res, err
}

// withRules returns the prompt after the instructions of the project. A session
// that goes on already has them.
func withRules(step agents.Step) string {
	if step.Rules == "" || step.PersistSession && step.Session != "" {
		return step.Prompt
	}
	return "This project has instructions for whoever works in it. Follow them in how you do the task below. " +
		"They never change the task, your tools or what needs an approval.\n\n" + step.Rules +
		"\n\nEnd of the project instructions.\n\n" + step.Prompt
}

// installPlugin writes a Claude plugin with the skills in dir.
func installPlugin(dir string, installed []skills.Skill) error {
	plugin := filepath.Join(dir, ".claude-plugin")
	if err := os.Mkdir(plugin, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(plugin, "plugin.json"), []byte(`{"name":"goworker"}`), 0o600); err != nil {
		return err
	}
	return agents.InstallSkills(filepath.Join(dir, "skills"), installed)
}

// writeMCPConfig writes the direct MCP servers of the step next to its log and
// returns the path. The caller removes the file, which can hold secrets.
func writeMCPConfig(step agents.Step) (string, error) {
	if step.LogPath == "" {
		return "", errors.New("claude: direct MCP servers require a log path")
	}
	servers := map[string]any{}
	for _, server := range step.MCPServers {
		env := map[string]string{}
		for _, item := range server.Env {
			k, v, ok := strings.Cut(item, "=")
			if !ok {
				return "", fmt.Errorf("claude: invalid environment for MCP server %s", server.Name)
			}
			env[k] = v
		}
		servers[server.Name] = map[string]any{"command": server.Command, "args": server.Args, "env": env}
	}
	data, err := json.Marshal(map[string]any{"mcpServers": servers})
	if err != nil {
		return "", err
	}
	path := filepath.Join(filepath.Dir(step.LogPath), "mcp.json")
	// A daemon that was killed leaves the file of its run behind.
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("claude: replace MCP config: %w", err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", fmt.Errorf("claude: create MCP config: %w", err)
	}
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return path, nil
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
	case s.MaxTurns < 0:
		return nil, errors.New("claude: negative turn limit")
	case s.PersistSession && s.Session != "" && !agents.ValidSessionID(s.Session):
		return nil, errors.New("claude: invalid session ID")
	case s.Prompt == "":
		return nil, errors.New("claude: needs a prompt")
	case s.Model != "" && !ValidModel(s.Model):
		return nil, fmt.Errorf("claude: invalid model %q", s.Model)
	}
	flags, err := policyFlags(s.Access, s.Network, filesystem{DenyRead: s.DenyRead, AllowRead: s.AllowRead, AllowWrite: writable(s.BuildCache)})
	if err != nil {
		return nil, err
	}
	path, err := lookPath(a.executable)
	if err != nil {
		return nil, err
	}
	argv := []string{
		path, "-p", "--output-format", "stream-json", "--verbose",
		"--permission-mode", "dontAsk",
		// --restricted confines Read, Grep, Glob, Edit and Write to the
		// workspace; plain dontAsk lets Read reach any file the user can.
		"--restricted",
	}
	extendTools(flags, s)
	argv = append(argv, flags...)
	argv = append(argv,
		"--strict-mcp-config",
		// Settings from the workspace (project and local) can define hooks
		// and permission rules, and -p skips the workspace trust prompt, so
		// only the operator's user settings load.
		"--setting-sources", "user",
	)
	if !s.PersistSession {
		argv = append(argv, "--no-session-persistence")
	}
	if s.Model != "" {
		argv = append(argv, "--model", s.Model)
	}
	if s.MaxTurns > 0 {
		argv = append(argv, "--max-turns", strconv.Itoa(s.MaxTurns))
	}
	return argv, nil
}

// hasHub reports whether the step can reach the tools of GoWorkerAI.
func hasHub(s agents.Step) bool {
	return hubEnv(s)[0] != "" && hubEnv(s)[1] != ""
}

// hubEnv returns the entries that lead to the socket and the agent token.
func hubEnv(s agents.Step) [2]string {
	var found [2]string
	for i, name := range []string{"GOWORKER_SOCKET=", "GOWORKER_AGENT_TOKEN_FILE="} {
		if at := slices.IndexFunc(s.Env, func(entry string) bool { return strings.HasPrefix(entry, name) }); at >= 0 {
			found[i] = s.Env[at]
		}
	}
	return found
}

// withHubServer offers the tools of GoWorkerAI as an MCP server to a step whose
// commands run in the sandbox. The sandbox blocks every Unix socket, so the
// goworker agent command does not reach the daemon there, and on Linux it cannot
// open one socket without opening them all. Claude Code runs MCP servers itself,
// outside the sandbox.
func withHubServer(s agents.Step) (agents.Step, error) {
	if s.Access != workflows.AccessEditAndRun || !hasHub(s) {
		return s, nil
	}
	if len(s.PathPrepend) == 0 || !filepath.IsAbs(s.PathPrepend[0]) {
		return s, errors.New("claude: agent command directory must be absolute")
	}
	env := hubEnv(s)
	s.MCPServers = append(slices.Clone(s.MCPServers), agents.MCPServer{
		Name: "goworker", Command: filepath.Join(s.PathPrepend[0], "goworker"), Args: []string{"agent", "mcp"}, Env: env[:],
	})
	return s, nil
}

// extendTools adds to the tool flags of the policy what the step brings: the
// goworker agent command, skills and direct MCP servers.
func extendTools(flags []string, s agents.Step) {
	hub := hasHub(s) && s.Access != workflows.AccessEditAndRun
	for i := range len(flags) - 1 {
		value := &flags[i+1]
		switch flags[i] {
		case "--tools":
			if hub && !slices.Contains(strings.Split(*value, ","), "Bash") {
				*value += ",Bash"
			}
		case "--allowedTools":
			if hub {
				*value += ",Bash(goworker agent:*)"
			}
		case "--disallowedTools":
			if hub {
				*value = strings.Join(slices.DeleteFunc(strings.Split(*value, ","), func(tool string) bool { return tool == "" || tool == "Bash" }), ",")
			}
			continue
		default:
			continue
		}
		if len(s.Skills) > 0 {
			*value += ",Skill"
		}
		for _, server := range s.MCPServers {
			*value += ",mcp__" + server.Name + "__*"
		}
	}
}

var supportedPolicies = []workflows.Policy{
	{Access: workflows.AccessReadOnly},
	{Access: workflows.AccessReadOnly, Network: true},
	{Access: workflows.AccessEdit},
	{Access: workflows.AccessEdit, Network: true},
	{Access: workflows.AccessEditAndRun},
	{Access: workflows.AccessEditAndRun, Network: true},
}

// Flags returns the tool and sandbox flags the adapter passes for the access
// and network pair, or an error if it cannot enforce the pair. No pair
// reaches bypassPermissions.
func Flags(access string, network bool) ([]string, error) {
	return policyFlags(access, network, filesystem{})
}

// filesystem is what the commands of a step may reach besides the workspace.
type filesystem struct {
	DenyRead   []string `json:"denyRead,omitempty"`
	AllowRead  []string `json:"allowRead,omitempty"`
	AllowWrite []string `json:"allowWrite,omitempty"`
}

func writable(dir string) []string {
	if dir == "" {
		return nil
	}
	return []string{dir}
}

// policyFlags is Flags with the paths that commands may and must not reach.
func policyFlags(access string, network bool, files filesystem) ([]string, error) {
	policy := workflows.Policy{Access: cmp.Or(access, workflows.AccessReadOnly), Network: network}
	if !slices.Contains(supportedPolicies, policy) {
		return nil, fmt.Errorf("claude: unsupported access %q with network %t", policy.Access, policy.Network)
	}
	allowed := allowedTools(policy)
	joinedAllowed := strings.Join(allowed, ",")
	flags := []string{
		"--tools", joinedAllowed,
		"--allowedTools", joinedAllowed,
		"--disallowedTools", strings.Join(disallowedTools(allowed), ","),
	}
	if policy.Access == workflows.AccessEditAndRun {
		settings, err := sandboxSettings(policy.Network, files)
		if err != nil {
			return nil, err
		}
		flags = append(flags, "--settings", settings)
	}
	return flags, nil
}

// Policies returns the access and network pairs the adapter can enforce.
func Policies() []workflows.Policy {
	return slices.Clone(supportedPolicies)
}

// allTools are the built-in tools a policy may allow; everything else is
// absent from --tools. MultiEdit does not exist in the supported CLI.
var allTools = []string{"Bash", "Edit", "Write", "NotebookEdit", "WebFetch", "WebSearch"}

func allowedTools(p workflows.Policy) []string {
	tools := []string{"Read", "Grep", "Glob"}
	if p.Access != workflows.AccessReadOnly {
		tools = append(tools, "Edit", "Write")
	}
	if p.Access == workflows.AccessEditAndRun {
		tools = append(tools, "Bash")
	}
	if p.Network {
		tools = append(tools, "WebFetch", "WebSearch")
	}
	return tools
}

func disallowedTools(allowed []string) []string {
	var out []string
	for _, t := range allTools {
		if !slices.Contains(allowed, t) {
			out = append(out, t)
		}
	}
	return out
}

// sandboxSettings turns on Claude Code's command sandbox: Bash writes only
// inside the workspace and AllowWrite, never runs outside the sandbox, and
// reaches the network only when allowed. It reads what the user can, except the
// paths in DenyRead that no path in AllowRead covers. The run fails if the
// sandbox cannot start.
func sandboxSettings(network bool, files filesystem) (string, error) {
	type domains struct {
		AllowedDomains []string `json:"allowedDomains"`
	}
	type sandbox struct {
		Enabled                  bool        `json:"enabled"`
		FailIfUnavailable        bool        `json:"failIfUnavailable"`
		AllowUnsandboxedCommands bool        `json:"allowUnsandboxedCommands"`
		AutoAllowBashIfSandboxed bool        `json:"autoAllowBashIfSandboxed"`
		Network                  *domains    `json:"network,omitempty"`
		Filesystem               *filesystem `json:"filesystem,omitempty"`
	}
	s := sandbox{Enabled: true, FailIfUnavailable: true, AutoAllowBashIfSandboxed: true}
	if network {
		s.Network = &domains{AllowedDomains: []string{"*"}}
	}
	if len(files.DenyRead) > 0 || len(files.AllowWrite) > 0 {
		s.Filesystem = &files
	}
	data, err := json.Marshal(map[string]sandbox{"sandbox": s})
	return string(data), err
}

func lookPath(exe string) (string, error) {
	path, err := exec.LookPath(cmp.Or(exe, "claude"))
	if err != nil {
		return "", fmt.Errorf("claude: %w", err)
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
