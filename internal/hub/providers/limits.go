package providers

import (
	"context"
	"errors"
	"math"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
)

var limitProviders = [...]string{"codex", "claude", "antigravity"}

type limitEntry struct {
	report   client.ProviderLimits
	checked  time.Time
	revision uint64
	unsafe   bool
}

type limitCache struct {
	entries [len(limitProviders)]limitEntry
	flight  chan struct{}
	ready   bool
}

// Limits returns the latest provider usage. Only the first request needs to
// wait for the shared reading; later requests can use the previous report.
func (h *Monitor) Limits(ctx context.Context, refresh bool) (client.LimitsReport, error) {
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
		ttl := 5 * time.Minute
		if refresh || entry.report.State == "unreadable" {
			ttl = 30 * time.Second
		}
		if entry.checked.IsZero() || now.Sub(entry.checked) >= ttl {
			due = append(due, i)
		}
	}
	if len(due) != 0 && h.limits.flight == nil {
		h.limits.flight = make(chan struct{})
		go h.readLimits(h.limits.flight, h.limits.entries, due)
	}
	if h.limits.ready {
		report := h.limitReport(now)
		h.mu.Unlock()
		return report, nil
	}
	flight := h.limits.flight
	h.mu.Unlock()
	select {
	case <-ctx.Done():
		return client.LimitsReport{}, ctx.Err()
	case <-flight:
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.limitReport(h.Now()), nil
	}
}

func (h *Monitor) limitReport(now time.Time) client.LimitsReport {
	rows := make([]client.ProviderLimits, len(limitProviders))
	for i, id := range limitProviders {
		row := h.limits.entries[i].report
		if row.State == "" {
			row = client.ProviderLimits{ID: id, State: "unreadable"}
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
		rows[i] = row
	}
	return client.LimitsReport{Providers: rows}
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

func (h *Monitor) readLimits(done chan struct{}, previous [len(limitProviders)]limitEntry, due []int) {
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
	h.limits.ready = true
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
