package hub

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
)

// providerProbeTimeout bounds one provider connection probe.
const providerProbeTimeout = 8 * time.Second

// ProviderReport contains the connection and quota projection.
type ProviderReport = client.ProviderReport

// Providers returns cached connection checks and fresh quota information.
func (h *Hub) Providers(ctx context.Context, refresh bool) (ProviderReport, error) {
	for {
		h.providerMu.Lock()
		now := h.now()
		age := now.Sub(h.providerCache.CheckedAt)
		valid := !h.providerCache.CheckedAt.IsZero() && age < time.Minute && (!refresh || age < 5*time.Second)
		if valid {
			report := h.providerCache
			report.Providers = append([]client.Provider(nil), report.Providers...)
			h.providerMu.Unlock()
			if err := h.projectProviderQuotas(ctx, now, report.Providers); err != nil {
				return ProviderReport{}, err
			}
			return report, nil
		}
		flight := h.providerFlight
		if flight == nil {
			flight = make(chan struct{})
			h.providerFlight = flight
			go h.probeProviders(flight)
		}
		h.providerMu.Unlock()
		select {
		case <-ctx.Done():
			return ProviderReport{}, ctx.Err()
		case <-flight:
			refresh = false
		}
	}
}

func (h *Hub) projectProviderQuotas(ctx context.Context, now time.Time, providers []client.Provider) error {
	catalog, err := h.activeCatalog(ctx)
	if err != nil && !errors.Is(err, storage.ErrNotFound) {
		return err
	}
	models := make(map[string][]string)
	for _, profile := range catalog.Profiles {
		for _, choice := range profile.Choices() {
			if choice.Model != "" {
				models[choice.Adapter] = append(models[choice.Adapter], choice.Model)
			}
		}
	}

	windows, err := h.quotaWindows(ctx, now)
	if err != nil {
		return err
	}
	for i := range providers {
		p := &providers[i]
		names := models[p.ID]
		slices.Sort(names)
		names = slices.Compact(names)
		p.Models = modelStates(windows, p.ID, names)
		var earliest quotaWindow
		for _, name := range names {
			q := quotaFor(windows, p.ID, name)
			if q.end.IsZero() {
				earliest = quotaWindow{}
				break
			}
			if earliest.end.IsZero() || q.end.Before(earliest.end) {
				earliest = q
			}
		}
		if len(names) == 0 {
			earliest = windows[quotaKey{p.ID, ""}]
		}
		p.Quota = earliest.projection()
	}
	return nil
}

// quotaWindows merges the quota windows the hub saw in memory with the active
// pauses of stored tasks.
func (h *Hub) quotaWindows(ctx context.Context, now time.Time) (map[quotaKey]quotaWindow, error) {
	quotas, err := h.db.ActiveProviderQuotas(ctx, now)
	if err != nil {
		return nil, err
	}
	windows := h.modelQuotas.snapshot(now)
	if windows == nil {
		windows = make(map[quotaKey]quotaWindow)
	}
	for _, q := range quotas {
		// A pause with an unnamed model came from a profile on the adapter's
		// default model, so it marks the whole provider.
		key := quotaKey{q.Provider, q.Model}
		if q.RenewsAt.After(windows[key].end) {
			windows[key] = quotaWindow{start: q.ExhaustedAt, end: q.RenewsAt, reason: q.Reason}
		}
	}
	return windows, nil
}

func (h *Hub) probeProviders(done chan struct{}) {
	base := h.probeContext
	if base == nil {
		base = context.Background()
	}
	ctx, cancel := context.WithTimeout(base, providerProbeTimeout)
	defer cancel()
	ids := []string{"codex", "claude", "antigravity", "fake"}
	hints := []string{"codex login", "claude auth login", "agy login"}
	rows := make([]client.Provider, 4)
	type result struct {
		index      int
		connection agents.Connection
	}
	results := make(chan result, 3)
	pending := 0
	for i, id := range ids {
		rows[i] = client.Provider{ID: id, Auth: string(agents.AuthUnknown), Quota: client.ProviderQuota{State: "available"}}
		if i < 3 {
			rows[i].LoginCommand = &hints[i]
		}
		if id == "fake" {
			v := "built-in"
			rows[i].Installed = true
			rows[i].Version = &v
			rows[i].Auth = string(agents.AuthSignedIn)
			continue
		}
		if probe := h.providerProbes[id]; probe != nil {
			pending++
			go func(i int) { results <- result{i, probe(ctx)} }(i)
		}
	}
	for pending > 0 {
		select {
		case r := <-results:
			rows[r.index].Installed = r.connection.Installed
			rows[r.index].Version = r.connection.Version
			rows[r.index].Auth = string(r.connection.Auth)
			pending--
		case <-ctx.Done():
			pending = 0
		}
	}
	h.providerMu.Lock()
	h.providerCache = ProviderReport{CheckedAt: h.now().UTC(), Providers: rows}
	h.providerFlight = nil
	close(done)
	h.providerMu.Unlock()
}
