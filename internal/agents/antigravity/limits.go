package antigravity

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
)

// Limits reads the usage groups reported by Antigravity.
func Limits(ctx context.Context, executable string) (agents.Limits, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	output, err := agents.LimitCommand(ctx, executable, "antigravity", nil, nil, "usage", "--json")
	if err != nil {
		return agents.Limits{}, err
	}
	return parseLimits(output)
}

func parseLimits(output []byte) (agents.Limits, error) {
	var reply struct {
		Command struct {
			Data struct {
				Groups []struct {
					Name    string `json:"name"`
					Buckets []struct {
						Window    string   `json:"window"`
						Remaining *float64 `json:"remaining_fraction"`
						Reset     string   `json:"reset_time"`
					} `json:"buckets"`
				} `json:"groups"`
			} `json:"data"`
		} `json:"command"`
	}
	if err := json.Unmarshal(output, &reply); err != nil || reply.Command.Data.Groups == nil {
		return agents.Limits{}, errors.New("invalid antigravity usage response")
	}
	var limits agents.Limits
	for _, group := range reply.Command.Data.Groups {
		for _, bucket := range group.Buckets {
			if bucket.Remaining == nil {
				return agents.Limits{}, errors.New("missing antigravity remaining fraction")
			}
			window := agents.LimitWindow{Group: group.Name, UsedPercent: (1 - *bucket.Remaining) * 100}
			switch bucket.Window {
			case "weekly":
				window.Minutes = 10080
			case "5h":
				window.Minutes = 300
			}
			window.ResetsAt, _ = time.Parse(time.RFC3339, bucket.Reset)
			limits.Windows = append(limits.Windows, window)
		}
	}
	return limits, nil
}
