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
	var quota *agents.QuotaError
	if errors.As(cause, &quota) {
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
	Model    string   `json:"model"`
	Strategy string   `json:"strategy"`
	Reason   string   `json:"reason"`
	Skipped  []string `json:"skipped"`
}

type modelFallback struct {
	Member   string    `json:"member"`
	Profile  string    `json:"profile"`
	From     string    `json:"from"`
	To       string    `json:"to"`
	Reason   string    `json:"reason"`
	Scope    string    `json:"scope"`
	ResumeAt time.Time `json:"resume_at"`
}

type stepProfile struct {
	step    int
	profile string
}

type modelRun struct {
	chosen map[stepProfile]string
	// refusedBefore marks steps that already changed models in an earlier
	// attempt, until the first invocation of this run consumes the mark.
	refusedBefore map[stepProfile]bool
}

func (r *modelRun) restore(ctx context.Context, db storage.Store, task tasks.Task) error {
	if r.chosen != nil {
		return nil
	}
	events, err := db.Events(ctx, task.ID, tasks.ModelSelected, tasks.ModelFallback)
	if err != nil {
		return err
	}
	r.chosen = make(map[stepProfile]string)
	r.refusedBefore = make(map[stepProfile]bool)
	for _, event := range events {
		var choice struct{ Profile, Model, To string }
		if err := json.Unmarshal(event.Data, &choice); err != nil {
			return err
		}
		key := stepProfile{event.Step, choice.Profile}
		r.chosen[key] = cmp.Or(choice.To, choice.Model)
		if event.Kind == tasks.ModelFallback {
			r.refusedBefore[key] = true
		}
	}
	return nil
}

// remembered returns the model chosen earlier for the step and profile, or ""
// when it is unknown or no longer listed by the profile.
func (r *modelRun) remembered(key stepProfile, models []string) string {
	if model := r.chosen[key]; slices.Contains(models, model) {
		return model
	}
	return ""
}

// chooseModel selects a model once for a task step and replaces it on quota.
// A refusal in this run remains ineligible even if its reset is very short.
func (h *Hub) chooseModel(ctx context.Context, task tasks.Task, profile workflows.Profile, stream *stepOutput, run *modelRun, refused map[quotaKey]quotaWindow) error {
	if err := run.restore(ctx, h.db, task); err != nil {
		return err
	}
	now := h.now()
	windows := h.modelQuotas.snapshot(now)
	if windows == nil {
		windows = make(map[quotaKey]quotaWindow)
	}
	for key, window := range refused {
		if window.end.After(windows[key].end) {
			windows[key] = window
		}
	}
	key := stepProfile{stream.index, profile.ID}
	sticky := run.remembered(key, profile.Models)
	stickyQuota := quotaFor(windows, profile.Adapter, sticky)
	if sticky != "" && stickyQuota.end.IsZero() {
		stream.model = sticky
		// The worktree holds partial work from a refused model. If the kept
		// model has no conversation of its own, restart it with the preamble.
		if run.refusedBefore[key] {
			delete(run.refusedBefore, key)
			if ref := stream.attempt.resume; ref.id == "" || ref.profile != profile.ID+"/"+sticky {
				stream.modelFallback = true
			}
		}
		return nil
	}

	available := make([]string, 0, len(profile.Models))
	skipped := make([]string, 0, len(profile.Models))
	var earliest quotaWindow
	for _, model := range profile.Models {
		window := quotaFor(windows, profile.Adapter, model)
		if window.end.IsZero() {
			available = append(available, model)
			continue
		}
		skipped = append(skipped, model)
		if earliest.end.IsZero() || window.end.Before(earliest.end) {
			earliest = window
		}
	}
	if len(available) == 0 {
		stream.attempt.quota = storage.QuotaNotice{Provider: profile.Adapter, Model: sticky, Reason: earliest.reason, Exhausted: skipped}
		return &agents.QuotaError{ResumeAt: earliest.end, Message: "all configured models are exhausted"}
	}

	chosen, reason := available[0], "list_order"
	if profile.ModelStrategy == workflows.ModelRotate {
		tokens, err := h.db.ModelTokensSince(ctx, profile.Adapter, now.Add(-24*time.Hour))
		if err != nil {
			return err
		}
		chosen = slices.MinFunc(available, func(a, b string) int { return cmp.Compare(tokens[a], tokens[b]) })
		reason = "least_tokens"
	}
	if sticky != "" {
		// Only a model limit can leave another model on this adapter available.
		change := modelFallback{Member: stream.member, Profile: profile.ID, From: sticky, To: chosen,
			Reason: "quota_limit", Scope: agents.QuotaModel, ResumeAt: stickyQuota.end.UTC()}
		if err := h.recordStepObservation(ctx, task, tasks.ModelFallback, stream.index, change); err != nil {
			return err
		}
		stream.modelFallback = true
	} else {
		choice := modelSelection{stream.member, profile.ID, chosen, profile.ModelStrategy, reason, skipped}
		if err := h.recordStepObservation(ctx, task, tasks.ModelSelected, stream.index, choice); err != nil {
			return err
		}
	}
	run.chosen[key], stream.model = chosen, chosen
	delete(run.refusedBefore, key)
	return nil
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

// Keep the retry prompt bounded even if the old model emitted a long transcript.
const modelFallbackPreamble = "A previous invocation stopped at a usage limit. " + continuePartial

// cutPreamble starts the prompt of a step that ran when the daemon stopped.
const cutPreamble = "A previous run of this step was cut when the computer or the daemon stopped. " + continuePartial

const continuePartial = "Continue the task from the partial changes already in this workspace. Inspect what has been done, preserve useful work, and follow the original instructions below.\n\n"
