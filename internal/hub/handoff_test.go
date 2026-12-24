package hub

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

const handoffConfig = `{
	"apiVersion":"goworker/v1",
	"projects":{"repo":{"root":"/repo"}},
	"profiles":{
		"dev":{"adapter":"fake","access":"edit"},
		"reviewer":{"adapter":"fake","access":"read_only"}},
	"workflows":{"demo":{"projects":["repo"],"steps":[
		{"id":"implement","type":"agent","profile":"dev","prompt":"Implement.","output":{"fields":[
			{"name":"verdict","type":"string","required":true,"max_bytes":8,"enum":["ok","fail"]}]}},
		{"id":"review","type":"agent","profile":"reviewer","prompt":"Review.","from":["implement"]}
	]}}
}`

// handoffAgent answers the implement step with report and records every prompt.
type handoffAgent struct {
	report  string
	prompts chan string
}

func (a handoffAgent) Run(ctx context.Context, step agents.Step, sink func(agents.Event)) (agents.Result, error) {
	a.prompts <- step.Prompt
	message := "review done"
	if strings.Contains(step.Prompt, "Implement.") {
		message = a.report
	}
	return fake.New(fake.Config{Message: message}).Run(ctx, step, sink)
}

func runHandoff(t *testing.T, report string) (storage.Store, tasks.Task, chan string) {
	t.Helper()
	db := openTestStore(t)
	agent := handoffAgent{report: report, prompts: make(chan string, 4)}
	h := New(Deps{
		Store: db, Workspace: deliveryWorkspace{stubWorkspace{diff: []byte("diff")}}, StateDir: t.TempDir(), Specs: testAdapters(),
		NewAgent: func(name string, _ agents.Options) (agents.Agent, error) {
			if name != agents.Fake {
				return nil, fmt.Errorf("unexpected adapter %q", name)
			}
			return agent, nil
		},
	})
	startHub(t, h)
	if _, err := h.Publish(t.Context(), []byte(handoffConfig), "none", false); err != nil {
		t.Fatal(err)
	}
	task, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	return db, task, agent.prompts
}

func TestReviewStepReceivesTypedHandoff(t *testing.T) {
	db, task, prompts := runHandoff(t, "Done.\n```json\n{\"verdict\": \"ok\"}\n```")
	waitForStatus(t, db, task.ID, tasks.Succeeded)
	implement, review := <-prompts, <-prompts
	if !strings.Contains(implement, "End your final reply with a ```json block") {
		t.Errorf("implement prompt lacks the handoff instruction: %s", implement)
	}
	if !strings.Contains(review, `"handoff":{"verdict":"ok"}`) || strings.Contains(review, "Done.") {
		t.Errorf("review prompt = %s", review)
	}
}

func TestBadHandoffFailsTheTask(t *testing.T) {
	for _, tt := range []struct{ name, report, reason string }{
		{"invalid", "```json\n{\"verdict\":\"maybe\"}\n```", "handoff invalid: handoff.verdict: must be one of"},
		{"oversize", "```json\n{\"verdict\":\"ok\",\"pad\":\"" + strings.Repeat("x", 17000) + "\"}\n```", "handoff exceeds 16384 bytes"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db, task, prompts := runHandoff(t, tt.report)
			failed := waitForStatus(t, db, task.ID, tasks.Failed)
			<-prompts // the implement step
			if failed.Step != 0 || !strings.HasPrefix(failed.Reason, tt.reason) {
				t.Fatalf("task = %+v, want reason %q", failed, tt.reason)
			}
			select {
			case p := <-prompts:
				t.Fatalf("review step ran after a failed handoff: %s", p)
			default:
			}
		})
	}
}
