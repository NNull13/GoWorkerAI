package antigravity

import (
	"context"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
)

// Models reads the models advertised by an Antigravity CLI.
func Models(ctx context.Context, executable string) ([]agents.Model, error) {
	output, err := agents.ModelCommand(ctx, executable, "antigravity", "", nil, "models")
	if err != nil {
		return nil, err
	}
	return parseModels(output)
}

func parseModels(output []byte) ([]agents.Model, error) {
	var models []agents.Model
	for line := range strings.SplitSeq(string(output), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		id, name, ok := strings.Cut(line, "\t")
		if !ok {
			return nil, agents.ErrModelOutput
		}
		models = append(models, agents.Model{ID: id, Name: name})
	}
	return agents.ValidateModels(models)
}
