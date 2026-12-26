package providers

import (
	"context"
	"errors"
	"maps"
	"sync"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

// An empty model key denotes a provider-wide limit.
type QuotaKey struct{ Adapter, Model string }

// QuotaWindow is the time in which a provider refuses work, and why.
type QuotaWindow struct {
	start, End time.Time
	Reason     string
	// Login is why the provider refused, when it is signed out.
	Login error
}

type modelQuotas struct {
	mu      sync.Mutex
	windows map[QuotaKey]QuotaWindow
}

func (q *modelQuotas) snapshot(now time.Time) map[QuotaKey]QuotaWindow {
	q.mu.Lock()
	defer q.mu.Unlock()
	maps.DeleteFunc(q.windows, func(_ QuotaKey, window QuotaWindow) bool {
		return !window.End.After(now)
	})
	return maps.Clone(q.windows)
}

func (q *modelQuotas) remember(key QuotaKey, window QuotaWindow) {
	q.mu.Lock()
	defer q.mu.Unlock()
	maps.DeleteFunc(q.windows, func(_ QuotaKey, old QuotaWindow) bool { return !old.End.After(window.start) })
	if q.windows == nil {
		q.windows = make(map[QuotaKey]QuotaWindow)
	}
	if window.End.After(q.windows[key].End) {
		q.windows[key] = window
	}
}

// QuotaFor returns the window that closes a model: its own or the one of its provider.
func QuotaFor(windows map[QuotaKey]QuotaWindow, adapter, model string) QuotaWindow {
	provider, specific := windows[QuotaKey{adapter, ""}], windows[QuotaKey{adapter, model}]
	if specific.End.After(provider.End) {
		return specific
	}
	return provider
}

// MarkQuota remembers that a provider refused a model.
func (h *Monitor) MarkQuota(adapter, model string, cause error) (QuotaKey, QuotaWindow) {
	now := h.Now()
	window := QuotaWindow{start: now, End: now.Add(DefaultQuotaPause), Reason: "retry_window"}
	if quota, ok := errors.AsType[*agents.QuotaError](cause); ok {
		if quota.ResumeAt.After(now) {
			window.End, window.Reason = quota.ResumeAt, "provider_limit"
		}
		if quota.Scope == agents.QuotaProvider {
			model = ""
		}
	}
	key := QuotaKey{adapter, model}
	h.quotas.remember(key, window)
	h.forgetLimits(adapter)
	return key, window
}

// SignedOut is the window of a provider that needs a person to sign in. Nothing remembers it.
func (h *Monitor) SignedOut(adapter string, cause error) (QuotaKey, QuotaWindow) {
	now := h.Now()
	return QuotaKey{adapter, ""}, QuotaWindow{start: now, End: now.Add(DefaultQuotaPause), Reason: tasks.PauseLoginRequired, Login: cause}
}

// KeepQuotas remembers the windows that only the pauses of stored tasks tell, for
// when one of those tasks goes on before its window ends.
func (h *Monitor) KeepQuotas(ctx context.Context) error {
	windows, err := h.QuotaWindows(ctx, h.Now())
	for key, window := range windows {
		h.quotas.remember(key, window)
	}
	return err
}

// ModelStates returns model quota state in the caller's configuration order.
func (h *Monitor) ModelStates(adapter string, models []string) []client.ModelQuota {
	return modelStates(h.quotas.snapshot(h.Now()), adapter, models)
}

func modelStates(windows map[QuotaKey]QuotaWindow, adapter string, models []string) []client.ModelQuota {
	states := make([]client.ModelQuota, 0, len(models))
	for _, model := range models {
		states = append(states, client.ModelQuota{Model: model, ProviderQuota: QuotaFor(windows, adapter, model).projection()})
	}
	return states
}

func (w QuotaWindow) projection() client.ProviderQuota {
	if w.End.IsZero() {
		return client.ProviderQuota{State: "available"}
	}
	return client.ProviderQuota{State: "exhausted", ExhaustedAt: new(w.start.UTC()), RenewsAt: new(w.End.UTC()), Reason: w.Reason}
}

// QuotaWindows merges the quota windows the hub saw in memory with the active
// pauses of stored tasks.
func (h *Monitor) QuotaWindows(ctx context.Context, now time.Time) (map[QuotaKey]QuotaWindow, error) {
	quotas, err := h.Store.ActiveProviderQuotas(ctx, now)
	if err != nil {
		return nil, err
	}
	windows := h.quotas.snapshot(now)
	if windows == nil {
		windows = make(map[QuotaKey]QuotaWindow)
	}
	for _, q := range quotas {
		// A pause with an unnamed model came from a profile on the adapter's
		// default model, so it marks the whole provider.
		key := QuotaKey{q.Provider, q.Model}
		if q.RenewsAt.After(windows[key].End) {
			windows[key] = QuotaWindow{start: q.ExhaustedAt, End: q.RenewsAt, Reason: q.Reason}
		}
	}
	return windows, nil
}

const (
	// DefaultQuotaPause applies when the provider does not say when its limit lifts.
	DefaultQuotaPause = 15 * time.Minute
)
