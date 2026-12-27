package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
)

// Limits reads usage only from a version known to implement /usage locally.
func Limits(ctx context.Context, executable string) (agents.Limits, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	path, err := exec.LookPath(executable)
	if err != nil {
		return agents.Limits{}, agents.ErrLimitsUnsupported
	}
	versionOutput, err := agents.LimitCommand(ctx, path, "claude", nil, nil, "--version")
	if ctx.Err() != nil {
		return agents.Limits{}, fmt.Errorf("read claude version: %w", ctx.Err())
	}
	version := agents.ParseVersion(string(versionOutput), "", " (Claude Code)")
	if err != nil || version == nil || !supportsUsage(*version) {
		return agents.Limits{}, agents.ErrLimitsUnsupported
	}
	output, err := agents.LimitCommand(ctx, path, "claude", nil, nil,
		"--restricted", "--strict-mcp-config", "--no-session-persistence", "-p", "/usage", "--output-format", "json")
	limits, parseErr := parseLimits(output, time.Now())
	if errors.Is(parseErr, agents.ErrUnsafeLimits) {
		return agents.Limits{}, parseErr
	}
	if err != nil {
		return agents.Limits{}, err
	}
	return limits, parseErr
}

func supportsUsage(version string) bool {
	numbers, _, prerelease := strings.Cut(version, "-")
	parts := strings.Split(numbers, ".")
	if len(parts) != 3 {
		return false
	}
	var versionParts [3]int
	for i, part := range parts {
		number, err := strconv.Atoi(part)
		if err != nil {
			return false
		}
		versionParts[i] = number
	}
	for i, minimum := range [...]int{2, 1, 358} {
		number := versionParts[i]
		if number != minimum {
			return number > minimum
		}
	}
	return !prerelease
}

var usageLine = regexp.MustCompile(`^(Current session|Current week \(([^)]+)\)): ([0-9]+(?:\.[0-9]+)?)% used($| · )`)

func parseLimits(output []byte, now time.Time) (agents.Limits, error) {
	var reply *struct {
		Command json.RawMessage `json:"local_command"`
		Turns   json.RawMessage `json:"num_turns"`
		Result  json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(output, &reply); err != nil || reply == nil {
		return agents.Limits{}, errors.New("invalid claude usage response")
	}
	var command string
	var turns *int
	if json.Unmarshal(reply.Command, &command) != nil || command != "usage" ||
		json.Unmarshal(reply.Turns, &turns) != nil || turns == nil || *turns != 0 {
		return agents.Limits{}, agents.ErrUnsafeLimits
	}
	var result string
	if err := json.Unmarshal(reply.Result, &result); err != nil {
		return agents.Limits{}, errors.New("invalid claude usage result")
	}
	var limits agents.Limits
	for line := range strings.SplitSeq(result, "\n") {
		match := usageLine.FindStringSubmatch(strings.TrimSpace(line))
		if match == nil {
			continue
		}
		used, err := strconv.ParseFloat(match[3], 64)
		if err != nil {
			continue
		}
		window := agents.LimitWindow{Group: match[2], Minutes: 10080, UsedPercent: used, ResetsAt: textReset(line, now)}
		if match[1] == "Current session" {
			window.Minutes = 300
		}
		if window.Group == "all models" {
			window.Group = ""
		}
		limits.Windows = append(limits.Windows, window)
	}
	if len(limits.Windows) == 0 {
		return agents.Limits{}, errors.New("missing claude usage windows")
	}
	return limits, nil
}
