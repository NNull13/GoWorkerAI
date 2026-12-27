// Package models picks the provider and the model that run a step, and another one
// when the first has no quota left.
package models

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/output"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/providers"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// Chooser picks models for steps.
type Chooser struct {
	Store    storage.Store
	Now      func() time.Time
	Recorder *output.Recorder
	Monitor  *providers.Monitor
	turns    adapterTurns
}

// Selection is the data of a model_selected event.
type Selection struct {
	Member   string   `json:"member"`
	Profile  string   `json:"profile"`
	Provider string   `json:"provider"`
	Model    string   `json:"model"`
	Strategy string   `json:"strategy"`
	Reason   string   `json:"reason"`
	Skipped  []string `json:"skipped"`
}

// Fallback is the data of a model_fallback event.
type Fallback struct {
	Member       string    `json:"member"`
	Profile      string    `json:"profile"`
	FromProvider string    `json:"from_provider"`
	From         string    `json:"from"`
	ToProvider   string    `json:"to_provider"`
	To           string    `json:"to"`
	Reason       string    `json:"reason"`
	Scope        string    `json:"scope"`
	ResumeAt     time.Time `json:"resume_at,omitzero"`
}

// ChoiceName names a choice among those of its profile: by its model when they
// share an adapter.
func ChoiceName(profile workflows.Profile, choice workflows.Choice) string {
	switch {
	case len(profile.Alternates) == 0:
		return choice.Model
	case choice.Model == "":
		return choice.Adapter
	default:
		return choice.Adapter + "/" + choice.Model
	}
}

// ChooseModel selects an adapter and a model once for a task step, and replaces
// them on quota. A refusal in this run remains ineligible even if its reset is
// very short. The step cannot run on the excluded adapter, if any. A revision
// checkpoint belongs to what wrote it, so only a kept choice resumes it.
func (h *Chooser) ChooseModel(ctx context.Context, task tasks.Task, profile workflows.Profile, excluded, checkpoint string, stream *output.Step, run *Run, refused map[providers.QuotaKey]providers.QuotaWindow) error {
	now := h.Now()
	windows, err := h.Monitor.QuotaWindows(ctx, now)
	if err != nil {
		return err
	}
	run.MergeQuotas(windows, now)
	for key, window := range refused {
		if window.End.After(windows[key].End) || window.Login != nil {
			windows[key] = window
		}
	}
	choices := slices.DeleteFunc(profile.Choices(), func(choice workflows.Choice) bool { return choice.Adapter == excluded })
	key := stepProfile{stream.Index, profile.ID}
	sticky, kept := run.remembered(key, choices)
	stickyQuota := providers.QuotaFor(windows, sticky.Adapter, sticky.Model)
	if kept && stickyQuota.End.IsZero() {
		stream.Choice = sticky
		stream.ResumeRevision = output.RevisionSession(checkpoint, profile.ID, stream.Seat())
		// The worktree holds partial work from a refused model. If the kept
		// model has no conversation of its own, restart it with the preamble.
		if run.refusedBefore[key] {
			delete(run.refusedBefore, key)
			ref := stream.Attempt.Resume
			stream.ModelFallback = stream.ResumeRevision == "" && (ref.ID == "" || ref.Profile != profile.ID+"/"+ChoiceName(profile, sticky))
		}
		return nil
	}

	available := make([]workflows.Choice, 0, len(choices))
	skipped := make([]string, 0, len(choices))
	var limits []storage.ProviderQuota
	var earliest providers.QuotaWindow
	for _, choice := range choices {
		window := providers.QuotaFor(windows, choice.Adapter, choice.Model)
		if window.End.IsZero() {
			available = append(available, choice)
			continue
		}
		skipped = append(skipped, ChoiceName(profile, choice))
		if window.Login == nil {
			limits = append(limits, storage.ProviderQuota{
				Provider: choice.Adapter, Model: choice.Model, RenewsAt: window.End, Reason: window.Reason,
			})
		}
		if earliest.End.IsZero() || earliest.Login != nil && window.Login == nil ||
			(earliest.Login == nil) == (window.Login == nil) && window.End.Before(earliest.End) {
			earliest = window
		}
	}
	if len(available) == 0 && earliest.Login != nil {
		// Time does not sign anyone in, so the task waits for a person.
		return earliest.Login
	}
	if len(available) == 0 {
		stream.Attempt.Quota = storage.QuotaNotice{
			Provider: cmp.Or(sticky.Adapter, profile.Adapter), Model: sticky.Model, Reason: earliest.Reason, Exhausted: skipped, Limits: limits,
		}
		return &agents.QuotaError{ResumeAt: earliest.End, Message: "all configured models are exhausted"}
	}

	chosen, reason, err := h.pick(ctx, profile, available, now)
	if err != nil {
		return err
	}
	if kept {
		change := Fallback{Member: stream.Member, Profile: profile.ID, FromProvider: sticky.Adapter, From: sticky.Model,
			ToProvider: chosen.Adapter, To: chosen.Model, Reason: "quota_limit", Scope: agents.QuotaModel, ResumeAt: stickyQuota.End.UTC()}
		if stickyQuota.Login != nil {
			change.Reason, change.ResumeAt = stickyQuota.Reason, time.Time{}
		}
		if chosen.Adapter != sticky.Adapter {
			change.Scope = agents.QuotaProvider
		}
		if err := h.Recorder.RecordStep(ctx, task, tasks.ModelFallback, stream.Index, change); err != nil {
			return err
		}
		stream.ModelFallback = true
	} else {
		choice := Selection{stream.Member, profile.ID, chosen.Adapter, chosen.Model, cmp.Or(profile.AdapterStrategy, profile.ModelStrategy), reason, skipped}
		if err := h.Recorder.RecordStep(ctx, task, tasks.ModelSelected, stream.Index, choice); err != nil {
			return err
		}
	}
	run.chosen[key], stream.Choice = providers.QuotaKey{Adapter: chosen.Adapter, Model: chosen.Model}, chosen
	delete(run.refusedBefore, key)
	return nil
}

