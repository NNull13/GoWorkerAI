package hub

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// An empty model key denotes a provider-wide limit.
type quotaKey struct{ adapter, model string }

type quotaWindow struct {
	start, end time.Time
	reason     string
}

type modelQuotas struct {
	mu      sync.Mutex
	windows map[quotaKey]quotaWindow
}

func (q *modelQuotas) snapshot(now time.Time) map[quotaKey]quotaWindow {
	q.mu.Lock()
	defer q.mu.Unlock()
	maps.DeleteFunc(q.windows, func(_ quotaKey, window quotaWindow) bool {
		return !window.end.After(now)
	})
	return maps.Clone(q.windows)
}

func (q *modelQuotas) remember(key quotaKey, window quotaWindow) {
	q.mu.Lock()
	defer q.mu.Unlock()
	maps.DeleteFunc(q.windows, func(_ quotaKey, old quotaWindow) bool { return !old.end.After(window.start) })
	if q.windows == nil {
		q.windows = make(map[quotaKey]quotaWindow)
	}
	if window.end.After(q.windows[key].end) {
		q.windows[key] = window
	}
}

func quotaFor(windows map[quotaKey]quotaWindow, adapter, model string) quotaWindow {
	provider, specific := windows[quotaKey{adapter, ""}], windows[quotaKey{adapter, model}]
	if specific.end.After(provider.end) {
		return specific
	}
	return provider
}

func (h *Hub) markModelQuota(adapter, model string, cause error) (quotaKey, quotaWindow) {
	now := h.now()
	window := quotaWindow{start: now, end: now.Add(defaultQuotaPause), reason: "retry_window"}
	if quota, ok := errors.AsType[*agents.QuotaError](cause); ok {
		if quota.ResumeAt.After(now) {
			window.end, window.reason = quota.ResumeAt, "provider_limit"
		}
		if quota.Scope == agents.QuotaProvider {
			model = ""
		}
	}
	key := quotaKey{adapter, model}
	h.modelQuotas.remember(key, window)
	return key, window
}

type modelSelection struct {
	Member   string   `json:"member"`
	Profile  string   `json:"profile"`
	Provider string   `json:"provider"`
	Model    string   `json:"model"`
	Strategy string   `json:"strategy"`
	Reason   string   `json:"reason"`
	Skipped  []string `json:"skipped"`
}

type modelFallback struct {
	Member       string    `json:"member"`
	Profile      string    `json:"profile"`
	FromProvider string    `json:"from_provider"`
	From         string    `json:"from"`
	ToProvider   string    `json:"to_provider"`
	To           string    `json:"to"`
	Reason       string    `json:"reason"`
	Scope        string    `json:"scope"`
	ResumeAt     time.Time `json:"resume_at"`
}

type stepProfile struct {
	step    int
	profile string
}

// modelRun is what a task has chosen to run its steps, across attempts.
type modelRun struct {
	chosen map[stepProfile]quotaKey
	// refusedBefore marks steps that already changed models in an earlier
	// attempt, until the first invocation of this run consumes the mark.
	refusedBefore map[stepProfile]bool
}

func (r *modelRun) restore(ctx context.Context, db storage.Reader, task tasks.Task) error {
	events, err := db.Events(ctx, task.ID, tasks.ModelSelected, tasks.ModelFallback)
	if err != nil {
		return err
	}
	r.chosen = make(map[stepProfile]quotaKey)
	r.refusedBefore = make(map[stepProfile]bool)
	for _, event := range events {
		var choice struct {
			Profile, Provider, Model, To string
			ToProvider                   string `json:"to_provider"`
		}
		if err := json.Unmarshal(event.Data, &choice); err != nil {
			return err
		}
		key := stepProfile{event.Step, choice.Profile}
		r.chosen[key] = quotaKey{choice.Provider, choice.Model}
		if event.Kind == tasks.ModelFallback {
			r.chosen[key] = quotaKey{choice.ToProvider, choice.To}
			r.refusedBefore[key] = true
		}
	}
	return nil
}

