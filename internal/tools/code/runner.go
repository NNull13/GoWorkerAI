package code

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/NNull13/GoWorkerAI/v2/internal/functions"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// maxOutside is how many times an agent may use a tool that acts outside in a step.
const maxOutside = 10

// Runner calls the functions for the agents. It lives as long as a step.
type Runner struct {
	Workshop tools.Workshop

	mu   sync.Mutex
	used map[string]int
}

// Run calls the function once. What it returns as an error goes to the agent.
func (r *Runner) Run(ctx context.Context, task string, def workflows.Tool, _ string, input json.RawMessage) ([]byte, bool, error) {
	if def.Outside {
		if err := r.count(task + "\x00" + def.Name); err != nil {
			return nil, false, err
		}
	}
	f := functions.Function{Language: def.Language, Source: def.Source, Outside: def.Outside}
	outcome, err := r.Workshop.Try(ctx, f, input, def.Timeout)
	if err != nil {
		return nil, false, err
	}
	if def.Outside && outcome.Uncertain {
		return nil, false, fmt.Errorf("%w: %s", tools.ErrUncertain, outcome.Error)
	}
	if outcome.Error != "" {
		return nil, false, errors.New(outcome.Error)
	}
	out, err := json.Marshal(outcome.Output)
	return out, false, err
}

func (r *Runner) count(key string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.used[key] >= maxOutside {
		return fmt.Errorf("this step already used the tool %d times, which is the limit of a tool that acts outside", maxOutside)
	}
	if r.used == nil {
		r.used = make(map[string]int)
	}
	r.used[key]++
	return nil
}

// Close has nothing to end: each call is a process of its own.
func (*Runner) Close(string) {}
