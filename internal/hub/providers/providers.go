// Package providers reads provider connections, model catalogs, and quota.
package providers

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/catalogs"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
)

// Monitor probes providers and caches their limits and model catalogs.
type Monitor struct {
	Store        storage.Store
	Now          func() time.Time
	Probes       map[string]func(context.Context) agents.Connection
	LimitReaders map[string]agents.LimitReader
	ModelReaders map[string]agents.ModelReader
	ProbeContext context.Context
	Catalogs     *catalogs.Catalogs
	quotas       modelQuotas
	mu           sync.Mutex
	cache        ProviderReport
	flight       chan struct{}
	limits       limitCache
	models       map[string]*modelReading
}

// ProbeTimeout bounds one provider connection probe.
const ProbeTimeout = 8 * time.Second

// ProviderReport contains the connection and quota projection.
type ProviderReport = client.ProviderReport

// Providers returns cached connection checks and fresh quota information.
func (h *Monitor) Providers(ctx context.Context, refresh bool) (ProviderReport, error) {
	for {
		h.mu.Lock()
		now := h.Now()
		age := now.Sub(h.cache.CheckedAt)
		valid := !h.cache.CheckedAt.IsZero() && age < time.Minute && (!refresh || age < 5*time.Second)
		if valid {
			report := h.cache
			report.Providers = append([]client.Provider(nil), report.Providers...)
			h.mu.Unlock()
			if err := h.projectProviderQuotas(ctx, now, report.Providers); err != nil {
				return ProviderReport{}, err
			}
			return report, nil
		}
		flight := h.flight
		if flight == nil {
			flight = make(chan struct{})
			h.flight = flight
			go h.probeProviders(flight)
		}
		h.mu.Unlock()
		select {
		case <-ctx.Done():
			return ProviderReport{}, ctx.Err()
		case <-flight:
			refresh = false
		}
	}
}

// IsSignedOut reports whether the last check found the provider signed out. It
// says no when it cannot tell.
func (h *Monitor) IsSignedOut(ctx context.Context, adapter string) bool {
	report, err := h.Providers(ctx, false)
	return err == nil && slices.ContainsFunc(report.Providers, func(provider client.Provider) bool {
		return provider.ID == adapter && provider.Auth == string(agents.AuthSignedOut)
	})
}

func (h *Monitor) projectProviderQuotas(ctx context.Context, now time.Time, providers []client.Provider) error {
	catalog, err := h.Catalogs.ActiveCatalog(ctx)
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

	windows, err := h.QuotaWindows(ctx, now)
	if err != nil {
		return err
	}
	for i := range providers {
		p := &providers[i]
		names := models[p.ID]
		slices.Sort(names)
		names = slices.Compact(names)
		p.Models = modelStates(windows, p.ID, names)
		var earliest QuotaWindow
		for _, name := range names {
			q := QuotaFor(windows, p.ID, name)
			if q.End.IsZero() {
				earliest = QuotaWindow{}
				break
			}
			if earliest.End.IsZero() || q.End.Before(earliest.End) {
				earliest = q
			}
		}
		if len(names) == 0 {
			earliest = windows[QuotaKey{p.ID, ""}]
		}
		p.Quota = earliest.projection()
	}
	return nil
}

func (h *Monitor) probeProviders(done chan struct{}) {
	base := h.ProbeContext
	if base == nil {
		base = context.Background()
	}
	ctx, cancel := context.WithTimeout(base, ProbeTimeout)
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
		if probe := h.Probes[id]; probe != nil {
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
	h.mu.Lock()
	h.cache = ProviderReport{CheckedAt: h.Now().UTC(), Providers: rows}
	h.flight = nil
	close(done)
	h.mu.Unlock()
}
