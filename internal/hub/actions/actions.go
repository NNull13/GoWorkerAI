// Package actions carries out the built-in actions of a workflow: merging the
// work of a task, opening a pull request with it, and taking one out of draft.
// Each one looks first at what is there, so trying again never does it twice.
package actions

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/delivery"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/evidence"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
)

// ErrBranchInDoubt says that the task may have made a branch of the remote without
// a record of it, so a person has to decide.
var ErrBranchInDoubt = errors.New("this task may have made the branch, and nothing confirms it")

var errNoPullRequests = errors.New("this installation cannot open pull requests")

// Actions carries out the built-in actions.
type Actions struct {
	Deliverer    *delivery.Deliverer
	Workspaces   workspaces.Workspace
	PullRequests workspaces.PullRequests
}

// Job is an action of a running task.
type Job struct {
	Task tasks.Task
	Tree evidence.Worktree
	// Name is one of the workflows.Action names.
	Name string
	// Changed says that the task has changed files.
	Changed bool
	// Retry says that an earlier try of the step began, so it may have acted.
	Retry bool
	// Pushed are the branches that the task made in the remote, and RecordPush
	// stores another one.
	Pushed     []string
	RecordPush func(context.Context, tasks.BranchPush) error
}

// Plan is what an action would do now.
type Plan struct {
	// Data has every value, with those that nobody gave.
	Data json.RawMessage
	// Fixed says that Data cannot be corrected, because it names the target.
	Fixed  bool
	Target *tasks.ActionTarget
	// Problem is why the action cannot run with Data, which a person can correct.
	Problem error
	// Result is set when nothing is left to do: what the action gives back, or an
	// empty object when it has nothing to act on, which Empty says in words.
	Result json.RawMessage
	Empty  string
}

type mergeData struct {
	Into   string `json:"into"`
	Method string `json:"method"`
}

type openData struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	Into  string `json:"into"`
	// Branch is the name that the work gets in the remote. Without it, it is the
	// one of the task branch.
	Branch string `json:"branch,omitempty"`
	Draft  bool   `json:"draft"`
}

type readyData struct {
	PullRequest string `json:"pull_request"`
}

type mergeResult struct {
	Into   string `json:"into"`
	Commit string `json:"commit"`
}

type pullRequestResult struct {
	URL    string `json:"url"`
	Number int    `json:"number"`
	Branch string `json:"branch,omitempty"`
	Commit string `json:"commit"`
}

// Plan fills in the data of an action and looks at what it would change.
func (a *Actions) Plan(ctx context.Context, job Job, input json.RawMessage) (Plan, error) {
	switch job.Name {
	case workflows.ActionMerge:
		return a.planMerge(ctx, job, input)
	case workflows.ActionOpenPullRequest:
		return a.planOpen(ctx, job, input)
	case workflows.ActionReadyPullRequest:
		return a.planReady(ctx, job, input)
	}
	return Plan{}, fmt.Errorf("there is no built-in action %q", job.Name)
}

// Do carries out a planned action and returns what it gives back. Data may have
// the corrections of a person, and confirmed repeats a protected branch. Actor is
// who allowed it.
func (a *Actions) Do(ctx context.Context, job Job, data json.RawMessage, confirmed, actor string) (json.RawMessage, error) {
	switch job.Name {
	case workflows.ActionMerge:
		return a.merge(ctx, job, data, confirmed, actor)
	case workflows.ActionOpenPullRequest:
		return a.open(ctx, job, data)
	case workflows.ActionReadyPullRequest:
		return a.ready(ctx, job, data)
	}
	return nil, fmt.Errorf("there is no built-in action %q", job.Name)
}

func plan(data any, target *tasks.ActionTarget) (Plan, error) {
	raw, err := json.Marshal(data)
	return Plan{Data: raw, Target: target}, err
}

func read(raw json.RawMessage, into any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		return fmt.Errorf("read the data of the action: %w", err)
	}
	return nil
}

