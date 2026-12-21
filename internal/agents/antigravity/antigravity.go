// Package antigravity runs the agy CLI inside the macOS sandbox.
package antigravity

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/internal/agents"
	"github.com/NNull13/GoWorkerAI/internal/platform/process"
	"github.com/NNull13/GoWorkerAI/internal/workflows"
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

// Agent runs a single agy turn.
type Agent struct{ executable string }

// New creates an adapter on macOS, where sandbox-exec is available.
func New(executable string) (*Agent, error) {
	if runtime.GOOS != "darwin" {
		return nil, errors.New("antigravity: adapter needs the macOS sandbox")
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
func profile(access, executable, home string) string {
	write, extra, pty := "", "", ""
	if access != workflows.AccessReadOnly && access != "" {
		write = "  (subpath (param \"WORKSPACE\"))\n"
	}
	if !inside(executable, filepath.Join(home, ".local")) {
		extra = fmt.Sprintf("\n  (subpath %q)", filepath.Dir(executable))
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
func (a *Agent) argv(s agents.Step, workspace, home, tmp, exe string) ([]string, error) {
	if s.Prompt == "" || s.Timeout < 0 {
		return nil, errors.New("antigravity: prompt required and timeout must not be negative")
	}
	if strings.HasPrefix(s.Model, "-") || strings.ContainsAny(s.Model, " \t\r\n") {
		return nil, errors.New("antigravity: invalid model")
	}
	flags, err := Flags(s.Access, s.Network)
	if err != nil {
		return nil, err
	}
	args := []string{"/usr/bin/sandbox-exec", "-p", profile(s.Access, exe, home), "-D", "WORKSPACE=" + workspace, "-D", "HOME=" + home, "-D", "TMP=" + tmp, exe, "--output-format", "stream-json", "--input-format", "stream-json", "--no-server", "--disable-slash-commands", "--model", s.Model}
	if s.Session != "" {
		args = append(args, "--conversation", s.Session)
	}
	return append(args, flags...), nil
}

// Run executes a sandboxed turn and reports normalized events.
func (a *Agent) Run(ctx context.Context, s agents.Step, sink func(agents.Event)) (res agents.Result, err error) {
	res.ExitCode = -1
	if err = process.CheckDir(s.Workspace); err != nil {
		return
	}
	ws, e := resolve(s.Workspace)
	if e != nil {
		return res, e
	}
	tempRoot, e := resolve(os.TempDir())
	if e != nil {
		return res, e
	}
	if inside(ws, tempRoot) {
		return res, errors.New("antigravity: workspace cannot be inside the system temporary directory")
	}
	home, e := os.UserHomeDir()
	if e != nil {
		return res, e
	}
	home, e = resolve(home)
	if e != nil {
		return res, e
	}
	exe, e := exec.LookPath(cmp.Or(a.executable, "agy"))
	if e != nil {
		return res, e
	}
	exe, e = resolve(exe)
	if e != nil {
		return res, e
	}
	if s.LogPath == "" {
		return res, errors.New("antigravity: log path is required for temporary directory")
	}
	dir, e := resolve(filepath.Dir(s.LogPath))
	if e != nil {
		return res, e
	}
	if inside(dir, ws) || !inside(dir, home) {
		return res, errors.New("antigravity: log directory must be inside home and outside the workspace")
	}
	tmp, e := os.MkdirTemp(dir, "agy-tmp-")
	if e != nil {
		return res, e
	}
	defer os.RemoveAll(tmp)
	tmp, e = resolve(tmp)
	if e != nil {
		return res, e
	}
	argv, e := a.argv(s, ws, home, tmp, exe)
	if e != nil {
		return res, e
	}
	log, e := process.OpenLog(s.LogPath, 0)
	if e != nil {
		return res, e
	}
	p := newParser(ws, sink)
	c := process.NewCapture(log, p.lines.Write)
	c.Log(fmt.Appendf(nil, "adapter: antigravity\nargv: %q\nprompt: %d bytes\n---\n", argv, len(s.Prompt)))
	o, e := process.Run(ctx, process.Spec{Argv: argv, Dir: ws, Stdin: promptMessage(s.Prompt), TempDir: tmp, Timeout: cmp.Or(s.Timeout, 30*time.Minute), Stdout: c.Stdout(), Stderr: c.Stderr()})
	if e != nil {
		c.Finish(e.Error(), nil)
		return res, e
	}
	_, stderr := c.Finish(o.Status(), p.lines.Flush)
	res.ExitCode = o.ExitCode()
	res.SessionID = p.session
	res.Message = process.Clip(p.message, process.TailLimit)
	res.Usage = p.usage
	output := p.message + "\n" + p.failure + "\n" + stderr
	if p.providerError != "" {
		output += "\n" + p.providerError
	}
	res.Output = process.Clip(output, process.OutputLimit)
	if e = agents.FromProcess(o.Err()); e != nil {
		return res, e
	}
	if q := p.quotaError(stderr, time.Now()); q != nil {
		return res, q
	}
	if p.failure != "" {
		return res, errors.New("antigravity: " + p.failure)
	}
	if !p.result && res.ExitCode == 0 {
		return res, errors.New("antigravity: missing result")
	}
	return res, nil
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
	if err = agents.FromProcess(o.Err()); err != nil {
		return "", err
	}
	if o.ExitCode() != 0 || strings.TrimSpace(out) == "" {
		return "", errors.New("antigravity: version check failed")
	}
	v, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
	return v, nil
}