// pick applies the strategy of the profile to what still has quota, and says why.
func (h *Chooser) pick(ctx context.Context, profile workflows.Profile, available []workflows.Choice, now time.Time) (workflows.Choice, string, error) {
	since := now.Add(-24 * time.Hour)
	switch {
	case profile.AdapterStrategy == workflows.ModelRotate:
		chosen, err := h.turns.next(profile.ID, available, func() ([]storage.ProviderModel, error) {
			return h.Store.ProfileTurns(ctx, profile.ID, since)
		})
		return chosen, "turn", err
	case len(profile.Alternates) == 0 && profile.ModelStrategy == workflows.ModelRotate:
		tokens, err := h.Store.ModelTokensSince(ctx, profile.Adapter, since)
		if err != nil {
			return workflows.Choice{}, "", err
		}
		return slices.MinFunc(available, func(a, b workflows.Choice) int { return cmp.Compare(tokens[a.Model], tokens[b.Model]) }), "least_tokens", nil
	default:
		return available[0], "list_order", nil
	}
}

// MergeQuotas restores the active limits that the task met or that a publication
// saved.
func (r *Run) MergeQuotas(windows map[providers.QuotaKey]providers.QuotaWindow, now time.Time) {
	if r == nil {
		return
	}
	for _, quota := range slices.Concat(r.quotas, r.refused) {
		key := providers.QuotaKey{Adapter: quota.Provider, Model: quota.Model}
		if quota.RenewsAt.After(now) && quota.RenewsAt.After(windows[key].End) {
			windows[key] = providers.QuotaWindow{End: quota.RenewsAt, Reason: quota.Reason}
		}
	}
}

// SavedLimit reports whether a single choice is still closed when the task goes
// on early.
func (r *Run) SavedLimit(profile workflows.Profile, now time.Time) providers.QuotaWindow {
	if len(r.quotas) == 0 && len(r.refused) == 0 {
		return providers.QuotaWindow{}
	}
	windows := map[providers.QuotaKey]providers.QuotaWindow{}
	r.MergeQuotas(windows, now)
	return providers.QuotaFor(windows, profile.Adapter, profile.Model)
}