func (a *Actions) planMerge(ctx context.Context, job Job, input json.RawMessage) (Plan, error) {
	var data mergeData
	if err := read(input, &data); err != nil {
		return Plan{}, err
	}
	last, err := a.Deliverer.LastDelivery(ctx, job.Task.ID)
	if err != nil {
		return Plan{}, err
	}
	if last != nil && last.State == client.IntegrationDelivered {
		if data.Into != "" && data.Into != last.Into {
			return Plan{}, fmt.Errorf("the work of the task is already in %s", last.Into)
		}
		out, err := plan(mergeData{last.Into, last.Method}, nil)
		if err == nil {
			out.Result, err = json.Marshal(mergeResult{last.Into, last.Commit})
		}
		return out, err
	}
	where, err := a.Deliverer.PlanMerge(ctx, job.Task, data.Into, data.Method)
	if err != nil {
		return Plan{}, err
	}
	target := &tasks.ActionTarget{Branch: where.Into, Untested: where.Untested}
	if where.Protected {
		target.Protected = where.Into
	}
	out, err := plan(mergeData{where.Into, where.Method}, target)
	out.Fixed = true
	return unchanged(out, job), err
}

// unchanged ends the plan of an action that takes the work of a task without any.
func unchanged(p Plan, job Job) Plan {
	if !job.Changed {
		p.Result, p.Empty = json.RawMessage("{}"), "the task changed no files"
	}
	return p
}

func (a *Actions) merge(ctx context.Context, job Job, raw json.RawMessage, confirmed, actor string) (json.RawMessage, error) {
	var data mergeData
	if err := read(raw, &data); err != nil {
		return nil, err
	}
	work, err := a.Deliverer.Publish(job.Task, job.Tree.Project, job.Tree.Path)
	if err != nil {
		return nil, err
	}
	done, err := a.Deliverer.MergeWork(ctx, job.Task, work, client.DeliverTaskRequest{Into: data.Into, Method: data.Method, ConfirmProtected: confirmed}, actor)
	if err != nil {
		return nil, err
	}
	return json.Marshal(mergeResult{done.Into, done.Commit})
}

// readOpen reads the data of a pull request and fills in the title and the branch
// that it goes into.
func (a *Actions) readOpen(ctx context.Context, job Job, raw json.RawMessage) (openData, error) {
	var data openData
	if err := read(raw, &data); err != nil {
		return openData{}, err
	}
	if strings.TrimSpace(data.Title) == "" {
		data.Title = delivery.Subject(job.Task)
	}
	if data.Into == "" {
		var err error
		if data.Into, err = a.Deliverer.Target(ctx, job.Task); err != nil {
			return openData{}, err
		}
		if data.Into == "" {
			return openData{}, errors.New("name the branch that the pull request goes into: the task did not start from one")
		}
	}
	return data, nil
}

func (a *Actions) planOpen(ctx context.Context, job Job, input json.RawMessage) (Plan, error) {
	data, err := a.readOpen(ctx, job, input)
	if err != nil {
		return Plan{}, err
	}
	// The branch is the one that the work gets in the remote when the action runs.
	unnamed := delivery.BranchPrefix + "/" + job.Task.ID
	out, err := plan(data, &tasks.ActionTarget{Branch: cmp.Or(data.Branch, unnamed), DefaultBranch: unnamed, After: after(data.Draft)})
	if data.Branch != "" {
		out.Problem = a.checkBranch(ctx, job, data)
	}
	return unchanged(out, job), err
}

// checkBranch refuses a name that the work cannot have in the remote.
func (a *Actions) checkBranch(ctx context.Context, job Job, data openData) error {
	git, ok := a.Workspaces.(workspaces.Pusher)
	if !ok {
		return errNoPullRequests
	}
	if err := git.CheckBranchName(ctx, job.Tree.Project, data.Branch); err != nil {
		return err
	}
	// Some remotes ignore case in the names of their branches.
	if strings.EqualFold(data.Branch, data.Into) {
		return fmt.Errorf("branch %s is the one that the pull request goes into: choose another name", data.Branch)
	}
	protected, err := a.Deliverer.IsProtected(ctx, job.Task, data.Branch)
	if err == nil && protected {
		err = fmt.Errorf("branch %s is protected by rails.git.protected_branches: choose another name", data.Branch)
	}
	return err
}

func after(draft bool) string {
	if draft {
		return "draft"
	}
	return "ready"
}

