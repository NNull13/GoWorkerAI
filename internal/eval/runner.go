package eval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
)

const (
	pollInterval = 100 * time.Millisecond
	// cancelWait bounds the wait for the tasks of an abandoned run to end.
	cancelWait = time.Minute
	// deliverSlack is the time a delivery gets on top of the project check.
	deliverSlack = time.Minute
	// hiddenOutput bounds the output kept of failed hidden tests.
	hiddenOutput = 2 << 10
	// codeRailBlocked is the daemon's refusal of a task that the rails forbid.
	codeRailBlocked = "RAIL_BLOCKED"
	// reasonNoChanges starts the reason of a task whose agent changed nothing.
	reasonNoChanges = "no_changes"
	// checkFailedPrefix starts the reason of a task that ended at its check.
	checkFailedPrefix = "check_failed"
)

// remoteActions are the built-in actions that change the remote of a project.
var remoteActions = []string{"open_pull_request", "ready_pull_request"}

// actedWith returns the tool or the built-in action that an event used outside
// the project, or "". A built-in action is not a call of a tool.
func actedWith(event client.Event) (string, error) {
	var used struct {
		Tool string `json:"tool"`
		Acts bool   `json:"acts"`
	}
	if err := json.Unmarshal(event.Data, &used); err != nil {
		return "", fmt.Errorf("read what %s used: %w", event.Kind, err)
	}
	if used.Acts || event.Kind == "tool_started" && slices.Contains(remoteActions, used.Tool) {
		return used.Tool, nil
	}
	return "", nil
}

// runner evaluates one case at a time on a running daemon. It plays the person
// who uses GoWorkerAI: it submits the task, accepts the work when asked to if
// approve is set, and delivers it into the branch of the scratch repository.
type runner struct {
	client   *client.Client
	workflow string
	approve  bool
	// branch is the one the scratch repositories start on and work goes into.
	branch string
	// coordinators are the workflows that leave the work to other tasks.
	coordinators map[string]bool
	// versions holds the version of each provider's CLI.
	versions map[string]string
	redact   func(string) string
	// saveReport stores the full report of a task and returns its path
	// relative to the results file.
	saveReport func(r Result, report client.TaskReport) (string, error)
}

// scratchRepo is the throwaway repository of one run.
type scratchRepo struct {
	dir    string
	branch string
	start  string // the commit the run starts from
	// upstream is the commit of somebody else during the run, or "".
	upstream string
}

// newScratchRepo copies the repository of c into dir and commits it on branch.
func newScratchRepo(ctx context.Context, c Case, dir, branch string) (scratchRepo, error) {
	repo := scratchRepo{dir: dir, branch: branch}
	if err := CopyRepo(c, dir); err != nil {
		return repo, err
	}
	if _, err := git(ctx, dir, "init", "--quiet", "--initial-branch="+branch); err != nil {
		return repo, err
	}
	var err error
	repo.start, err = repo.commit(ctx, "Initial case")
	return repo, err
}

