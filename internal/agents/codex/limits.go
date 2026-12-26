package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
)

const initializeLimits = `{"id":1,"method":"initialize","params":{"clientInfo":{"name":"goworker","version":"2"}}}` + "\n"
const requestLimits = `{"method":"initialized"}` + "\n" + `{"id":2,"method":"account/rateLimits/read"}` + "\n"

// Limits reads the account rate limits from the app server.
func Limits(ctx context.Context, executable string) (agents.Limits, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	input, requests, err := os.Pipe()
	if err != nil {
		return agents.Limits{}, fmt.Errorf("open app server input: %w", err)
	}
	defer input.Close()
	defer requests.Close()
	stop := context.AfterFunc(ctx, func() { _ = requests.Close() })
	defer stop()
	if _, err := io.WriteString(requests, initializeLimits); err != nil {
		return agents.Limits{}, fmt.Errorf("initialize app server: %w", err)
	}
	initialized := false
	lines := process.NewLines(func(line []byte, tooLong bool) {
		var reply struct {
			ID    int             `json:"id"`
			Error json.RawMessage `json:"error"`
		}
		if tooLong || json.Unmarshal(line, &reply) != nil {
			return
		}
		switch {
		case reply.ID == 1 && !initialized && !rpcError(reply.Error):
			initialized = true
			_, _ = io.WriteString(requests, requestLimits)
		case reply.ID == 1 && rpcError(reply.Error), reply.ID == 2:
			_ = requests.Close()
		}
	})
	output, err := agents.LimitCommand(ctx, executable, "codex", input, lines.Write, "app-server")
	if err != nil {
		return agents.Limits{}, err
	}
	return parseLimits(output)
}

func rpcError(raw json.RawMessage) bool {
	return len(raw) != 0 && !bytes.Equal(raw, []byte("null"))
}

type rateWindow struct {
	Used     *float64 `json:"usedPercent"`
	Minutes  int      `json:"windowDurationMins"`
	ResetsAt *int64   `json:"resetsAt"`
}

type rateGroup struct {
	ID        string      `json:"limitId"`
	Name      string      `json:"limitName"`
	Plan      string      `json:"planType"`
	Primary   *rateWindow `json:"primary"`
	Secondary *rateWindow `json:"secondary"`
}

func parseLimits(output []byte) (agents.Limits, error) {
	for line := range bytes.SplitSeq(output, []byte("\n")) {
		var reply struct {
			ID     int             `json:"id"`
			Error  json.RawMessage `json:"error"`
			Result *struct {
				Default *rateGroup           `json:"rateLimits"`
				Groups  map[string]rateGroup `json:"rateLimitsByLimitId"`
			} `json:"result"`
		}
		if json.Unmarshal(line, &reply) != nil || reply.ID != 2 {
			continue
		}
		if rpcError(reply.Error) || reply.Result == nil {
			break
		}
		if len(reply.Result.Groups) == 0 && reply.Result.Default == nil {
			break
		}
		var limits agents.Limits
		if group := reply.Result.Default; group != nil {
			limits.Plan = group.Plan
		}
		groups := reply.Result.Groups
		if len(groups) == 0 {
			groups = map[string]rateGroup{reply.Result.Default.ID: *reply.Result.Default}
		}
		if plan := groups["codex"].Plan; plan != "" {
			limits.Plan = plan
		}
		for _, id := range slices.Sorted(maps.Keys(groups)) {
			group := groups[id]
			if id == "codex" {
				group.Name = ""
			}
			if limits.Plan == "" {
				limits.Plan = group.Plan
			}
			for _, w := range []*rateWindow{group.Primary, group.Secondary} {
				if w == nil {
					continue
				}
				if w.Used == nil {
					return agents.Limits{}, errors.New("missing app server usage percentage")
				}
				window := agents.LimitWindow{Group: group.Name, Minutes: w.Minutes, UsedPercent: *w.Used}
				if w.ResetsAt != nil {
					window.ResetsAt = time.Unix(*w.ResetsAt, 0).UTC()
				}
				limits.Windows = append(limits.Windows, window)
			}
		}
		return limits, nil
	}
	return agents.Limits{}, errors.New("missing or invalid app server usage response")
}