func (a *Actions) open(ctx context.Context, job Job, raw json.RawMessage) (json.RawMessage, error) {
	data, err := a.readOpen(ctx, job, raw)
	if err != nil {
		return nil, err
	}
	git, ok := a.Workspaces.(workspaces.Pusher)
	if !ok || a.PullRequests == nil {
		return nil, errNoPullRequests
	}
	if data.Branch != "" {
		if err := a.checkBranch(ctx, job, data); err != nil {
			return nil, err
		}
	}
	project := job.Tree.Project
	work, err := a.Deliverer.Publish(job.Task, project, job.Tree.Path)
	if err != nil {
		return nil, err
	}
	branch := cmp.Or(data.Branch, work.Branch)
	if err := pushWork(ctx, git, job, tasks.BranchPush{Branch: branch, Commit: work.Commit}, data.Branch != ""); err != nil {
		return nil, err
	}
	pr, err := a.PullRequests.Find(ctx, project, branch)
	if err != nil {
		return nil, err
	}
	if pr == nil {
		openErr := a.PullRequests.Open(ctx, project, workspaces.PullRequest{Title: data.Title, Body: data.Body, Branch: branch, Into: data.Into, Draft: data.Draft})
		// The answer can get lost after the pull request was opened.
		if pr, err = a.PullRequests.Find(ctx, project, branch); pr == nil {
			return nil, errors.Join(openErr, err, missing(openErr, err))
		}
	}
	return json.Marshal(pullRequestResult{URL: pr.URL, Number: pr.Number, Branch: branch, Commit: work.Commit})
}

// pushWork puts the work of the task in a branch of the remote. One that the
// data of the action names has to be new, or one that a push of this task made.
func pushWork(ctx context.Context, git workspaces.Pusher, job Job, push tasks.BranchPush, named bool) error {
	send := git.Push
	if named {
		send = git.PushNew
	}
	created, err := send(ctx, job.Tree.Project, push.Branch, push.Commit)
	if created {
		if err := job.RecordPush(ctx, push); err != nil {
			return fmt.Errorf("%w: %w", ErrBranchInDoubt, err)
		}
		return nil
	}
	if !named || slices.Contains(job.Pushed, push.Branch) {
		return err
	}
	if err == nil {
		err = errors.New("the remote already has it")
	}
	err = fmt.Errorf("branch %s could not be made, choose another name: %w", push.Branch, err)
	if job.Retry {
		return fmt.Errorf("%w: %w", ErrBranchInDoubt, err)
	}
	return err
}

func missing(openErr, findErr error) error {
	if openErr == nil && findErr == nil {
		return errors.New("the pull request was opened, and the remote does not show it yet")
	}
	return nil
}

func (a *Actions) planReady(ctx context.Context, job Job, input json.RawMessage) (Plan, error) {
	var data readyData
	if err := read(input, &data); err != nil {
		return Plan{}, err
	}
	pr, err := a.view(ctx, job, data)
	if err != nil {
		return Plan{}, err
	}
	out, err := plan(data, &tasks.ActionTarget{URL: pr.URL, Title: pr.Title, Branch: pr.Branch, Commit: pr.Commit, Before: "draft", After: "ready", Checks: pr.Checks})
	out.Fixed = true
	if err == nil && !pr.Draft {
		out.Result, err = readyResult(pr)
	}
	return out, err
}

func (a *Actions) view(ctx context.Context, job Job, data readyData) (workspaces.PullRequest, error) {
	if a.PullRequests == nil {
		return workspaces.PullRequest{}, errors.New("this installation cannot read pull requests")
	}
	pr, err := a.PullRequests.View(ctx, job.Tree.Project, data.PullRequest)
	if err == nil && pr.State != workspaces.PullRequestOpen {
		err = errors.New("pull request #" + strconv.Itoa(pr.Number) + " is " + pr.State)
	}
	return pr, err
}

func readyResult(pr workspaces.PullRequest) (json.RawMessage, error) {
	return json.Marshal(pullRequestResult{URL: pr.URL, Number: pr.Number, Commit: pr.Commit})
}

func (a *Actions) ready(ctx context.Context, job Job, raw json.RawMessage) (json.RawMessage, error) {
	var data readyData
	if err := read(raw, &data); err != nil {
		return nil, err
	}
	readyErr := a.PullRequests.Ready(ctx, job.Tree.Project, data.PullRequest)
	pr, err := a.view(ctx, job, data)
	if err != nil {
		return nil, errors.Join(readyErr, err)
	}
	if pr.Draft {
		if readyErr == nil {
			readyErr = errors.New("the pull request is still a draft")
		}
		return nil, readyErr
	}
	return readyResult(pr)
}
