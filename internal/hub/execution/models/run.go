package models

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/providers"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

type stepProfile struct {
	step    int
	profile string
}

// Run is what a task has chosen to run its steps, across attempts.
type Run struct {
	quotas []storage.ProviderQuota
	chosen map[stepProfile]providers.QuotaKey
	// refusedBefore marks steps that already changed models in an earlier
	// attempt, until the first invocation of this run consumes the mark.
	refusedBefore map[stepProfile]bool
}

// Restore reads the choices of earlier attempts.
func (r *Run) Restore(ctx context.Context, db storage.Reader, task tasks.Task) error {
	events, err := db.Events(ctx, task.ID, tasks.ModelSelected, tasks.ModelFallback, tasks.TaskRepinned, tasks.EventKind(tasks.Ready))
	if err != nil {
		return err
	}
	r.chosen = make(map[stepProfile]providers.QuotaKey)
	r.refusedBefore = make(map[stepProfile]bool)
	for _, event := range events {
		if event.Kind == tasks.EventKind(tasks.Ready) {
			var ready storage.QuotaRecovery
			if err := json.Unmarshal(event.Data, &ready); err != nil {
				return err
			}
			if ready.Reason == storage.QuotaRecovered {
				r.quotas = slices.DeleteFunc(r.quotas, func(quota storage.ProviderQuota) bool {
					return quota.Provider == ready.Provider
				})
				r.quotas = append(r.quotas, ready.Limits...)
			}
			continue
		}
		if event.Kind == tasks.TaskRepinned {
			var move struct{ Quotas []storage.ProviderQuota }
			if err := json.Unmarshal(event.Data, &move); err != nil {
				return err
			}
			r.quotas = append(r.quotas, move.Quotas...)
			continue
		}
		var choice struct {
			Profile, Provider, Model, To string
			ToProvider                   string `json:"to_provider"`
		}
		if err := json.Unmarshal(event.Data, &choice); err != nil {
			return err
		}
		key := stepProfile{event.Step, choice.Profile}
		r.chosen[key] = providers.QuotaKey{Adapter: choice.Provider, Model: choice.Model}
		if event.Kind == tasks.ModelFallback {
			r.chosen[key] = providers.QuotaKey{Adapter: choice.ToProvider, Model: choice.To}
			r.refusedBefore[key] = true
		}
	}
	return nil
}

// remembered returns what was chosen earlier for the step and profile, unless
// the profile no longer lists it.
func (r *Run) remembered(key stepProfile, choices []workflows.Choice) (workflows.Choice, bool) {
	chosen, ok := r.chosen[key]
	if !ok {
		return workflows.Choice{}, false
	}
	index := slices.IndexFunc(choices, func(choice workflows.Choice) bool {
		return chosen == providers.QuotaKey{Adapter: choice.Adapter, Model: choice.Model}
	})
	if index < 0 {
		return workflows.Choice{}, false
	}
	return choices[index], true
}

// Adapter returns the adapter that ran the step with the profile.
func (r *Run) Adapter(step int, profile workflows.Profile) string {
	return cmp.Or(r.chosen[stepProfile{step, profile.ID}].Adapter, profile.Adapter)
}