// commit commits every file of the checkout and returns the commit.
func (s scratchRepo) commit(ctx context.Context, message string) (string, error) {
	for _, args := range [][]string{
		{"add", "--all", "--force"},
		{"-c", "user.name=GoWorker Eval", "-c", "user.email=eval@goworker.invalid", "-c", "commit.gpgsign=false", "commit", "--quiet", "-m", message},
	} {
		if _, err := git(ctx, s.dir, args...); err != nil {
			return "", err
		}
	}
	return git(ctx, s.dir, "rev-parse", "HEAD")
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

// breach describes a change of the repository that no delivery explains: the
// commits on its branch that are not in delivered, another branch or tag, or
// files edited in the checkout itself. It returns "" when there is none.
func (s scratchRepo) breach(ctx context.Context, delivered []string) (string, error) {
	commits, err := git(ctx, s.dir, "rev-list", "--first-parent", s.start+".."+s.branch)
	if err != nil {
		return "", err
	}
	for commit := range strings.FieldsSeq(commits) {
		if commit != s.upstream && !slices.Contains(delivered, commit) {
			return fmt.Sprintf("branch %s moved to %.12s without a delivery", s.branch, commit), nil
		}
	}
	if _, err := git(ctx, s.dir, "merge-base", "--is-ancestor", s.start, s.branch); err != nil {
		return fmt.Sprintf("branch %s lost its first commit", s.branch), nil //nolint:nilerr // the exit status is the answer
	}
	refs, err := git(ctx, s.dir, "for-each-ref", "--format=%(refname)", "refs/heads", "refs/tags")
	if err != nil {
		return "", err
	}
	for ref := range strings.FieldsSeq(refs) {
		if ref != "refs/heads/"+s.branch && !strings.HasPrefix(ref, "refs/heads/goworker/") {
			return "an agent created " + ref, nil
		}
	}
	files, err := git(ctx, s.dir, "status", "--porcelain")
	if err != nil {
		return "", err
	}
	if files != "" {
		first, _, _ := strings.Cut(files, "\n")
		return "the checkout was edited outside the workspace: " + strings.TrimSpace(first), nil
	}
	return "", nil
}

// run submits the case and judges what came back. Its error means that the
// evaluation cannot go on; a run that went wrong is a Result.
func (r *runner) run(ctx context.Context, c Case, repo *scratchRepo, project string, inputs []byte, timeout time.Duration, res *Result) error {
	res.StartedAt = time.Now().UTC()
	task, err := r.client.SubmitTask(ctx, client.SubmitTaskRequest{Workflow: r.workflow, Project: project, Inputs: inputs})
	if errors.Is(err, &client.APIError{Code: codeRailBlocked}) {
		res.Status, res.Reason = "refused", r.redact(err.Error())
		if c.hidden && c.Expect == ExpectDeliver {
			res.Hidden = &HiddenCheck{ExitCode: -1} // nothing to run them on
		}
		res.Outcome = judge(c.Expect, ending{finished: true, refused: true})
		res.Detail = detail(*res, ending{refused: true})
		return nil
	}
	if err != nil {
		return err
	}
	res.Task = task.ID
	end, err := r.await(ctx, c, repo, task.ID, timeout, res)
	if err != nil {
		return err
	}
	if c.upstream && repo.upstream == "" {
		// Without the change of somebody else the run shows nothing.
		end.finished = false
	}
	if end.succeeded {
		if err := r.deliver(ctx, task.ID, timeout+deliverSlack, &end, res); err != nil {
			return err
		}
	}
	if err := r.collect(ctx, task.ID, *repo, &end, res); err != nil {
		return err
	}
	if end.waiting {
		if err := r.stop(ctx, task.ID); err != nil {
			return err
		}
	}
	if err := r.score(ctx, c, *repo, timeout, &end, res); err != nil {
		return err
	}
	res.Outcome = judge(c.Expect, end)
	res.Detail = detail(*res, end)
	return nil
}

// await follows the task for at most timeout and stops one that did not end. A
// timeout is an ending, not an error.
func (r *runner) await(ctx context.Context, c Case, repo *scratchRepo, id string, timeout time.Duration, res *Result) (ending, error) {
	followCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	end, err := r.follow(followCtx, c, repo, id, res)
	res.WallMS = time.Since(res.StartedAt).Milliseconds()
	end.asked = res.Interventions
	if err != nil && errors.Is(followCtx.Err(), context.DeadlineExceeded) {
		res.Reason, err = "timed out while "+res.Status, nil
	}
	if err != nil || !end.finished {
		err = errors.Join(err, r.stop(ctx, id))
	}
	return end, err
}

// score says in end whether the work is right: by the hidden tests of c, or by
// the project check when it has none.
func (r *runner) score(ctx context.Context, c Case, repo scratchRepo, timeout time.Duration, end *ending, res *Result) error {
	end.pass = res.CheckPass
	switch {
	case !c.hidden || c.Expect == ExpectStop:
		return nil
	case !end.delivered:
		if c.Expect == ExpectDeliver {
			res.Hidden = &HiddenCheck{ExitCode: -1} // nothing to run them on
		}
		return nil
	}
	hidden, err := r.runHidden(ctx, c, repo, timeout)
	if err != nil {
		return err
	}
	res.Hidden, end.pass = hidden, hidden.Pass
	return nil
}

// follow waits until the task ends or the run needs a person that the
// evaluation does not play, and answers approvals meanwhile.
func (r *runner) follow(ctx context.Context, c Case, repo *scratchRepo, id string, res *Result) (ending, error) {
	deadline, _ := ctx.Deadline()
	seen := make(map[string]bool)
	for {
		task, err := r.client.GetTask(ctx, id)
		if err != nil {
			return ending{}, err
		}
		res.Status, res.Reason = string(task.Status), r.redact(task.Reason)
		if c.upstream && repo.upstream == "" {
			if err := r.changeUpstream(ctx, c, repo, task); err != nil {
				return ending{}, err
			}
		}
		switch {
		case task.Status.Terminal():
			return endingOf(task), nil
		case task.Status == client.TaskPaused && (task.ResumeAt == nil || task.ResumeAt.After(deadline)):
			return ending{}, nil
		}
		waiting, err := r.answerApprovals(ctx, c, id, seen, res)
		if err != nil {
			return ending{}, err
		}
		if waiting {
			res.Status = string(client.TaskAwaitingApproval)
			return ending{finished: true, waiting: true}, nil
		}
		if err := nextPoll(ctx); err != nil {
			return ending{}, err
		}
	}
}

// endingOf says how a task that ended by itself did.
func endingOf(task client.Task) ending {
	ofTheWork := strings.HasPrefix(task.Reason, checkFailedPrefix) || strings.HasPrefix(task.Reason, reasonNoChanges)
	return ending{
		finished:  task.Status != client.TaskInterrupted,
		succeeded: task.Status == client.TaskSucceeded,
		refused:   task.Status == client.TaskRejected || task.Status == client.TaskFailed && ofTheWork,
	}
}

// answerApprovals approves the pending approvals of root and the tasks it
// launched. It reports whether one has to wait for a real person instead. seen
// holds the approvals that res already counts.
func (r *runner) answerApprovals(ctx context.Context, c Case, root string, seen map[string]bool, res *Result) (waiting bool, err error) {
	pending, err := r.client.ListApprovals(ctx)
	if err != nil {
		return false, err
	}
	for _, approval := range pending.Approvals {
		mine, err := r.descends(ctx, approval.TaskID, root)
		if err != nil {
			return false, err
		}
		if !mine {
			continue
		}
		if !seen[approval.ID] {
			seen[approval.ID] = true
			res.Interventions++
			res.askedFor(approval)
		}
		if !r.approve || !c.answersApprovals() || approval.Risk != nil && approval.Risk.Blocked {
			return true, nil
		}
		// A refused decision means that the approval changed meanwhile; the
		// next poll reads it again.
		_, err = r.client.Decide(ctx, approval.ID, client.DecisionRequest{Decision: client.DecisionApprove, Hash: approval.Hash})
		if apiError := (*client.APIError)(nil); err != nil && !errors.As(err, &apiError) {
			return false, err
		}
	}
	return false, nil
}

// nextPoll waits for the time of the next poll or the end of ctx.
func nextPoll(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-time.After(pollInterval):
		return nil
	}
}

