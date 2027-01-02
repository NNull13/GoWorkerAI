// Package antigravity runs the agy CLI inside an OS sandbox.
package antigravity

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// Name is the manifest adapter name.
const Name = "antigravity"
const commandAllow = "command(*)"
const baseProfile = `(version 1)
(allow default)
(deny file-write*)
(allow file-write*
%s  (subpath (param "TMP"))
  (subpath (string-append (param "HOME") "/.gemini/antigravity-cli"))
  (literal "/dev/null") (literal "/dev/tty") (literal "/dev/dtracehelper"))
(deny file-read* (subpath (param "HOME")))
(allow file-read*
  (subpath (param "WORKSPACE"))
  (subpath (param "TMP"))
  (literal (param "HOME"))
  (subpath (string-append (param "HOME") "/.gemini"))
  (subpath (string-append (param "HOME") "/.local"))
  (subpath (string-append (param "HOME") "/Library/Keychains"))%s)
%s`

const readOnlyPreamble = "Do not read .git or its Git metadata. Use the provided evidence for repository history."
const reportOnlyPrompt = "Return only the final report in the originally requested format, including any required JSON handoff. Use the evidence already available in this conversation and do not call tools."

// Agent runs sandboxed agy turns.
type Agent struct{ executable string }

// New creates an adapter on macOS or Linux.
func New(executable string) (*Agent, error) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		return nil, errors.New("antigravity: adapter needs macOS sandbox-exec or Linux bubblewrap")
	}
	if executable != "" && !filepath.IsAbs(executable) {
		return nil, errors.New("antigravity: executable must be absolute")
	}
	return &Agent{executable}, nil
}

// Policies returns the supported access and network pairs.
func Policies() []workflows.Policy {
	// network: false is not offered: agy's search_web runs through the model API
	// and no permission rule removes it (checked against agy 1.6.1).
	return []workflows.Policy{{Access: workflows.AccessReadOnly, Network: true}, {Access: workflows.AccessEdit, Network: true}, {Access: workflows.AccessEditAndRun, Network: true}}
}

// Flags returns the agy policy flags for a supported pair.
func Flags(access string, network bool) ([]string, error) {
	access = cmp.Or(access, workflows.AccessReadOnly)
	if !slices.Contains(Policies(), workflows.Policy{Access: access, Network: network}) {
		return nil, fmt.Errorf("antigravity: unsupported access %q with network %t", access, network)
	}
	deny := []string{"call_mcp_tool", "run_workflow", "mcp(*)"}
	if access != workflows.AccessEditAndRun {
		deny = append(deny, "run_command", "command(*)")
	}
	permissions := map[string][]string{"deny": deny}
	if access == workflows.AccessEditAndRun {
		permissions["allow"] = []string{commandAllow}
	}
	b, _ := json.Marshal(map[string]any{"permissions": permissions})
	var flags []string
	if access != workflows.AccessReadOnly {
		flags = append(flags, "--mode", "accept-edits")
	}
	return append(flags, "--settings", string(b)), nil
}

