package hub

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func TestEmptyEditFailsBeforeApproval(t *testing.T) {
	c := startContinueHubEmptyDiff(t, continueConfig(0, ""), sequence(reply(doneReport, "s", 1)))
	task := c.submit(t, "repo")
	failed := waitForStatus(t, c.db, task.ID, tasks.Failed)
	if !strings.HasPrefix(failed.Reason, "no_changes: the agent made no changes") {
		t.Fatalf("reason = %q", failed.Reason)
	}
	c.wantReason(t, task.ID, "no_changes")
}

func TestAllowEmptyLetsAnEmptyEditReachApproval(t *testing.T) {
	config := strings.Replace(continueConfig(0, ""), `"prompt":"Implement.",`, `"prompt":"Implement.","allow_empty":true,`, 1)
	c := startContinueHubEmptyDiff(t, config, sequence(reply(doneReport, "s", 1)))
	task := c.submit(t, "repo")
	waitForStatus(t, c.db, task.ID, tasks.AwaitingApproval)
}

func TestIncompleteAfterMaxContinuationsRecordsTheReason(t *testing.T) {
	c := startContinueHub(t, continueConfig(1, ""), sequence(reply(incompleteReport, "s", 1), reply(incompleteReport, "s", 1)))
	task := c.submit(t, "repo")
	failed := waitForStatus(t, c.db, task.ID, tasks.Failed)
	if !strings.HasPrefix(failed.Reason, "incomplete:") {
		t.Fatalf("reason = %q", failed.Reason)
	}
	c.wantReason(t, task.ID, "incomplete")
}