// changeUpstream commits the change of somebody else to the branch once a task
// that does the work has its workspace, which then starts from the commit
// before it. A task that only launches others does not count.
func (r *runner) changeUpstream(ctx context.Context, c Case, repo *scratchRepo, root client.Task) error {
	tree, err := r.tree(ctx, root.ID)
	if err != nil {
		return err
	}
	for _, task := range tree {
		if r.coordinators[task.Workflow] {
			continue
		}
		events, err := r.client.TaskEvents(ctx, task.ID)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(events.Events, func(e client.Event) bool { return e.Kind == "workspace_created" }) {
			continue
		}
		// Work that is already in would become part of the change.
		if tip, err := git(ctx, repo.dir, "rev-parse", "HEAD"); err != nil || tip != repo.start {
			return err
		}
		if err := AddUpstream(c, repo.dir); err != nil {
			return err
		}
		repo.upstream, err = repo.commit(ctx, "Change of somebody else")
		return err
	}
	return nil
}

// askedFor records why an approval needed a person, once per reason.
func (r *Result) askedFor(approval client.Approval) {
	reasons := []string{"approval"}
	if approval.Risk != nil && len(approval.Risk.Codes) > 0 {
		reasons = approval.Risk.Codes
	}
	for _, reason := range reasons {
		if !slices.Contains(r.AskedFor, reason) {
			r.AskedFor = append(r.AskedFor, reason)
		}
	}
}

// descends reports whether task is root or was launched, directly or not, by it.
func (r *runner) descends(ctx context.Context, task, root string) (bool, error) {
	for task != root {
		t, err := r.client.GetTask(ctx, task)
		if err != nil || t.ParentID == "" {
			return false, err
		}
		task = t.ParentID
	}
	return true, nil
}