// remembered returns what was chosen earlier for the step and profile, unless
// the profile no longer lists it.
func (r *modelRun) remembered(key stepProfile, choices []workflows.Choice) (workflows.Choice, bool) {
	chosen, ok := r.chosen[key]
	if !ok {
		return workflows.Choice{}, false
	}
	index := slices.IndexFunc(choices, func(choice workflows.Choice) bool {
		return chosen == quotaKey{choice.Adapter, choice.Model}
	})
	if index < 0 {
		return workflows.Choice{}, false
	}
	return choices[index], true
}

// adapter returns the adapter that ran the step with the profile.
func (r *modelRun) adapter(step int, profile workflows.Profile) string {
	return cmp.Or(r.chosen[stepProfile{step, profile.ID}].adapter, profile.Adapter)
}

// choiceName names a choice among those of its profile: by its model when they
// share an adapter.
func choiceName(profile workflows.Profile, choice workflows.Choice) string {
	switch {
	case len(profile.Alternates) == 0:
		return choice.Model
	case choice.Model == "":
		return choice.Adapter
	default:
		return choice.Adapter + "/" + choice.Model
	}
}

// chooseModel selects an adapter and a model once for a task step, and replaces
// them on quota. A refusal in this run remains ineligible even if its reset is
// very short. The step cannot run on the excluded adapter, if any. A revision
// checkpoint belongs to what wrote it, so only a kept choice resumes it.
func (h *Hub) chooseModel(ctx context.Context, task tasks.Task, profile workflows.Profile, excluded, checkpoint string, stream *stepOutput, run *modelRun, refused map[quotaKey]quotaWindow) error {
	now := h.now()
	windows, err := h.quotaWindows(ctx, now)
	if err != nil {
		return err
	}
	for key, window := range refused {
		if window.end.After(windows[key].end) {
			windows[key] = window
		}
	}
	choices := slices.DeleteFunc(profile.Choices(), func(choice workflows.Choice) bool { return choice.Adapter == excluded })
	key := stepProfile{stream.index, profile.ID}
	sticky, kept := run.remembered(key, choices)
	stickyQuota := quotaFor(windows, sticky.Adapter, sticky.Model)
	if kept && stickyQuota.end.IsZero() {
		stream.choice = sticky
		stream.resumeRevision = revisionSessionID(checkpoint, profile.ID, stream.seat())
		// The worktree holds partial work from a refused model. If the kept
		// model has no conversation of its own, restart it with the preamble.
		if run.refusedBefore[key] {
			delete(run.refusedBefore, key)
			ref := stream.attempt.resume
			stream.modelFallback = stream.resumeRevision == "" && (ref.id == "" || ref.profile != profile.ID+"/"+choiceName(profile, sticky))
		}
		return nil
	}

	available := make([]workflows.Choice, 0, len(choices))
	skipped := make([]string, 0, len(choices))
	var earliest quotaWindow
	for _, choice := range choices {
		window := quotaFor(windows, choice.Adapter, choice.Model)
		if window.end.IsZero() {
			available = append(available, choice)
			continue
		}
		skipped = append(skipped, choiceName(profile, choice))
		if earliest.end.IsZero() || window.end.Before(earliest.end) {
			earliest = window
		}
	}
	if len(available) == 0 {
		stream.attempt.quota = storage.QuotaNotice{Provider: cmp.Or(sticky.Adapter, profile.Adapter), Model: sticky.Model, Reason: earliest.reason, Exhausted: skipped}
		return &agents.QuotaError{ResumeAt: earliest.end, Message: "all configured models are exhausted"}
	}

	chosen, reason, err := h.pick(ctx, profile, available, now)
	if err != nil {
		return err
	}
	if kept {
		change := modelFallback{Member: stream.member, Profile: profile.ID, FromProvider: sticky.Adapter, From: sticky.Model,
			ToProvider: chosen.Adapter, To: chosen.Model, Reason: "quota_limit", Scope: agents.QuotaModel, ResumeAt: stickyQuota.end.UTC()}
		if chosen.Adapter != sticky.Adapter {
			change.Scope = agents.QuotaProvider
		}
		if err := h.recordStepObservation(ctx, task, tasks.ModelFallback, stream.index, change); err != nil {
			return err
		}
		stream.modelFallback = true
	} else {
		choice := modelSelection{stream.member, profile.ID, chosen.Adapter, chosen.Model, cmp.Or(profile.AdapterStrategy, profile.ModelStrategy), reason, skipped}
		if err := h.recordStepObservation(ctx, task, tasks.ModelSelected, stream.index, choice); err != nil {
			return err
		}
	}
	run.chosen[key], stream.choice = quotaKey{chosen.Adapter, chosen.Model}, chosen
	delete(run.refusedBefore, key)
	return nil
}

