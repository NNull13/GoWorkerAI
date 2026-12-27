package providers

import (
	"context"
	"errors"
	"math"
	"slices"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
)

var limitProviders = [...]string{"codex", "claude", "antigravity"}

type limitEntry struct {
	report     client.ProviderLimits
	windows    []agents.LimitWindow
	checked    time.Time
	quotaCheck time.Time
	revision   uint64
	unsafe     bool
}

const (
	limitsTTL          = 5 * time.Minute
	limitsRefreshTTL   = 30 * time.Second
	quotaCheckInterval = 10 * time.Minute
)

type limitCache struct {
	entries [len(limitProviders)]limitEntry
	flight  chan struct{}
	ready   bool
}

// Limits returns the latest provider usage. Only the first request needs to
// wait for the shared reading; later requests can use the previous report.
func (h *Monitor) Limits(ctx context.Context, refresh bool) (client.LimitsReport, error) {
	for {
		if err := ctx.Err(); err != nil {
			return client.LimitsReport{}, err
		}
		h.mu.Lock()
		now := h.Now()
		var due []int
		for i, entry := range h.limits.entries {
			if entry.unsafe {
				continue
			}
			ttl := limitsTTL
			if refresh || entry.report.State == "unreadable" {
				ttl = limitsRefreshTTL
			}
			if entry.checked.IsZero() || now.Sub(entry.checked) >= ttl {
				due = append(due, i)
			}
		}
		if len(due) != 0 && h.limits.flight == nil {
			h.startLimits(due, true)
		}
		flight := h.limits.flight
		if h.limits.ready || flight == nil {
			h.limits.ready = true
			report := h.limitReport(now)
			h.mu.Unlock()
			return report, nil
		}
		h.mu.Unlock()
		select {
		case <-ctx.Done():
			return client.LimitsReport{}, ctx.Err()
		case <-flight:
			h.mu.Lock()
			if h.limits.ready {
				report := h.limitReport(h.Now())
				h.mu.Unlock()
				return report, nil
			}
			h.mu.Unlock()
		}
	}
}

// quotaReading uses the same flight and cache as Limits. If the cache cannot
// answer, it reads only the provider with waiting work.
func (h *Monitor) quotaReading(ctx context.Context, provider string, refusedAt time.Time, manual bool) (client.ProviderLimits, bool, error) {
	index := slices.Index(limitProviders[:], provider)
	if index < 0 {
		return client.ProviderLimits{ID: provider, State: "unsupported"}, false, nil
	}
	finished := false
	for {
		if err := ctx.Err(); err != nil {
			return client.ProviderLimits{}, false, err
		}
		h.mu.Lock()
		now := h.Now()
		entry := h.limits.entries[index]
		ttl := limitsTTL
		if manual {
			ttl = limitsRefreshTTL
		}
		recent := !entry.checked.IsZero() && now.Sub(entry.checked) < limitsTTL
		fresh := entry.checked.UnixMilli() > refusedAt.UnixMilli() && now.Sub(entry.checked) < ttl
		cooling := !manual && !entry.quotaCheck.IsZero() && now.Sub(entry.quotaCheck) < quotaCheckInterval
		if finished || fresh || entry.unsafe || (cooling && h.limits.flight == nil) {
			report := limitRow(index, entry.report, now)
			h.mu.Unlock()
			return report, recent && report.State == "ok" && windowsHaveRoom(entry.windows, now), nil
		}
		if h.limits.flight == nil {
			if !manual {
				h.limits.entries[index].quotaCheck = now
			}
			h.startLimits([]int{index}, false)
			finished = true
		}
		flight := h.limits.flight
		h.mu.Unlock()
		select {
		case <-ctx.Done():
			return client.ProviderLimits{}, false, ctx.Err()
		case <-flight:
		}
	}
}

func windowsHaveRoom(windows []agents.LimitWindow, now time.Time) bool {
	groups := make(map[string]bool)
	for _, window := range windows {
		if _, seen := groups[window.Group]; !seen {
			groups[window.Group] = false
		}
		if !window.ResetsAt.IsZero() && !window.ResetsAt.After(now) {
			continue
		}
		if !(window.UsedPercent >= 0 && window.UsedPercent < 100) {
			return false
		}
		groups[window.Group] = true
	}
	for _, active := range groups {
		if !active {
			return false
		}
	}
	return len(groups) > 0
}

// startLimits starts a shared flight while the monitor mutex is held.
func (h *Monitor) startLimits(due []int, public bool) {
	h.limits.flight = make(chan struct{})
	go h.readLimits(h.limits.flight, h.limits.entries, due, public)
}

