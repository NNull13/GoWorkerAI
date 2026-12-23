package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// stepReview is the verdict a step reported in its typed handoff.
type stepReview struct {
	Step     string          `json:"step"`
	Verdict  string          `json:"verdict"`
	Findings json.RawMessage `json:"findings,omitempty"`
}

// taskStatus is the status of one task with the reviews of its steps and the
// decisions of its risk gate.
type taskStatus struct {
	client.Task
	Reviews []stepReview   `json:"reviews,omitempty"`
	Gate    []gateDecision `json:"gate_decisions,omitempty"`
}

// gateDecision is an automatic or forced decision of the risk gate, read from
// its approval_auto or approval_forced event.
type gateDecision struct {
	Kind       string   `json:"kind"`
	ApprovalID string   `json:"approval_id,omitempty"`
	Policy     string   `json:"policy"`
	Outcome    string   `json:"outcome"`
	Facts      []string `json:"facts"`
	Reason     string   `json:"reason,omitempty"`
}

// stepEvidence returns the evidence of every completed step of a task, oldest
// first. Events that do not decode as step evidence are skipped.
func stepEvidence(ctx context.Context, c *client.Client, id string) ([]workflows.StepEvidence, error) {
	events, err := c.TaskEvents(ctx, id)
	if err != nil {
		return nil, err
	}
	return evidenceOf(events), nil
}

func evidenceOf(events []client.Event) []workflows.StepEvidence {
	var steps []workflows.StepEvidence
	for _, event := range events {
		var evidence workflows.StepEvidence
		if event.Kind == string(tasks.StepCompleted) && json.Unmarshal(event.Data, &evidence) == nil {
			steps = append(steps, evidence)
		}
	}
	return steps
}

func gateDecisions(events []client.Event) []gateDecision {
	var decisions []gateDecision
	for _, event := range events {
		var d gateDecision
		if (event.Kind == string(tasks.ApprovalAuto) || event.Kind == string(tasks.ApprovalForced)) && json.Unmarshal(event.Data, &d) == nil {
			d.Kind = event.Kind
			decisions = append(decisions, d)
		}
	}
	return decisions
}

// printGateDecisions writes each gate decision and its facts as text to w.
func printGateDecisions(w io.Writer, decisions []gateDecision) {
	for _, d := range decisions {
		var b strings.Builder
		verb := "automatic " + d.Outcome
		if d.Kind == string(tasks.ApprovalForced) {
			verb = "forced approval"
		}
		b.WriteString("gate")
		if d.ApprovalID != "" {
			b.WriteString(" " + cell(d.ApprovalID))
		}
		fmt.Fprintf(&b, ": %s (policy %s)\n", cell(verb), cell(d.Policy))
		for _, fact := range d.Facts {
			block(&b, "  ", fact)
		}
		if d.Reason != "" {
			block(&b, "  reason: ", d.Reason)
		}
		_, _ = io.WriteString(w, b.String())
	}
}

// stepReviews lists the steps whose typed handoff holds a verdict.
func stepReviews(steps []workflows.StepEvidence) []stepReview {
	var reviews []stepReview
	for _, evidence := range steps {
		var handoff struct {
			Verdict  string          `json:"verdict"`
			Findings json.RawMessage `json:"findings"`
		}
		if evidence.Handoff && json.Unmarshal([]byte(evidence.Output), &handoff) == nil && handoff.Verdict != "" {
			reviews = append(reviews, stepReview{Step: evidence.Step, Verdict: handoff.Verdict, Findings: handoff.Findings})
		}
	}
	return reviews
}

// printReviews writes each review as text to w, so stdout stays JSON.
func printReviews(w io.Writer, reviews []stepReview) {
	for _, review := range reviews {
		var b strings.Builder
		fmt.Fprintf(&b, "review %s: %s\n", cell(review.Step), cell(review.Verdict))
		var text string
		if json.Unmarshal(review.Findings, &text) != nil {
			text = string(review.Findings)
		}
		block(&b, "  ", text)
		_, _ = io.WriteString(w, b.String())
	}
}

// statusTask prints a task with the verdict and findings of its review steps.
func statusTask(ctx context.Context, c *client.Client, id string, printHints func(client.Task)) error {
	task, err := c.GetTask(ctx, id)
	if err != nil {
		return err
	}
	// Reviews are extra detail: without the events the task still prints.
	events, err := c.TaskEvents(ctx, id)
	if err != nil {
		fmt.Fprintf(os.Stderr, "reviews unavailable: %v\n", err)
	}
	printHints(task)
	reviews := stepReviews(evidenceOf(events))
	printReviews(os.Stderr, reviews)
	decisions := gateDecisions(events)
	printGateDecisions(os.Stderr, decisions)
	return printJSON(taskStatus{Task: task, Reviews: reviews, Gate: decisions})
}

// diffCommand prints the latest diff a step of a task stored.
func diffCommand(ctx context.Context, c *client.Client, stateDir string, args []string) error {
	if len(args) != 1 || args[0] == "" || strings.HasPrefix(args[0], "-") {
		return usage(Usage("diff"))
	}
	steps, err := stepEvidence(ctx, c, args[0])
	if err != nil {
		return err
	}
	diff, err := latestDiff(stateDir, args[0], steps)
	if err != nil {
		return err
	}
	_, err = os.Stdout.Write(diff)
	return err
}

// latestDiff reads the diff of the last step that stored one; agent and check
// steps both record the workspace diff, so the latest is the most current. A
// task without a readable diff is a missing resource (exit 3).
func latestDiff(stateDir, id string, steps []workflows.StepEvidence) ([]byte, error) {
	for _, step := range slices.Backward(steps) {
		if step.Report == "" {
			continue
		}
		if !ownDiffPath(id, step.Report) {
			return nil, fmt.Errorf("step %s has an unexpected diff path", step.Step)
		}
		diff, err := os.ReadFile(filepath.Join(stateDir, filepath.FromSlash(step.Report)))
		if err != nil {
			return nil, ExitError{Code: 3, Message: fmt.Sprintf("diff of task %s is not available: %v", id, err)}
		}
		return diff, nil
	}
	return nil, ExitError{Code: 3, Message: "task " + id + " has no stored diff"}
}

// ownDiffPath reports whether report is a clean relative .diff path under the
// task's artifact folder, which includes repair rounds in .fix-N folders.
func ownDiffPath(id, report string) bool {
	return path.Clean(report) == report && !strings.Contains(report, `\`) &&
		strings.HasPrefix(report, path.Join("artifacts", id)+"/") && strings.HasSuffix(report, ".diff")
}