func inside(path, root string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func profile(access, executable, home string, cache bool) string {
	write, extra, pty := "", "", ""
	if access != workflows.AccessReadOnly && access != "" {
		write = "  (subpath (param \"WORKSPACE\"))\n"
	}
	if !inside(executable, filepath.Join(home, ".local")) {
		extra = fmt.Sprintf("\n  (subpath %q)", filepath.Dir(executable))
	}
	if cache {
		write += "  (subpath (param \"CACHE\"))\n"
		extra += "\n  (subpath (param \"CACHE\"))"
	}
	if access == workflows.AccessEditAndRun {
		pty = "(allow pseudo-tty)\n(allow file-write* file-read* file-ioctl (literal \"/dev/ptmx\") (regex #\"^/dev/ttys[0-9]+$\"))\n"
	}
	return fmt.Sprintf(baseProfile, write, extra, pty)
}

// promptMessage returns the stdin message shape, verified against agy 1.6.1:
// the "event" field is required and the user text is a plain string.
func promptMessage(prompt string) string {
	b, _ := json.Marshal(map[string]any{"event": "user", "message": map[string]string{"role": "user", "content": prompt}})
	return string(b) + "\n"
}

func resolve(path string) (string, error) {
	p, e := filepath.Abs(path)
	if e != nil {
		return "", e
	}
	return filepath.EvalSymlinks(p)
}

// ValidModel reports whether a model name is safe to pass as a CLI argument.
func ValidModel(model string) bool {
	return !strings.HasPrefix(model, "-") && !strings.ContainsAny(model, " \t\r\n")
}

func cliArgs(s agents.Step, exe string) ([]string, error) {
	if s.Prompt == "" || s.Timeout < 0 {
		return nil, errors.New("antigravity: prompt required and timeout must not be negative")
	}
	if !ValidModel(s.Model) {
		return nil, errors.New("antigravity: invalid model")
	}
	if s.Effort != "" && !slices.Contains(workflows.Efforts, s.Effort) {
		return nil, fmt.Errorf("antigravity: invalid effort %q", s.Effort)
	}
	flags, err := Flags(s.Access, s.Network)
	if err != nil {
		return nil, err
	}
	args := []string{exe, "--output-format", "stream-json", "--input-format", "stream-json", "--no-server", "--disable-slash-commands", "--model", s.Model}
	if s.Effort != "" {
		args = append(args, "--effort", s.Effort)
	}
	return append(args, flags...), nil
}

func argv(s agents.Step, workspace, home, tmp, exe string) ([]string, error) {
	cli, err := cliArgs(s, exe)
	if err != nil {
		return nil, err
	}
	args := []string{"/usr/bin/sandbox-exec", "-p", profile(s.Access, exe, home, s.BuildCache != ""), "-D", "WORKSPACE=" + workspace, "-D", "HOME=" + home, "-D", "TMP=" + tmp}
	if s.BuildCache != "" {
		args = append(args, "-D", "CACHE="+s.BuildCache)
	}
	return append(args, cli...), nil
}

// Run executes a sandboxed step and reports normalized events.
func (a *Agent) Run(ctx context.Context, s agents.Step, sink func(agents.Event)) (agents.Result, error) {
	res := agents.Result{ExitCode: -1}
	if err := process.CheckDir(s.Workspace); err != nil {
		return res, err
	}
	ws, err := resolve(s.Workspace)
	if err != nil {
		return res, err
	}
	tempRoot, err := resolve(os.TempDir())
	if err != nil {
		return res, err
	}
	if inside(ws, tempRoot) {
		return res, errors.New("antigravity: workspace cannot be inside the system temporary directory")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return res, err
	}
	home, err = resolve(home)
	if err != nil {
		return res, err
	}
	exe, err := exec.LookPath(cmp.Or(a.executable, "agy"))
	if err != nil {
		return res, err
	}
	exe, err = resolve(exe)
	if err != nil {
		return res, err
	}
	if s.LogPath == "" {
		return res, errors.New("antigravity: log path is required")
	}
	if runtime.GOOS == "linux" {
		command, err := linuxArgv(ctx, bubblewrap, s, ws, home, exe)
		if err != nil {
			return res, err
		}
		return runLogged(ctx, s, process.Spec{Argv: command, Dir: ws, TempDir: "/tmp", GoCache: linuxCache}, sink)
	}
	dir, err := resolve(filepath.Dir(s.LogPath))
	if err != nil {
		return res, err
	}
	if inside(dir, ws) || !inside(dir, home) {
		return res, errors.New("antigravity: log directory must be inside home and outside the workspace")
	}
	tmp, err := os.MkdirTemp(dir, "agy-tmp-")
	if err != nil {
		return res, err
	}
	defer os.RemoveAll(tmp)
	tmp, err = resolve(tmp)
	if err != nil {
		return res, err
	}
	command, err := argv(s, ws, home, tmp, exe)
	if err != nil {
		return res, err
	}
	return runLogged(ctx, s, process.Spec{Argv: command, Dir: ws, TempDir: tmp, GoCache: s.BuildCache}, sink)
}

func runLogged(ctx context.Context, s agents.Step, spec process.Spec, sink func(agents.Event)) (agents.Result, error) {
	log, err := process.OpenLog(s.LogPath, 0)
	if err != nil {
		return agents.Result{ExitCode: -1}, err
	}
	return runTurns(ctx, s, spec, log, sink)
}

func runTurns(ctx context.Context, s agents.Step, spec process.Spec, log *process.Log, sink func(agents.Event)) (agents.Result, error) {
	ctx, cancel := process.WithTimeout(ctx, cmp.Or(s.Timeout, 30*time.Minute))
	defer cancel()
	raw := process.NewCapture(log, nil)
	defer raw.Finish("finished", nil)
	prompt := s.PromptWithRules(s.Session != "")
	if s.Access == "" || s.Access == workflows.AccessReadOnly {
		prompt = readOnlyPreamble + "\n\n" + prompt
	}
	res, denied, err := runTurn(ctx, spec, s.Session, prompt, raw, sink)
	if err != nil || res.ExitCode != 0 || denied == "" {
		return res, err
	}
	session := cmp.Or(res.SessionID, s.Session)
	if session == "" || (s.Session != "" && session != s.Session) {
		return res, fmt.Errorf("antigravity: empty response after denied actions: %s (no usable conversation ID)", denied)
	}
	retry, retryDenied, err := runTurn(ctx, spec, session, reportOnlyPrompt, raw, func(e agents.Event) {
		if e.Kind == agents.EventUsage {
			e.Usage = addUsage(res.Usage, e.Usage)
		}
		if sink != nil {
			sink(e)
		}
	})
	retry.Usage = addUsage(res.Usage, retry.Usage)
	retry.SessionID = cmp.Or(retry.SessionID, session)
	if err == nil && retry.ExitCode == 0 && (retryDenied != "" || strings.TrimSpace(retry.Message) == "") {
		err = fmt.Errorf("antigravity: empty response after denied actions: %s", cmp.Or(retryDenied, denied))
	}
	return retry, err
}

func addUsage(first, second agents.Usage) agents.Usage {
	return agents.Usage{
		Known: first.Known || second.Known, TokensIn: first.TokensIn + second.TokensIn,
		TokensOut: first.TokensOut + second.TokensOut, Cached: first.Cached + second.Cached,
		Reasoning: first.Reasoning + second.Reasoning,
	}
}

func runTurn(ctx context.Context, spec process.Spec, session, prompt string, raw *process.Capture, sink func(agents.Event)) (res agents.Result, denied string, err error) {
	res.ExitCode = -1
	if session != "" {
		spec.Argv = append(slices.Clone(spec.Argv), "--conversation", session)
	}
	p := newParser(spec.Dir, sink)
	c := process.NewCapture(nil, p.lines.Write)
	spec.Stdin = promptMessage(prompt)
	spec.Stdout = io.MultiWriter(raw.Stdout(), c.Stdout())
	spec.Stderr = io.MultiWriter(raw.Stderr(), c.Stderr())
	raw.Log(fmt.Appendf(nil, "adapter: antigravity\nargv: %q\nprompt: %d bytes\n---\n", spec.Argv, len(prompt)))
	o, e := process.Run(ctx, spec)
	if e != nil {
		c.Finish(e.Error(), nil)
		raw.Log(fmt.Appendf(nil, "\n---\nstatus: %s\n", e))
		return res, "", e
	}
	_, stderr := c.Finish(o.Status(), p.lines.Flush)
	raw.Log(fmt.Appendf(nil, "\n---\nstatus: %s\n", o.Status()))
	res.ExitCode = o.ExitCode()
	res.SessionID = p.session
	res.Message = process.Clip(p.message, process.TailLimit)
	res.Usage = p.usage
	output := p.message + "\n" + p.failure + "\n" + stderr
	if p.providerError != "" {
		output += "\n" + p.providerError
	}
	res.Output = process.Clip(output, process.OutputLimit)
	if e := agents.FromProcess(o.Err()); e != nil {
		return res, "", e
	}
	// A retried AGY_ERROR or a warning on stderr is not a limit when the turn finished.
	failed := res.ExitCode != 0 || !p.result || p.failure != ""
	if q := p.quotaError(stderr, time.Now()); q != nil && failed {
		return res, "", q
	}
	if res.ExitCode != 0 || !p.result {
		if loginErr := loginError(p.providerError + "\n" + p.failure + "\n" + stderr); loginErr != nil {
			return res, "", loginErr
		}
	}
	if p.failure != "" {
		return res, "", errors.New("antigravity: " + p.failure)
	}
	if p.lost {
		return res, "", fmt.Errorf("antigravity: an output line over %d KiB was discarded, so the response it may have carried is lost", process.MaxLine>>10)
	}
	if !p.result && res.ExitCode == 0 {
		return res, "", errors.New("antigravity: missing result")
	}
	return res, p.emptyAfterDenied, nil
}

// Version returns the agy version without exposing account details.
func Version(ctx context.Context, executable string) (string, error) {
	if executable != "" && !filepath.IsAbs(executable) {
		return "", errors.New("antigravity: executable must be absolute")
	}
	path, err := exec.LookPath(cmp.Or(executable, "agy"))
	if err != nil {
		return "", err
	}
	c := process.NewCapture(nil, nil)
	o, err := process.Run(ctx, process.Spec{Argv: []string{path, "--version"}, Timeout: 10 * time.Second, Stdout: c.Stdout(), Stderr: c.Stderr()})
	if err != nil {
		return "", err
	}
	out, _ := c.Finish(o.Status(), nil)
	if err := agents.FromProcess(o.Err()); err != nil {
		return "", err
	}
	if o.ExitCode() != 0 || strings.TrimSpace(out) == "" {
		return "", errors.New("antigravity: version check failed")
	}
	v, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
	return v, nil
}