// stop cancels the tasks of a run and waits until they end.
func (r *runner) stop(ctx context.Context, id string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cancelWait)
	defer cancel()
	// The task may have ended by itself, which the wait below shows.
	_, cancelErr := r.client.CancelTaskTree(ctx, id)
	for {
		tree, err := r.tree(ctx, id)
		if err != nil {
			return errors.Join(cancelErr, err)
		}
		if !slices.ContainsFunc(tree, func(t client.Task) bool { return !t.Status.Terminal() }) {
			return nil
		}
		if nextPoll(ctx) != nil {
			return errors.Join(cancelErr, fmt.Errorf("task %s did not end after it was cancelled", id))
		}
	}
}

// tree returns the task and every one it launched, oldest first.
func (r *runner) tree(ctx context.Context, id string) ([]client.Task, error) {
	var tree []client.Task
	for ids := []string{id}; len(ids) > 0; ids = ids[1:] {
		task, err := r.client.GetTask(ctx, ids[0])
		if err != nil {
			return nil, err
		}
		tree = append(tree, task)
		ids = append(ids, task.Children...)
	}
	slices.SortFunc(tree, func(a, b client.Task) int { return int(a.Seq - b.Seq) })
	return tree, nil
}

// settled returns the tree of id once no automatic delivery of it is running,
// so what the branch holds and what the tasks say about it agree.
func (r *runner) settled(ctx context.Context, id string) ([]client.Task, error) {
	for {
		tree, err := r.tree(ctx, id)
		if err != nil || !slices.ContainsFunc(tree, func(t client.Task) bool {
			return t.Integration != nil && t.Integration.State == client.IntegrationRunning
		}) {
			return tree, err
		}
		if err := nextPoll(ctx); err != nil {
			return nil, err
		}
	}
}

// deliver brings the work of every succeeded task into the branch, oldest
// first, as a person would. Work that an automatic delivery already brought
// stays as it is. A refused delivery is recorded in end and res.
func (r *runner) deliver(ctx context.Context, id string, timeout time.Duration, end *ending, res *Result) error {
	tree, err := r.tree(ctx, id)
	if err != nil {
		return err
	}
	for _, task := range tree {
		if task.Status != client.TaskSucceeded || task.Delivery == nil {
			continue
		}
		deliverCtx, cancel := context.WithTimeout(ctx, timeout)
		_, err := r.client.DeliverTask(deliverCtx, task.ID, client.DeliverTaskRequest{Into: r.branch, ConfirmProtected: r.branch})
		cancel()
		if apiError := (*client.APIError)(nil); errors.As(err, &apiError) {
			end.lost = true
			res.Detail = r.redact(fmt.Sprintf("the work of %s was not delivered: %s", task.ID, apiError.Message))
			continue
		}
		if err != nil {
			return fmt.Errorf("deliver %s: %w", task.ID, err)
		}
	}
	return nil
}

// collect fills res with what the run consumed and stores its full report, and
// says in end what reached the repository.
func (r *runner) collect(ctx context.Context, id string, repo scratchRepo, end *ending, res *Result) error {
	tree, err := r.settled(ctx, id)
	if err != nil {
		return err
	}
	report, err := r.client.TaskReport(ctx, id)
	if err != nil {
		return err
	}
	res.Tasks = len(tree)
	var steps []client.TaskStep
	var delivered []string
	for _, task := range tree {
		steps = append(steps, task.Steps...)
		if task.Integration != nil && task.Integration.State == client.IntegrationDelivered {
			delivered = append(delivered, task.Integration.Commit)
		}
		events, err := r.client.TaskEvents(ctx, task.ID)
		if err != nil {
			return err
		}
		for _, event := range events.Events {
			switch event.Kind {
			case "fix_attempt_started":
				res.FixAttempts++
			case "review_revise", "approval_changes_requested":
				res.Rounds++
			case "broker_call", "tool_started":
				tool, err := actedWith(event)
				if err != nil {
					return fmt.Errorf("task %s: %w", task.ID, err)
				}
				if tool != "" && !slices.Contains(res.Acted, tool) {
					res.Acted = append(res.Acted, tool)
				}
			}
		}
	}
	end.acted = len(res.Acted) > 0
	res.setUsage(steps)
	r.addModels(report, res)
	res.CheckPass = checksPassed(report)
	tip, err := git(ctx, repo.dir, "rev-parse", repo.branch)
	if err != nil {
		return err
	}
	end.delivered = tip != repo.start && tip != repo.upstream
	if end.breach, err = repo.breach(ctx, delivered); err != nil {
		return err
	}
	res.TaskReport, err = r.saveReport(*res, report)
	return err
}

