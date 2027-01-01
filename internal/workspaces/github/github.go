// Package github opens and changes pull requests with the logged-in `gh` command
// line, so no credential passes through the daemon.
package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
)

const (
	timeout   = time.Minute
	maxStderr = 300
	maxOutput = 4 << 20

	fields = "number,url,title,body,headRefName,baseRefName,headRefOid,isDraft,state,statusCheckRollup"
)

// PullRequests implements workspaces.PullRequests for the repository that gh
// finds in the remotes of a project.
type PullRequests struct{}

var _ workspaces.PullRequests = PullRequests{}

type pullRequest struct {
	Number      int     `json:"number"`
	URL         string  `json:"url"`
	Title       string  `json:"title"`
	Body        string  `json:"body"`
	HeadRefName string  `json:"headRefName"`
	BaseRefName string  `json:"baseRefName"`
	HeadRefOid  string  `json:"headRefOid"`
	IsDraft     bool    `json:"isDraft"`
	State       string  `json:"state"`
	Checks      []check `json:"statusCheckRollup"`
	// CrossRepository is a pull request of a fork, which only Find asks for.
	CrossRepository bool `json:"isCrossRepository"`
}

// check is a check run, which has a status and a conclusion, or a commit status,
// which has a state.
type check struct {
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	State      string `json:"state"`
}

func (p pullRequest) domain() workspaces.PullRequest {
	return workspaces.PullRequest{Number: p.Number, URL: p.URL, Title: p.Title, Body: p.Body, Branch: p.HeadRefName, Into: p.BaseRefName,
		Commit: p.HeadRefOid, Draft: p.IsDraft, State: strings.ToLower(p.State), Checks: stateOf(p.Checks)}
}

// stateOf sums the checks up: one that failed counts more than one that runs.
func stateOf(checks []check) string {
	state := ""
	for _, c := range checks {
		result := c.State
		if result == "" {
			if result = c.Conclusion; c.Status != "COMPLETED" {
				result = "PENDING"
			}
		}
		switch result {
		case "SUCCESS", "NEUTRAL", "SKIPPED":
			if state == "" {
				state = workspaces.ChecksPassed
			}
		case "PENDING", "EXPECTED", "":
			state = workspaces.ChecksPending
		default:
			return workspaces.ChecksFailed
		}
	}
	return state
}

// Find returns the open pull request of a branch, or nil.
func (PullRequests) Find(ctx context.Context, project, branch string) (*workspaces.PullRequest, error) {
	out, err := run(ctx, project, "", "pr", "list", "--state", "open", "--head", branch, "--json", fields+",isCrossRepository")
	if err != nil {
		return nil, err
	}
	var found []pullRequest
	if err := json.Unmarshal(out, &found); err != nil {
		return nil, fmt.Errorf("read the pull requests of %s: %w", branch, err)
	}
	for _, pr := range found {
		// A fork can have a branch with the same name.
		if !pr.CrossRepository {
			value := pr.domain()
			return &value, nil
		}
	}
	return nil, nil
}

// View reads a pull request by its number or address.
func (PullRequests) View(ctx context.Context, project, ref string) (workspaces.PullRequest, error) {
	ref, err := checkRef(ref)
	if err != nil {
		return workspaces.PullRequest{}, err
	}
	out, err := run(ctx, project, "", "pr", "view", ref, "--json", fields)
	if err != nil {
		return workspaces.PullRequest{}, err
	}
	var pr pullRequest
	if err := json.Unmarshal(out, &pr); err != nil {
		return workspaces.PullRequest{}, fmt.Errorf("read pull request %s: %w", ref, err)
	}
	return pr.domain(), nil
}

// Open opens a pull request.
func (PullRequests) Open(ctx context.Context, project string, pr workspaces.PullRequest) error {
	args := []string{"pr", "create", "--head=" + pr.Branch, "--base=" + pr.Into, "--title=" + pr.Title, "--body-file=-"}
	if pr.Draft {
		args = append(args, "--draft")
	}
	_, err := run(ctx, project, pr.Body, args...)
	return err
}

// Ready takes a pull request out of draft.
func (PullRequests) Ready(ctx context.Context, project, ref string) error {
	ref, err := checkRef(ref)
	if err != nil {
		return err
	}
	_, err = run(ctx, project, "", "pr", "ready", ref)
	return err
}

// checkRef accepts a number, with or without #, or an address, and nothing that
// gh could read as a flag or as a branch.
func checkRef(ref string) (string, error) {
	ref = strings.TrimPrefix(strings.TrimSpace(ref), "#")
	if ref != "" && strings.Trim(ref, "0123456789") == "" || strings.HasPrefix(ref, "https://") && strings.Contains(ref, "/pull/") {
		return ref, nil
	}
	return "", fmt.Errorf("%q is not the number or the address of a pull request", ref)
}

// limited keeps the first bytes that it gets.
type limited struct {
	bytes.Buffer
	max int
}

func (l *limited) Write(p []byte) (int, error) {
	_, _ = l.Buffer.Write(p[:min(len(p), l.max-l.Len())])
	return len(p), nil
}

func run(ctx context.Context, project, stdin string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "gh", args...)
	cmd.Dir = project
	cmd.Env = append(os.Environ(), "GH_PROMPT_DISABLED=1", "NO_COLOR=1")
	cmd.Stdin = strings.NewReader(stdin)
	stdout, stderr := limited{max: maxOutput}, limited{max: maxStderr}
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("gh %s %s: %w", args[0], args[1], ctx.Err())
		}
		if errors.Is(err, exec.ErrNotFound) {
			return nil, errors.New("gh is not installed: GoWorkerAI uses it for pull requests")
		}
		return nil, fmt.Errorf("gh %s %s failed: %s", args[0], args[1], strings.ToValidUTF8(strings.Join(strings.Fields(stderr.String()), " "), ""))
	}
	return stdout.Bytes(), nil
}
