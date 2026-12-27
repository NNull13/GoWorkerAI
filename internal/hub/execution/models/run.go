package models

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"time"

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
	// refused holds the limits that paused the task on its configuration.
	refused []storage.ProviderQuota
	chosen  map[stepProfile]providers.QuotaKey
	// refusedBefore marks steps that already changed models in an earlier
	// attempt, until the first invocation of this run consumes the mark.
	refusedBefore map[stepProfile]bool
}

// Restore reads the choices of earlier attempts.
func (r *Run) Restore(ctx context.Context, db storage.Reader, task tasks.Task) error {
	events, err := db.Events(ctx, task.ID, tasks.ModelSelected, tasks.ModelFallback, tasks.TaskRepinned, tasks.EventKind(tasks.Paused), tasks.EventKind(tasks.Ready))
	if err != nil {
		return err
	}
	r.chosen = make(map[stepProfile]providers.QuotaKey)
	r.refusedBefore = make(map[stepProfile]bool)
	for _, event := range events {
		if event.Kind == tasks.EventKind(tasks.Paused) {
			limits, err := pauseLimits(event)
			if err != nil {
				return err
			}
			r.refused = append(r.refused, limits...)
			continue
		}
		if event.Kind == tasks.EventKind(tasks.Ready) {
			var ready storage.QuotaRecovery
			if err := json.Unmarshal(event.Data, &ready); err != nil {
				return err
			}
			if ready.Reason == storage.QuotaRecovered {
				recovered := func(quota storage.ProviderQuota) bool { return quota.Provider == ready.Provider }
				r.quotas, r.refused = slices.DeleteFunc(r.quotas, recovered), slices.DeleteFunc(r.refused, recovered)
				r.quotas = append(r.quotas, ready.Limits...)
			}
			continue
		}
		if event.Kind == tasks.TaskRepinned {
			var move struct{ Quotas []storage.ProviderQuota }
			if err := json.Unmarshal(event.Data, &move); err != nil {
				return err
			}
			// The new configuration can give the provider another account.
			r.quotas, r.refused = append(r.quotas, move.Quotas...), nil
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

// pauseLimits returns the limits that a paused event names, if a limit paused
// the task.
func pauseLimits(event tasks.Event) ([]storage.ProviderQuota, error) {
	var pause struct {
		Reason, Provider, Model string
		ResumeAt                time.Time `json:"resume_at"`
		QuotaReason             string    `json:"quota_reason"`
		Limits                  []storage.ProviderQuota
	}
	if err := json.Unmarshal(event.Data, &pause); err != nil {
		return nil, err
	}
	if pause.Provider == "" || pause.Reason != tasks.PauseProviderLimit && pause.Reason != tasks.PauseRetryWindow {
		return nil, nil
	}
	if len(pause.Limits) > 0 {
		return pause.Limits, nil
	}
	// The store resumes the task by the millisecond.
	return []storage.ProviderQuota{{Provider: pause.Provider, Model: pause.Model, RenewsAt: pause.ResumeAt.Truncate(time.Millisecond), Reason: pause.QuotaReason}}, nil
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
