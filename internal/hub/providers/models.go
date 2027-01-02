package providers

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
)

const (
	modelTTL        = 5 * time.Minute
	modelFailureTTL = 30 * time.Second
)

var modelProviders = []string{"codex", "claude", "antigravity"}

type modelReading struct {
	done    chan struct{}
	row     client.ProviderModels
	expires time.Time
}

// ErrModelProvider identifies an unknown provider filter.
var ErrModelProvider = errors.New("unknown model provider")

// Models reads one provider's catalog, or all real providers when id is empty.
// Readings are shared even when the caller who started one disconnects.
func (h *Monitor) Models(ctx context.Context, id string, refresh bool) (client.ModelsReport, error) {
	ids := modelProviders
	if id != "" {
		if id != "fake" && !slices.Contains(modelProviders, id) {
			return client.ModelsReport{}, ErrModelProvider
		}
		ids = []string{id}
	}
	readings := make([]*modelReading, 0, len(ids))
	for _, provider := range ids {
		readings = append(readings, h.modelReading(provider, refresh))
	}
	rows := make([]client.ProviderModels, 0, len(ids))
	for _, reading := range readings {
		select {
		case <-ctx.Done():
			return client.ModelsReport{}, ctx.Err()
		case <-reading.done:
			row := reading.row
			row.Models = slices.Clone(row.Models)
			for i := range row.Models {
				row.Models[i].ReasoningLevels = slices.Clone(row.Models[i].ReasoningLevels)
			}
			rows = append(rows, row)
		}
	}
	return client.ModelsReport{Providers: rows}, nil
}

func (h *Monitor) modelReading(id string, refresh bool) *modelReading {
	h.mu.Lock()
	defer h.mu.Unlock()
	if previous := h.models[id]; previous != nil {
		if previous.expires.IsZero() || (!refresh && h.Now().Before(previous.expires)) {
			return previous
		}
	}
	reading := &modelReading{done: make(chan struct{})}
	if h.models == nil {
		h.models = make(map[string]*modelReading)
	}
	h.models[id] = reading
	go h.readModels(id, reading)
	return reading
}

func (h *Monitor) readModels(id string, reading *modelReading) {
	base := h.ProbeContext
	if base == nil {
		base = context.Background()
	}
	ctx, cancel := context.WithTimeout(base, agents.ModelTimeout)
	defer cancel()
	row := client.ProviderModels{ID: id, State: "unsupported", Models: []client.AvailableModel{}}
	if reader := h.ModelReaders[id]; reader != nil {
		auth := make(chan agents.AuthState, 1)
		go func() {
			if probe := h.Probes[id]; probe != nil {
				auth <- probe(ctx).Auth
			} else {
				auth <- agents.AuthUnknown
			}
		}()
		models, err := reader(ctx)
		if err == nil && len(models) == 0 {
			err = agents.ErrNoModels
		}
		row.State = modelState(err)
		select {
		case state := <-auth:
			if state == agents.AuthSignedOut && row.State != "not_installed" {
				row.State = "signed_out"
			}
		case <-ctx.Done():
		}
		if row.State == "ok" {
			for _, model := range models {
				row.Models = append(row.Models, availableModel(model))
			}
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	ttl := modelFailureTTL
	if row.State == "ok" {
		ttl = modelTTL
	}
	row.CheckedAt = h.Now().UTC()
	reading.row, reading.expires = row, row.CheckedAt.Add(ttl)
	close(reading.done)
}

func modelState(err error) string {
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, agents.ErrModelCLIAbsent):
		return "not_installed"
	case errors.Is(err, context.DeadlineExceeded):
		return "timed_out"
	case errors.Is(err, agents.ErrModelTooLarge):
		return "too_large"
	case errors.Is(err, agents.ErrNoModels):
		return "empty"
	case errors.Is(err, agents.ErrModelOutput):
		return "invalid_output"
	default:
		return "unavailable"
	}
}

func availableModel(model agents.Model) client.AvailableModel {
	row := client.AvailableModel{ID: model.ID, Name: model.Name, Description: model.Description, DefaultReasoningLevel: model.DefaultReasoningLevel}
	for _, level := range model.ReasoningLevels {
		row.ReasoningLevels = append(row.ReasoningLevels, client.ReasoningLevel{Effort: level.Effort, Description: level.Description})
	}
	return row
}