// pick applies the strategy of the profile to what still has quota, and says why.
func (h *Hub) pick(ctx context.Context, profile workflows.Profile, available []workflows.Choice, now time.Time) (workflows.Choice, string, error) {
	since := now.Add(-24 * time.Hour)
	switch {
	case profile.AdapterStrategy == workflows.ModelRotate:
		chosen, err := h.turns.next(profile.ID, available, func() ([]storage.ProviderModel, error) {
			return h.db.ProfileTurns(ctx, profile.ID, since)
		})
		return chosen, "turn", err
	case len(profile.Alternates) == 0 && profile.ModelStrategy == workflows.ModelRotate:
		tokens, err := h.db.ModelTokensSince(ctx, profile.Adapter, since)
		if err != nil {
			return workflows.Choice{}, "", err
		}
		return slices.MinFunc(available, func(a, b workflows.Choice) int { return cmp.Compare(tokens[a.Model], tokens[b.Model]) }), "least_tokens", nil
	default:
		return available[0], "list_order", nil
	}
}

// adapterTurns shares the task steps of each profile among its adapters, one
// for each in turn. Tokens of two providers do not compare, and a step reports
// its own only at the end, so steps that start together count from the start.
type adapterTurns struct {
	mu sync.Mutex
	// used lists for each profile the one that had its turn longest ago first.
	used map[string][]storage.ProviderModel
}

// next gives the turn to the choice that had it longest ago. The first time, it
// reads from the store what ran before the daemon started.
func (t *adapterTurns) next(profile string, available []workflows.Choice, before func() ([]storage.ProviderModel, error)) (workflows.Choice, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	used, ok := t.used[profile]
	if !ok {
		var err error
		if used, err = before(); err != nil {
			return workflows.Choice{}, err
		}
	}
	turn := func(choice workflows.Choice) storage.ProviderModel {
		return storage.ProviderModel{Provider: choice.Adapter, Model: choice.Model}
	}
	chosen := slices.MinFunc(available, func(a, b workflows.Choice) int {
		return cmp.Compare(slices.Index(used, turn(a)), slices.Index(used, turn(b)))
	})
	if t.used == nil {
		t.used = make(map[string][]storage.ProviderModel)
	}
	used = slices.DeleteFunc(slices.Clone(used), func(old storage.ProviderModel) bool { return old == turn(chosen) })
	t.used[profile] = append(used, turn(chosen))
	return chosen, nil
}

// ModelStates returns model quota state in the caller's configuration order.
func (h *Hub) ModelStates(adapter string, models []string) []client.ModelQuota {
	return modelStates(h.modelQuotas.snapshot(h.now()), adapter, models)
}

func modelStates(windows map[quotaKey]quotaWindow, adapter string, models []string) []client.ModelQuota {
	states := make([]client.ModelQuota, 0, len(models))
	for _, model := range models {
		states = append(states, client.ModelQuota{Model: model, ProviderQuota: quotaFor(windows, adapter, model).projection()})
	}
	return states
}

func (w quotaWindow) projection() client.ProviderQuota {
	if w.end.IsZero() {
		return client.ProviderQuota{State: "available"}
	}
	return client.ProviderQuota{State: "exhausted", ExhaustedAt: new(w.start.UTC()), RenewsAt: new(w.end.UTC()), Reason: w.reason}
}
