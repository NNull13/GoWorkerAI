//go:build unix

// Package command is an agent adapter that runs a fixed argument vector in the
// step workspace with the prompt on standard input. No shell is involved. The
// daemon uses it for configured checks.
//
// Each standard output line becomes a message event. Usage is unknown.
package command

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
)

const defaultTimeout = 30 * time.Minute

// Agent is the command adapter.
type Agent struct{ argv []string }

var _ agents.Agent = (*Agent)(nil)

// New returns an agent that runs argv. Argv[0] must be an absolute path or a
// name to find on PATH.
func New(argv []string) (*Agent, error) {
	switch {
	case len(argv) == 0:
		return nil, errors.New("command: needs Argv")
	case !filepath.IsAbs(argv[0]) && strings.ContainsRune(argv[0], '/'):
		return nil, fmt.Errorf("command: program %q must be absolute or a PATH name", argv[0])
	}
	return &Agent{argv: slices.Clone(argv)}, nil
}

// Run executes the command once. Model, Effort, Access and Network must be empty.
func (a *Agent) Run(ctx context.Context, step agents.Step, sink func(agents.Event)) (res agents.Result, err error) {
	res.ExitCode = -1
	switch {
	case step.Timeout < 0:
		return res, errors.New("command: negative timeout")
	case step.Model != "" || step.Effort != "" || step.Access != "" || step.Network:
		return res, errors.New("command: uses only Argv; Model, Effort, Access and Network must be empty")
	}
	path, err := exec.LookPath(a.argv[0])
	if err != nil {
		return res, fmt.Errorf("command: %w", err)
	}
	argv := append([]string{path}, a.argv[1:]...)
	if err := process.CheckDir(step.Workspace); err != nil {
		return res, err
	}
	log, err := process.OpenLog(step.LogPath, 0)
	if err != nil {
		return res, err
	}
	lines := process.NewLines(func(line []byte, tooLong bool) {
		if sink != nil && !tooLong {
			sink(agents.Event{Kind: agents.EventMessage, Text: string(line)})
		}
	})
	c := process.NewCapture(log, lines.Write)
	timeout := cmp.Or(step.Timeout, defaultTimeout)
	c.Log(fmt.Appendf(nil, "adapter: command\nargv: %q\nworkspace: %s\nprompt: %d bytes\ntimeout: %s\n---\n",
		argv, step.Workspace, len(step.Prompt), timeout))

	o, err := process.Run(ctx, process.Spec{
		Argv: argv, Dir: step.Workspace, Stdin: step.Prompt, Timeout: timeout, GoCache: step.BuildCache,
		Stdout: c.Stdout(), Stderr: c.Stderr(),
	})
	if err != nil {
		c.Finish(err.Error(), nil)
		return res, err
	}
	out, errs := c.Finish(o.Status(), lines.Flush)
	res.ExitCode = o.ExitCode()
	res.Message = process.Clip(strings.TrimSpace(out), process.TailLimit)
	res.Output = summary(out, errs, o.Status())
	return res, agents.FromProcess(o.Err())
}

func summary(out, errs, status string) string {
	var b strings.Builder
	if s := strings.TrimSpace(out); s != "" {
		b.WriteString(s + "\n")
	}
	if errs = strings.TrimSpace(errs); errs != "" {
		b.WriteString("[stderr]\n" + errs + "\n")
	}
	b.WriteString("[status] " + status)
	return process.Clip(b.String(), process.OutputLimit)
}
