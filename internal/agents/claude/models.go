package claude

import (
	"bytes"
	"context"
	"encoding/json"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
)

const modelRequestID = "goworker-models"

// Models starts a control session and sends only an initialize request.
func Models(ctx context.Context, executable string) ([]agents.Model, error) {
	stdin := `{"type":"control_request","request_id":"` + modelRequestID + `","request":{"subtype":"initialize"}}` + "\n"
	output, err := agents.ModelCommand(ctx, executable, "claude", stdin, isModelReply,
		"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
		"--restricted", "--strict-mcp-config", "--no-session-persistence")
	if err != nil {
		return nil, err
	}
	return parseModels(output)
}

type controlResponse struct {
	Type  string `json:"type"`
	Reply struct {
		RequestID string          `json:"request_id"`
		Subtype   string          `json:"subtype"`
		Payload   json.RawMessage `json:"response"`
	} `json:"response"`
}

func (r controlResponse) matches() bool {
	return r.Type == "control_response" && r.Reply.RequestID == modelRequestID
}

func isModelReply(line []byte) bool {
	var event controlResponse
	return json.Unmarshal(line, &event) == nil && event.matches()
}

func parseModels(output []byte) ([]agents.Model, error) {
	for line := range bytes.SplitSeq(output, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var event controlResponse
		if json.Unmarshal(line, &event) != nil {
			return nil, agents.ErrModelOutput
		}
		if !event.matches() {
			continue
		}
		var payload struct {
			Models *[]struct {
				Value       string   `json:"value"`
				Name        string   `json:"displayName"`
				Description string   `json:"description"`
				Efforts     []string `json:"supportedEffortLevels"`
			} `json:"models"`
		}
		if event.Reply.Subtype != "success" || json.Unmarshal(event.Reply.Payload, &payload) != nil || payload.Models == nil {
			return nil, agents.ErrModelOutput
		}
		var models []agents.Model
		for _, entry := range *payload.Models {
			model := agents.Model{ID: entry.Value, Name: entry.Name, Description: entry.Description}
			for _, effort := range entry.Efforts {
				model.ReasoningLevels = append(model.ReasoningLevels, agents.ReasoningLevel{Effort: effort})
			}
			models = append(models, model)
		}
		return agents.ValidateModels(models)
	}
	if len(bytes.TrimSpace(output)) == 0 {
		return nil, agents.ErrNoModels
	}
	return nil, agents.ErrModelOutput
}