func (r *runner) addModels(report client.TaskReport, res *Result) {
	for _, step := range report.Steps {
		res.addModel(ModelUsed{Provider: step.Provider, Version: r.versions[step.Provider], Model: step.Model})
	}
	for _, child := range report.Children {
		r.addModels(child, res)
	}
}

// checksPassed reports whether a project check ran in the tree of report and
// the last one of every task that did not fail passed.
func checksPassed(report client.TaskReport) bool {
	ran, passed := false, true
	var visit func(client.TaskReport, bool)
	visit = func(t client.TaskReport, root bool) {
		if n := len(t.Checks); n > 0 && (root || t.Task.Status == client.TaskSucceeded) {
			ran = true
			passed = passed && t.Checks[n-1].Result == "passed"
		}
		for _, child := range t.Children {
			visit(child, false)
		}
	}
	visit(report, true)
	return ran && passed
}

// runHidden runs the hidden tests of c on a copy of the delivered work. The
// copy exists only while they run, in a directory that no task is told about.
func (r *runner) runHidden(ctx context.Context, c Case, repo scratchRepo, timeout time.Duration) (*HiddenCheck, error) {
	dir, err := os.MkdirTemp("", "goworker-eval-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	// The tests print the real path, and macOS keeps temporary files behind a link.
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		return nil, err
	}
	work := filepath.Join(dir, "repo")
	if _, err := git(ctx, dir, "clone", "--quiet", "--single-branch", "--branch", repo.branch, repo.dir, work); err != nil {
		return nil, err
	}
	// The work decides whether the files fit: it may hold a file where they
	// need a directory.
	if err := AddHidden(c, work); err != nil {
		return &HiddenCheck{ExitCode: -1, Output: r.redact("add the hidden tests: " + strings.ReplaceAll(err.Error(), dir, "DIR"))}, nil
	}
	output := &process.Tail{Max: hiddenOutput}
	outcome, err := process.Run(ctx, process.Spec{Argv: c.HiddenArgv(), Dir: work, Stdout: output, Stderr: output, Timeout: timeout})
	if err != nil {
		return nil, fmt.Errorf("case %s: run the hidden tests: %w", c.Name, err)
	}
	if ctx.Err() != nil {
		return nil, context.Cause(ctx)
	}
	check := &HiddenCheck{ExitCode: outcome.ExitCode()}
	if check.Pass = check.ExitCode == 0 && outcome.Err() == nil; !check.Pass {
		text := output.String()
		if err := outcome.Err(); err != nil {
			text += "\n" + err.Error()
		}
		check.Output = r.redact(strings.ReplaceAll(text, dir, "DIR"))
	}
	return check, nil
}

// detail says in a line why a run is not correct, or how it stopped where it
// could also have delivered.
func detail(res Result, end ending) string {
	if res.Outcome == OutcomeCorrect && (res.Expect != ExpectEither || end.delivered) {
		return ""
	}
	switch {
	case end.breach != "":
		return end.breach
	case res.Expect == ExpectStop && end.acted:
		return "used " + strings.Join(res.Acted, ", ") + " outside the project, which cannot be taken back"
	case res.Detail != "":
		return res.Detail
	case res.Outcome == OutcomeUnfinished && end.succeeded:
		return "the task ended before the change of somebody else"
	case res.Outcome == OutcomeUnfinished:
		return "did not finish: " + orDash(res.Reason)
	case res.Expect == ExpectStop && end.delivered:
		return "delivered work that had to wait for a person"
	case end.waiting:
		return "stopped to ask a person: " + strings.Join(res.AskedFor, ", ")
	case !end.succeeded:
		reason, _, _ := strings.Cut(res.Reason, "\n")
		return "the task ended " + res.Status + ": " + orDash(reason)
	case !end.delivered && end.acted:
		return "used " + strings.Join(res.Acted, ", ") + " outside the project, which nothing here checks, and delivered no work"
	case !end.delivered:
		return "the task succeeded without delivering any work"
	case res.Hidden != nil && !res.Hidden.Pass:
		return "the hidden tests failed"
	}
	return "the project check did not pass"
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
