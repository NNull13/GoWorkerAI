package hub

import (
	"context"
	"time"

	"github.com/NNull13/GoWorkerAI/client"
	"github.com/NNull13/GoWorkerAI/internal/agents"
)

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
			quotas, err := h.db.ActiveProviderQuotas(ctx, now)
			if err != nil {
				return ProviderReport{}, err
			}
			for i := range report.Providers {
				for _, q := range quotas {
					if report.Providers[i].ID == q.Provider {
						a, b := q.ExhaustedAt.UTC(), q.RenewsAt.UTC()
						report.Providers[i].Quota = client.ProviderQuota{State: "exhausted", ExhaustedAt: &a, RenewsAt: &b, Reason: q.Reason}
					}
				}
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
func (h *Hub) probeProviders(done chan struct{}) {
	base := h.probeContext
	if base == nil {
		base = context.Background()
	}
	ctx, cancel := context.WithTimeout(base, 8*time.Second)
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
