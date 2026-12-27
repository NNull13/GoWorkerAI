package providers

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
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

// snapshot drops expired windows while the quota mutex is held.
func (q *modelQuotas) snapshot(now time.Time) map[QuotaKey]QuotaWindow {
	maps.DeleteFunc(q.windows, func(_ QuotaKey, window QuotaWindow) bool {
		return !window.End.After(now)
	})
	if q.windows == nil {
		return make(map[QuotaKey]QuotaWindow)
	}
	return maps.Clone(q.windows)
}

// remember updates the window while the quota mutex is held.
func (q *modelQuotas) remember(key QuotaKey, window QuotaWindow) {
	maps.DeleteFunc(q.windows, func(_ QuotaKey, old QuotaWindow) bool { return !old.End.After(window.start) })
	if q.windows == nil {
		q.windows = make(map[QuotaKey]QuotaWindow)
	}
	old := q.windows[key]
	if !window.End.After(old.End) {
		window.End, window.Reason = old.End, old.Reason
	}
	window.start = laterTime(window.start, old.start)
	q.windows[key] = window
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
	h.quotas.mu.Lock()
	h.quotas.remember(key, window)
	h.quotas.mu.Unlock()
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
	h.quotas.mu.Lock()
	defer h.quotas.mu.Unlock()
	windows, err := h.quotaWindows(ctx, h.Now())
	for key, window := range windows {
		h.quotas.remember(key, window)
	}
	return err
}

// ModelStates returns model quota state in the caller's configuration order.
func (h *Monitor) ModelStates(adapter string, models []string) []client.ModelQuota {
	h.quotas.mu.Lock()
	defer h.quotas.mu.Unlock()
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
	h.quotas.mu.Lock()
	defer h.quotas.mu.Unlock()
	return h.quotaWindows(ctx, now)
}

func (h *Monitor) quotaWindows(ctx context.Context, now time.Time) (map[QuotaKey]QuotaWindow, error) {
	quotas, err := h.Store.ActiveProviderQuotas(ctx, now)
	if err != nil {
		return nil, err
	}
	windows := h.quotas.snapshot(now)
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

// RecoverQuota checks the providers with waiting tasks. When id is set it
// checks only the providers that could release that task, and explains a hold.
func (h *Monitor) RecoverQuota(ctx context.Context, id string) (bool, string, error) {
	waits, err := h.Store.QuotaWaits(ctx, h.Now(), "")
	if err != nil {
		return false, "", err
	}
	byProvider := make(map[string][]storage.QuotaWait)
	for _, wait := range waits {
		for _, provider := range waitingProviders(wait) {
			byProvider[provider] = append(byProvider[provider], wait)
		}
	}
	var details []string
	guarded := false
	released := make(map[string]bool)
	for _, provider := range slices.Sorted(maps.Keys(byProvider)) {
		var refusedAt time.Time
		for _, wait := range byProvider[provider] {
			if (id != "" && id != wait.Task) || released[wait.Task] || !wait.RenewsAt.After(h.Now()) {
				continue
			}
			if wait.Guarded {
				guarded = true
				continue
			}
			refusedAt = laterTime(refusedAt, wait.RefusedAt)
		}
		if refusedAt.IsZero() {
			continue
		}
		reading, room, err := h.quotaReading(ctx, provider, refusedAt, id != "")
		if err != nil {
			return id == "" && len(released) > 0, "", err
		}
		if id != "" {
			details = append(details, quotaReadingSummary(reading, refusedAt))
		}
		if !room || reading.ReadAt.UnixMilli() <= refusedAt.UnixMilli() {
			continue
		}
		ids, err := h.releaseQuota(ctx, provider, *reading.ReadAt, byProvider[provider])
		if err != nil {
			return id == "" && len(released) > 0, "", err
		}
		for _, task := range ids {
			released[task] = true
		}
		if id != "" && released[id] {
			return true, "", nil
		}
	}
	switch {
	case len(details) > 0:
		return false, strings.Join(details, ", "), nil
	case id == "":
		return len(released) > 0, "", nil
	case guarded:
		return false, "the provider refused again after an early resume", nil
	default:
		return false, "no active quota reading is available", nil
	}
}

func waitingProviders(wait storage.QuotaWait) []string {
	var providers []string
	for _, limit := range wait.Limits {
		if !slices.Contains(providers, limit.Provider) {
			providers = append(providers, limit.Provider)
		}
	}
	if len(providers) == 0 && wait.Provider != "" {
		providers = append(providers, wait.Provider)
	}
	return providers
}

func quotaReadingSummary(row client.ProviderLimits, refusedAt time.Time) string {
	if row.State != "ok" {
		return fmt.Sprintf("%s usage is %s", row.ID, strings.ReplaceAll(row.State, "_", " "))
	}
	if row.ReadAt == nil || row.ReadAt.UnixMilli() <= refusedAt.UnixMilli() {
		return row.ID + " usage was read before or at the refusal"
	}
	if len(row.Windows) == 0 {
		return row.ID + " reported no active usage windows"
	}
	var windows []string
	for _, window := range row.Windows {
		summary := fmt.Sprintf("%g%% used", window.UsedPercent)
		if window.Group != "" {
			summary = window.Group + " " + summary
		}
		if window.ResetsAt != nil {
			summary += ", resets " + window.ResetsAt.Format(time.RFC3339)
		}
		windows = append(windows, summary)
	}
	return fmt.Sprintf("%s usage (%s)", row.ID, strings.Join(windows, ", "))
}

func (h *Monitor) releaseQuota(ctx context.Context, provider string, readAt time.Time, waits []storage.QuotaWait) ([]string, error) {
	q := &h.quotas
	q.mu.Lock()
	defer q.mu.Unlock()
	for key, window := range q.windows {
		if key.Adapter == provider && window.End.After(h.Now()) && window.start.UnixMilli() >= readAt.UnixMilli() {
			return nil, nil // a newer refusal won the race with the reading
		}
	}
	ids, err := h.Store.ReadyQuota(ctx, provider, readAt, waits)
	if err != nil || len(ids) == 0 {
		return ids, err
	}
	maps.DeleteFunc(q.windows, func(key QuotaKey, _ QuotaWindow) bool { return key.Adapter == provider })
	return ids, nil
}

func laterTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
