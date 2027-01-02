package app

import (
	"context"
	"encoding/json"
	"errors"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

// workView is what a task did: its change, and the words of whoever did it.
type workView struct {
	Files           []diffFile `json:"files"`
	DiffUnavailable bool       `json:"diff_unavailable,omitempty"`
	Summary         string     `json:"summary,omitempty"`
}

type approvalDetail struct {
	workView
	Approval approval      `json:"approval"`
	Checks   []checkResult `json:"checks"`
}

// Check status values are stable codes. The window translates them.
const (
	checkPassed = "passed"
	checkFailed = "failed"
)

// checkResult carries no display text: the window localizes Status and the
// Truncated and Unavailable flags.
type checkResult struct {
	Step        string `json:"step,omitempty"`
	Status      string `json:"status,omitempty"`
	Output      string `json:"output,omitempty"`
	Truncated   bool   `json:"truncated,omitempty"`
	Unavailable bool   `json:"unavailable,omitempty"`
}

type diffFile struct {
	Path  string `json:"path"`
	Patch string `json:"patch"`
}

type stepEvidence struct {
	Step   string `json:"step"`
	Output string `json:"output"`
}

func (b *ClientBackend) Approval(ctx context.Context, id string) (approvalDetail, error) {
	value, err := b.api.GetApproval(ctx, id)
	if err != nil {
		return approvalDetail{}, b.mapError(err)
	}
	task, err := b.api.GetTask(ctx, value.TaskID)
	if err != nil {
		return approvalDetail{}, b.mapError(err)
	}
	events, err := b.api.TaskEvents(ctx, task.ID)
	if err != nil {
		return approvalDetail{}, b.mapError(err)
	}
	cfg, err := b.config(ctx)
	if err != nil {
		return approvalDetail{}, err
	}
	var subject struct {
		Snapshot string         `json:"snapshot"`
		Evidence []stepEvidence `json:"evidence"`
	}
	if err := json.Unmarshal(value.Subject, &subject); err != nil {
		return approvalDetail{}, errors.New("could not read the approval subject")
	}
	out := approvalDetail{Approval: viewApproval(value)}
	if subject.Snapshot != "" {
		// The gate snapshot names the change under review, not a later one.
		diff, err := b.api.TaskDiff(ctx, task.ID, subject.Snapshot)
		missing := errors.Is(err, &client.APIError{Code: "NOT_FOUND"})
		out.DiffUnavailable = err != nil && (!missing || storedChange(events.Events))
		out.Files = parseDiff(string(diff.Patch))
	}
	reviewed := make([]string, len(subject.Evidence))
	for i, evidence := range subject.Evidence {
		reviewed[i] = evidence.Step
	}
	out.Checks = passedChecks(events.Events, cfg.Workflows[task.Workflow], value.Step)
	out.Summary = workSummary(events.Events, value.ID, reviewed)
	return out, nil
}

// storedChange reports whether a step or a repair of the task stored a change.
// An approval before the first of them, as in a task that only has actions,
// names a snapshot that the daemon never stored.
func storedChange(events []client.Event) bool {
	return slices.ContainsFunc(events, func(event client.Event) bool {
		var data struct {
			Report string `json:"report"`
		}
		return (event.Kind == "step_completed" || event.Kind == "fix_attempt_completed") &&
			json.Unmarshal(event.Data, &data) == nil && data.Report != ""
	})
}

// TaskWork returns the last change that a task stored and what its first agent
// said about it. A task that changed nothing, or whose change was pruned, has
// no files.
func (b *ClientBackend) TaskWork(ctx context.Context, id string) (workView, error) {
	events, err := b.api.TaskEvents(ctx, id)
	if err != nil {
		return workView{}, b.mapError(err)
	}
	diff, err := b.api.TaskDiff(ctx, id, "")
	missing := errors.Is(err, &client.APIError{Code: "NOT_FOUND"})
	if err != nil && !missing {
		return workView{}, b.mapError(err)
	}
	return workView{
		Files: parseDiff(string(diff.Patch)), DiffUnavailable: missing, Summary: workSummary(events.Events, "", nil),
	}, nil
}

// passedChecks lists the checks that passed before the approval step. A check
// step records check_passed when it succeeds, after any repairs, and an agent
// step with check: true runs its check without a step of its own in the
// workflow, so that event is the source; a separate check step's completion
// also counts. Each check is listed once.
func passedChecks(events []client.Event, workflow workflowForm, approvalStep int) []checkResult {
	var checks []checkResult
	seen := map[string]bool{}
	add := func(id, output string) {
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		checks = append(checks, checkResult{Step: id, Status: checkPassed, Output: output})
	}
	for _, event := range events {
		if event.Step >= approvalStep || event.Step < 0 {
			continue
		}
		var data stepEvidence
		switch {
		case event.Kind == "check_passed" && json.Unmarshal(event.Data, &data) == nil:
			add(data.Step, "")
		case event.Kind == "step_completed" && event.Step < len(workflow.Steps) && workflow.Steps[event.Step].Kind == "check" &&
			json.Unmarshal(event.Data, &data) == nil && data.Step == workflow.Steps[event.Step].ID:
			add(data.Step, data.Output)
		}
	}
	return checks
}

// workSummary returns the last message, before the approval, of the first of
// steps that wrote one: whoever did the work. The window already shows the
// verdict and the findings of a later reviewer. Without an approval it reads
// every event, and without steps it takes them in the order they wrote.
func workSummary(events []client.Event, approvalID string, steps []string) string {
	last := make(map[string]string)
	var wrote []string
	for _, event := range events {
		var data struct {
			ApprovalID string `json:"approval_id"`
			StepID     string `json:"step_id"`
			Text       string `json:"text"`
		}
		if json.Unmarshal(event.Data, &data) != nil {
			continue
		}
		if approvalID != "" && event.Kind == "awaiting_approval" && data.ApprovalID == approvalID {
			break
		}
		if event.Kind == "agent_message" && data.Text != "" {
			if last[data.StepID] == "" {
				wrote = append(wrote, data.StepID)
			}
			last[data.StepID] = data.Text
		}
	}
	if steps == nil {
		steps = wrote
	}
	for _, step := range steps {
		if text := last[step]; text != "" {
			return text
		}
	}
	return ""
}

func (b *ClientBackend) TaskCheck(ctx context.Context, id string) (checkResult, error) {
	task, err := b.api.GetTask(ctx, id)
	if err != nil {
		return checkResult{}, b.mapError(err)
	}
	if task.Status != client.TaskFailed {
		return checkResult{}, nil
	}
	// A failing process never commits step evidence or reaches its approval.
	// Only read the log named by the failure record of this task.
	step, log, ok := failedStep(task.Reason)
	if !ok {
		return checkResult{}, nil
	}
	text, err := b.api.TaskLog(ctx, task.ID, log)
	return checkResult{Step: step, Status: checkFailed, Output: logOutput(text.Text), Truncated: text.Truncated, Unavailable: err != nil}, nil
}

// checkLogTail is how much of the end of a failed step's log the window shows.
const checkLogTail = 16 << 10

// logOutput drops the header that a log starts with, up to its first "---" line:
// the command line and the workspace do not say why a step failed.
func logOutput(text string) string {
	if strings.HasPrefix(text, "adapter: ") {
		if _, output, ok := strings.Cut(text, "\n---\n"); ok {
			return output
		}
	}
	return text
}

// failedStep reads the step and its log from the reason of a failed task.
func failedStep(reason string) (step string, log client.TaskLogOptions, ok bool) {
	// A check that exhausted its fix attempts is prefixed with "check_failed: "
	// and carries the last check output after the log path.
	reason, _, _ = strings.Cut(strings.TrimPrefix(reason, "check_failed: "), "\n")
	rest, ok := strings.CutPrefix(reason, "step ")
	if !ok {
		return "", client.TaskLogOptions{}, false
	}
	step, rest, ok = strings.Cut(rest, " failed with exit status ")
	if !ok {
		return "", client.TaskLogOptions{}, false
	}
	code, logPath, ok := strings.Cut(rest, "; see ")
	if _, err := strconv.Atoi(code); !ok || err != nil {
		return "", client.TaskLogOptions{}, false
	}
	log, ok = logOptions(logPath)
	return step, log, ok
}

// logOptions turns the path of a log, artifacts/TASK/[.fix-N/]STEP[.ROUND].log,
// into the request that reads it.
func logOptions(logPath string) (client.TaskLogOptions, bool) {
	dir, file := path.Split(logPath)
	name, ok := strings.CutSuffix(file, ".log")
	if !ok || name == "" {
		return client.TaskLogOptions{}, false
	}
	opts := client.TaskLogOptions{Step: name, Round: 1, Repair: new(int), Tail: checkLogTail}
	if i := strings.LastIndexByte(name, '.'); i > 0 {
		if round, err := strconv.Atoi(name[i+1:]); err == nil && round >= 2 {
			opts.Step, opts.Round = name[:i], round
		}
	}
	if number, repaired := strings.CutPrefix(path.Base(dir), ".fix-"); repaired {
		repair, err := strconv.Atoi(number)
		if err != nil {
			return client.TaskLogOptions{}, false
		}
		opts.Repair = &repair
	}
	return opts, true
}

func parseDiff(patch string) []diffFile {
	var files []diffFile
	var file diffFile
	var start, offset int
	inHeaders := false
	for line := range strings.SplitAfterSeq(patch, "\n") {
		header := strings.TrimSuffix(line, "\n")
		if paths, ok := strings.CutPrefix(header, "diff --git "); ok {
			if file.Path != "" {
				file.Patch = patch[start:offset]
				files = append(files, file)
			}
			start = offset
			// Prefer the unified headers or rename metadata when present. The
			// fallback handles binary and mode-only changes with no such headers.
			file = diffFile{Path: gitHeaderPath(paths)}
			inHeaders = true
		} else if inHeaders {
			switch {
			case strings.HasPrefix(header, "+++ ") && header != "+++ /dev/null":
				file.Path = strings.TrimPrefix(decodeGitPath(strings.TrimPrefix(header, "+++ ")), "b/")
			case strings.HasPrefix(header, "--- ") && header != "--- /dev/null":
				file.Path = strings.TrimPrefix(decodeGitPath(strings.TrimPrefix(header, "--- ")), "a/")
			case strings.HasPrefix(header, "rename to "):
				file.Path = decodeGitPath(strings.TrimPrefix(header, "rename to "))
			case strings.HasPrefix(header, "copy to "):
				file.Path = decodeGitPath(strings.TrimPrefix(header, "copy to "))
			case strings.HasPrefix(header, "@@"), header == "GIT binary patch":
				inHeaders = false
			}
		}
		offset += len(line)
	}
	if file.Path != "" {
		file.Patch = patch[start:]
		files = append(files, file)
	}
	return files
}

func gitHeaderPath(paths string) string {
	if strings.HasPrefix(paths, `"`) {
		if from, err := strconv.QuotedPrefix(paths); err == nil {
			return strings.TrimPrefix(decodeGitPath(strings.TrimPrefix(paths[len(from):], " ")), "b/")
		}
	}
	if from, ok := strings.CutPrefix(paths, "a/"); ok {
		// Git leaves whitespace unquoted in ordinary names. Match equal paths
		// first so a directory component beginning with "b/" is kept intact.
		mid := (len(from) - len(" b/")) / 2
		if mid >= 0 && len(from) >= mid+3 && from[mid:mid+3] == " b/" && from[:mid] == from[mid+3:] {
			return from[:mid]
		}
		if _, to, ok := strings.Cut(from, " b/"); ok {
			return to
		}
		if _, to, ok := strings.Cut(from, ` "b/`); ok {
			return strings.TrimPrefix(decodeGitPath(`"b/`+to), "b/")
		}
	}
	return paths
}

func decodeGitPath(raw string) string {
	raw = strings.TrimSuffix(raw, "\t")
	if decoded, err := strconv.Unquote(raw); err == nil {
		return decoded
	}
	return raw
}
