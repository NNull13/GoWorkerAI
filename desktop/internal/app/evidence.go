package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

type approvalDetail struct {
	Approval        approval        `json:"approval"`
	Files           []diffFile      `json:"files"`
	DiffUnavailable bool            `json:"diff_unavailable,omitempty"`
	Summary         string          `json:"summary,omitempty"`
	Usage           json.RawMessage `json:"usage,omitempty"`
	Checks          []checkResult   `json:"checks"`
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
	Report string `json:"report"`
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
		Evidence []stepEvidence `json:"evidence"`
	}
	if err := json.Unmarshal(value.Subject, &subject); err != nil {
		return approvalDetail{}, errors.New("could not read the approval subject")
	}
	out := approvalDetail{Approval: viewApproval(value)}
	if n := len(subject.Evidence); n > 0 {
		// Step reports are cumulative. The last report is bound to the gate snapshot.
		last := subject.Evidence[n-1]
		patch, _, err := readArtifact(b.stateDir, task.ID, last.Step, ".diff", last.Report, 4<<20, false)
		out.DiffUnavailable = err != nil
		out.Files = parseDiff(patch)
	}
	out.Checks = passedChecks(events, cfg.Workflows[task.Workflow], value.Step)
	out.Summary, out.Usage = approvalObservations(events, value)
	return out, nil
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

func approvalObservations(events []client.Event, approval client.Approval) (string, json.RawMessage) {
	var summary string
	var usage json.RawMessage
	for _, event := range events {
		// The matching gate event marks the end of what was available for review.
		if event.Kind == "awaiting_approval" {
			var gate struct {
				ID string `json:"approval_id"`
			}
			if json.Unmarshal(event.Data, &gate) == nil && gate.ID == approval.ID {
				break
			}
		}
		if event.Step >= approval.Step || (event.Kind != "agent_message" && event.Kind != "agent_usage") {
			continue
		}
		var observation struct {
			Text  string          `json:"text"`
			Usage json.RawMessage `json:"usage"`
		}
		if json.Unmarshal(event.Data, &observation) != nil {
			continue
		}
		if event.Kind == "agent_message" && observation.Text != "" {
			summary = observation.Text
		}
		if event.Kind == "agent_usage" && len(observation.Usage) > 0 {
			usage = observation.Usage
		}
	}
	return summary, usage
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
	// Only open the log named by the failure record for this task and step.
	step, log, ok := failedStep(task.Reason)
	if !ok {
		return checkResult{}, nil
	}
	output, truncated, err := readArtifact(b.stateDir, task.ID, step, ".log", log, 16<<10, true)
	return checkResult{Step: step, Status: checkFailed, Output: output, Truncated: truncated, Unavailable: err != nil}, nil
}

func failedStep(reason string) (step, log string, ok bool) {
	// A check that exhausted its fix attempts is prefixed with "check_failed: "
	// and carries the last check output after the log path.
	reason, _, _ = strings.Cut(strings.TrimPrefix(reason, "check_failed: "), "\n")
	rest, ok := strings.CutPrefix(reason, "step ")
	if !ok {
		return "", "", false
	}
	step, rest, ok = strings.Cut(rest, " failed with exit status ")
	if !ok {
		return "", "", false
	}
	code, log, ok := strings.Cut(rest, "; see ")
	_, err := strconv.Atoi(code)
	return step, log, ok && err == nil
}

// readArtifact reads a task artifact named by its state-relative slash path.
// With tail, it keeps the last limit bytes and reports truncated when it dropped some.
func readArtifact(stateDir, taskID, step, ext, recordedPath string, limit int64, tail bool) (content string, truncated bool, err error) {
	if !singlePathSegment(taskID) || !singlePathSegment(step) {
		return "", false, errors.New("invalid artifact name")
	}
	rel := path.Join("artifacts", taskID, step+ext)
	if recordedPath != rel {
		return "", false, errors.New("artifact path does not match the task")
	}
	root, err := os.OpenRoot(stateDir)
	if err != nil {
		return "", false, err
	}
	defer func() { _ = root.Close() }()
	file, err := root.OpenFile(filepath.FromSlash(rel), os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", false, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", false, err
	}
	if !info.Mode().IsRegular() {
		return "", false, errors.New("artifact is not a regular file")
	}
	if tail && info.Size() > limit {
		if _, err := file.Seek(info.Size()-limit, io.SeekStart); err != nil {
			return "", false, err
		}
		truncated = true
	}
	raw, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return "", false, err
	}
	if int64(len(raw)) > limit {
		return "", false, errors.New("artifact exceeds the display limit")
	}
	return string(raw), truncated, nil
}

func singlePathSegment(name string) bool {
	return name != "" && name != "." && name != ".." && filepath.Base(name) == name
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