func (h *Monitor) limitReport(now time.Time) client.LimitsReport {
	rows := make([]client.ProviderLimits, len(limitProviders))
	for i, entry := range h.limits.entries {
		rows[i] = limitRow(i, entry.report, now)
	}
	return client.LimitsReport{Providers: rows}
}

func limitRow(index int, row client.ProviderLimits, now time.Time) client.ProviderLimits {
	if row.State == "" {
		row = client.ProviderLimits{ID: limitProviders[index], State: "unreadable"}
	}
	if row.ReadAt != nil {
		readAt := *row.ReadAt
		row.ReadAt = &readAt
	}
	windows := make([]client.LimitWindow, 0, len(row.Windows))
	for _, window := range row.Windows {
		if window.ResetsAt != nil {
			if !window.ResetsAt.After(now) {
				continue
			}
			reset := *window.ResetsAt
			window.ResetsAt = &reset
		}
		windows = append(windows, window)
	}
	row.Windows = windows
	return row
}

func (h *Monitor) forgetLimits(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i, provider := range limitProviders {
		if provider == id {
			h.limits.entries[i].checked = time.Time{}
			h.limits.entries[i].revision++
			break
		}
	}
}

type limitResult struct {
	index   int
	state   string
	reading agents.Limits
	readAt  time.Time
}

func (h *Monitor) readLimits(done chan struct{}, previous [len(limitProviders)]limitEntry, due []int, public bool) {
	base := h.ProbeContext
	if base == nil {
		base = context.Background()
	}
	ctx, cancel := context.WithTimeout(base, 12*time.Second)
	defer cancel()
	results := make(chan limitResult, len(due))
	readings := make(map[int]limitResult, len(due))
	for _, i := range due {
		go func() { results <- h.readProviderLimits(ctx, i) }()
	}
	for len(readings) < len(due) {
		select {
		case result := <-results:
			readings[result.index] = result
		case <-ctx.Done():
			now := h.Now().UTC()
			for _, i := range due {
				if _, ok := readings[i]; !ok {
					readings[i] = limitResult{index: i, state: "unreadable", readAt: now}
				}
			}
		}
	}
	h.mu.Lock()
	for i, result := range readings {
		h.saveLimits(result, previous[i].revision)
	}
	h.limits.ready = h.limits.ready || public
	h.limits.flight = nil
	close(done)
	h.mu.Unlock()
}

func (h *Monitor) readProviderLimits(ctx context.Context, index int) (result limitResult) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	result.index = index
	defer func() { result.readAt = h.Now().UTC() }()
	id := limitProviders[index]
	probe := h.Probes[id]
	if probe == nil {
		result.state = "not_installed"
		return result
	}
	connection := probe(ctx)
	reader := h.LimitReaders[id]
	switch {
	case ctx.Err() != nil:
		result.state = "unreadable"
	case !connection.Installed:
		result.state = "not_installed"
	case connection.Auth == agents.AuthSignedOut:
		result.state = "signed_out"
	case reader == nil:
		result.state = "unsupported"
	default:
		reading, err := reader(ctx)
		switch {
		case errors.Is(err, agents.ErrUnsafeLimits):
			h.mu.Lock()
			entry := &h.limits.entries[index]
			entry.unsafe = true
			entry.report = client.ProviderLimits{ID: id, State: "unsupported"}
			h.mu.Unlock()
			result.state = "unsupported"
		case errors.Is(err, agents.ErrLimitsUnsupported):
			result.state = "unsupported"
		case err != nil || ctx.Err() != nil:
			result.state = "unreadable"
		default:
			result.state, result.reading = "ok", reading
		}
	}
	return result
}

// saveLimits applies a reading while the monitor mutex is held.
func (h *Monitor) saveLimits(result limitResult, revision uint64) {
	entry := &h.limits.entries[result.index]
	if entry.revision != revision || entry.unsafe {
		return
	}
	entry.checked = result.readAt
	id := limitProviders[result.index]
	switch result.state {
	case "ok":
		entry.windows = result.reading.Windows
		windows := make([]client.LimitWindow, 0, len(result.reading.Windows))
		for _, w := range result.reading.Windows {
			window := client.LimitWindow{Group: w.Group, Minutes: w.Minutes, UsedPercent: math.Round(10*min(100, max(0, w.UsedPercent))) / 10}
			if reset := w.ResetsAt.UTC(); !reset.IsZero() && reset.Year() >= 0 && reset.Year() <= 9999 {
				window.ResetsAt = &reset
			}
			windows = append(windows, window)
		}
		entry.report = client.ProviderLimits{ID: id, State: result.state, ReadAt: &result.readAt, Plan: result.reading.Plan, Windows: windows}
	case "unreadable":
		entry.report.ID, entry.report.State = id, result.state
	default:
		entry.report = client.ProviderLimits{ID: id, State: result.state}
	}
}
