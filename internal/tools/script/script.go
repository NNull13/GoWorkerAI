// Package script runs registered fixed-argument commands.
package script

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// Runner runs scripts using process supervision.
type Runner struct {
	// Secrets returns the value of a secret that the hub keeps.
	Secrets process.Secrets
}

// Run resolves secrets only at process start and captures bounded stdout.
func (r Runner) Run(ctx context.Context, _ string, def workflows.Tool, _ string, input json.RawMessage) ([]byte, bool, error) {
	env, withheld, err := process.ResolveEnv(def.Env, r.Secrets)
	if err != nil {
		return nil, false, err
	}
	if len(withheld) > 0 {
		log.Printf("script %s: withheld reserved environment %s", def.Name, strings.Join(withheld, ", "))
	}
	var out bounded
	outcome, err := process.Run(ctx, process.Spec{Argv: def.Argv, StdinReader: strings.NewReader(string(input)), Env: env, Stdout: &out})
	if err != nil {
		return nil, false, errors.New("script failed to start")
	}
	if e := outcome.Err(); e != nil {
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		return nil, false, errors.New("script execution failed")
	}
	if outcome.ExitCode() != 0 {
		return nil, false, errors.New("script exited unsuccessfully")
	}
	return out.data, out.truncated, nil
}

// Close implements tools.Runner; scripts have no persistent resources.
func (Runner) Close(string) {}

type bounded struct {
	data      []byte
	truncated bool
}

func (b *bounded) Write(p []byte) (int, error) {
	n := len(p)
	remaining := tools.MaxOutput - len(b.data)
	if remaining < n {
		b.truncated = true
	}
	if remaining > 0 {
		if remaining > n {
			remaining = n
		}
		b.data = append(b.data, p[:remaining]...)
	}
	return n, nil
}
