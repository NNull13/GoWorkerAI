package codex

import (
	"context"
	"encoding/json"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
)

// Models reads the visible models from a Codex CLI.
func Models(ctx context.Context, executable string) ([]agents.Model, error) {
	output, err := agents.ModelCommand(ctx, executable, "codex", "", nil, "debug", "models")
	if err != nil {
		return nil, err
	}
	return parseModels(output)
}

func parseModels(output []byte) ([]agents.Model, error) {
	var catalog struct {
		Models *[]struct {
			Slug        string                  `json:"slug"`
			Name        string                  `json:"display_name"`
			Description string                  `json:"description"`
			Visibility  string                  `json:"visibility"`
			Levels      []agents.ReasoningLevel `json:"supported_reasoning_levels"`
			Default     string                  `json:"default_reasoning_level"`
		} `json:"models"`
	}
	if json.Unmarshal(output, &catalog) != nil || catalog.Models == nil {
		return nil, agents.ErrModelOutput
	}
	var models []agents.Model
	for _, entry := range *catalog.Models {
		if entry.Visibility != "hide" {
			models = append(models, agents.Model{ID: entry.Slug, Name: entry.Name, Description: entry.Description,
				ReasoningLevels: entry.Levels, DefaultReasoningLevel: entry.Default})
		}
	}
	return agents.ValidateModels(models)
}
