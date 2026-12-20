// Package script runs registered fixed-argument commands.
package script

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/NNull13/GoWorkerAI/internal/platform/process"
	"github.com/NNull13/GoWorkerAI/internal/tools"
	"github.com/NNull13/GoWorkerAI/internal/workflows"
	"os"
	"strings"
)

// Runner runs scripts using process supervision.
type Runner struct{}

// Run resolves secrets only at process start and captures bounded stdout.
func (Runner) Run(ctx context.Context, _ string, def workflows.Tool, _ string, input json.RawMessage) ([]byte, bool, error) {
	env := make([]string, 0, len(def.Env))
	for name, ref := range def.Env {
		source := strings.TrimPrefix(ref, "env:")
		value, ok := os.LookupEnv(source)
		if !ok {
			return nil, false, fmt.Errorf("environment variable %s is missing", source)
		}
		env = append(env, name+"="+value)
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