func (c *continueHub) wantReason(t *testing.T, id, reason string) {
	t.Helper()
	events, err := c.db.Events(t.Context(), id, tasks.AgentError)
	if err != nil || len(events) != 1 {
		t.Fatalf("agent_error events = %d, %v, want 1", len(events), err)
	}
	var got struct {
		StepID string `json:"step_id"`
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(events[0].Data, &got); err != nil || got.Reason != reason || got.StepID != "implement" {
		t.Fatalf("payload = %s, %v; want reason %s on step implement", events[0].Data, err, reason)
	}
}

func TestIncompleteHandoffWithoutBudgetFails(t *testing.T) {
	partial := "Partial.\n```json\n{\"status\":\"incomplete\",\"summary\":\"half\"}\n```"
	c := startContinueHub(t, continueConfig(0, ""), sequence(reply(partial, "s", 1)))
	task := c.submit(t, "repo")
	failed := waitForStatus(t, c.db, task.ID, tasks.Failed)
	if !strings.HasPrefix(failed.Reason, "incomplete:") {
		t.Fatalf("reason = %q", failed.Reason)
	}
	c.wantReason(t, task.ID, "incomplete")
}

func TestEmptyEditFailsWithDirectDelivery(t *testing.T) {
	config := strings.Replace(continueConfig(0, ""), `,
		{"id":"review","type":"approval","of":["implement"]}`, "", 1)
	if config == continueConfig(0, "") {
		t.Fatal("approval step not removed")
	}
	c := startContinueHubEmptyDiff(t, config, sequence(reply(doneReport, "s", 1)))
	task := c.submit(t, "repo")
	failed := waitForStatus(t, c.db, task.ID, tasks.Failed)
	if !strings.HasPrefix(failed.Reason, "no_changes:") {
		t.Fatalf("reason = %q", failed.Reason)
	}
	c.wantReason(t, task.ID, "no_changes")
}

func TestNormalEditStillReachesApproval(t *testing.T) {
	c := startContinueHub(t, continueConfig(0, ""), sequence(reply(doneReport, "s", 1)))
	task := c.submit(t, "repo")
	waitForStatus(t, c.db, task.ID, tasks.AwaitingApproval)
	if got := c.eventCount(t, task.ID, tasks.AgentError); got != 0 {
		t.Errorf("agent_error events = %d, want 0", got)
	}
}

// statusOnly is the documented bare reply of an unfinished step.
const statusOnly = "Not done.\n```json\n{\"status\":\"incomplete\"}\n```"

func TestStatusOnlyIncompleteWithoutBudgetKeepsTheReason(t *testing.T) {
	// The schema also requires summary, which the bare reply does not carry.
	c := startContinueHub(t, continueConfig(0, ""), sequence(reply(statusOnly, "s", 1)))
	task := c.submit(t, "repo")
	failed := waitForStatus(t, c.db, task.ID, tasks.Failed)
	if !strings.HasPrefix(failed.Reason, "incomplete:") {
		t.Fatalf("reason = %q", failed.Reason)
	}
	c.wantReason(t, task.ID, "incomplete")
}

func TestReadOnlyStepKeepsItsOwnIncompleteStatus(t *testing.T) {
	config := strings.Replace(continueConfig(0, ""), `"access":"edit"`, `"access":"read_only"`, 1)
	if config == continueConfig(0, "") {
		t.Fatal("access not replaced")
	}
	for name, report := range map[string]string{
		"bare":      statusOnly,
		"with_data": "Findings.\n```json\n{\"status\":\"incomplete\",\"summary\":\"half\"}\n```",
	} {
		t.Run(name, func(t *testing.T) {
			c := startContinueHubEmptyDiff(t, config, sequence(reply(report, "s", 1)))
			task := c.submit(t, "repo")
			if name == "bare" {
				// Without the completion protocol the schema still decides validity.
				waitForStatus(t, c.db, task.ID, tasks.Failed)
				return
			}
			waitForStatus(t, c.db, task.ID, tasks.AwaitingApproval)
			if got := c.eventCount(t, task.ID, tasks.AgentError); got != 0 {
				t.Errorf("agent_error events = %d, want 0", got)
			}
		})
	}
}

// partialHandoff is a schema-valid unfinished handoff: status incomplete with
// the required summary.
const partialHandoff = "Partial.\n```json\n{\"status\":\"incomplete\",\"summary\":\"half\"}\n```"

func TestSchemaValidIncompleteHandoffUsesTheContinuationBudget(t *testing.T) {
	c := startContinueHub(t, continueConfig(2, ""), sequence(
		reply(partialHandoff, "s", 1), reply(partialHandoff, "s", 1), reply(partialHandoff, "s", 1)))
	task := c.submit(t, "repo")
	failed := waitForStatus(t, c.db, task.ID, tasks.Failed)
	if !strings.HasPrefix(failed.Reason, "incomplete:") {
		t.Fatalf("reason = %q", failed.Reason)
	}
	if got := len(c.agent.steps()); got != 3 {
		t.Errorf("invocations = %d, want 3", got)
	}
	if got := len(c.continued(t, task.ID)); got != 2 {
		t.Errorf("step_continued events = %d, want 2", got)
	}
	c.wantReason(t, task.ID, "incomplete")
	if approvals, err := c.db.Approvals(t.Context()); err != nil || len(approvals) != 0 {
		t.Errorf("approvals = %+v, %v", approvals, err)
	}
}

func TestSchemaValidIncompleteHandoffCanFinishAfterContinuing(t *testing.T) {
	c := startContinueHub(t, continueConfig(2, ""), sequence(reply(partialHandoff, "s", 1), reply(doneReport, "s", 1)))
	task := c.submit(t, "repo")
	waitForStatus(t, c.db, task.ID, tasks.AwaitingApproval)
	if got := len(c.continued(t, task.ID)); got != 1 {
		t.Errorf("step_continued events = %d, want 1", got)
	}
}

func TestStatusOnlyShortcutKeepsHandoffLimitsAndStrictParsing(t *testing.T) {
	padded := "```json\n{\"status\":\"incomplete\"" + strings.Repeat(" ", workflows.DefaultHandoffBytes) + "}\n```"
	duplicate := "```json\n{\"status\":\"incomplete\",\"status\":\"incomplete\"}\n```"
	for _, budget := range []int{0, 2} {
		for name, tc := range map[string]struct{ report, reason string }{
			"oversized": {padded, "handoff exceeds"},
			"duplicate": {duplicate, "handoff invalid"},
		} {
			t.Run(fmt.Sprintf("%s/budget %d", name, budget), func(t *testing.T) {
				c := startContinueHub(t, continueConfig(budget, ""), sequence(reply(tc.report, "s", 1)))
				task := c.submit(t, "repo")
				failed := waitForStatus(t, c.db, task.ID, tasks.Failed)
				if !strings.HasPrefix(failed.Reason, tc.reason) {
					t.Fatalf("reason = %q, want prefix %q", failed.Reason, tc.reason)
				}
				if got := len(c.continued(t, task.ID)); got != 0 {
					t.Errorf("step_continued events = %d, want 0", got)
				}
			})
		}
	}
}
