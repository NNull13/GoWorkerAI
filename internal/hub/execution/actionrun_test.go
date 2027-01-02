package execution_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/actions"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/fault"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
	gitws "github.com/NNull13/GoWorkerAI/v2/internal/workspaces/git"
)

// actionHub runs workflows with actions on a project that has a remote, where
// pulls are the pull requests and sent what the tool tell received.
type actionHub struct {
	*hub.Hub
	db           *sqlite.Store
	git          *gitws.Workspace
	root, remote string
	dir          string
	// stop ends the hub, as the daemon does when it stops.
	stop func()

	mu    sync.Mutex
	pulls []workspaces.PullRequest
	// openErr fails the next pull request, and lost fails it after it was opened.
	openErr error
	lost    bool
	// opened, if set, hears of the next pull request, which then never answers.
	opened chan struct{}
	sent   []string
	// send answers for the tool, and nil says that it went well.
	send func(context.Context) error
	// written is what the agent leaves in the file work, and runs counts its runs.
	written string
	runs    int
}

func (h *actionHub) Run(ctx context.Context, _ string, _ workflows.Tool, _ string, input json.RawMessage) ([]byte, bool, error) {
	h.mu.Lock()
	send := h.send
	h.mu.Unlock()
	if send != nil {
		if err := send(ctx); err != nil {
			return nil, false, err
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sent = append(h.sent, string(input))
	return []byte(`{"id":"m1"}`), false, nil
}

func (*actionHub) Close(string) {}

func (h *actionHub) sending(send func(context.Context) error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.send = send
}

func (h *actionHub) got() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.sent...)
}

func (h *actionHub) Find(_ context.Context, _, branch string) (*workspaces.PullRequest, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, pr := range h.pulls {
		if pr.Branch == branch {
			return &pr, nil
		}
	}
	return nil, nil
}

func (h *actionHub) View(_ context.Context, _, ref string) (workspaces.PullRequest, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, pr := range h.pulls {
		if pr.URL == ref || strconv.Itoa(pr.Number) == ref {
			return pr, nil
		}
	}
	return workspaces.PullRequest{}, errors.New("no pull request " + ref)
}

func (h *actionHub) Open(ctx context.Context, _ string, pr workspaces.PullRequest) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if opened := h.opened; opened != nil {
		h.opened = nil
		close(opened)
		<-ctx.Done()
		return ctx.Err()
	}
	if err := h.openErr; err != nil {
		h.openErr = nil
		return err
	}
	pr.Number, pr.State = len(h.pulls)+1, workspaces.PullRequestOpen
	pr.URL = fmt.Sprintf("https://git.test/o/r/pull/%d", pr.Number)
	h.pulls = append(h.pulls, pr)
	if h.lost {
		return errors.New("the connection broke")
	}
	return nil
}

func (h *actionHub) Ready(_ context.Context, _, ref string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i, pr := range h.pulls {
		if pr.URL == ref || strconv.Itoa(pr.Number) == ref {
			h.pulls[i].Draft = false
		}
	}
	return nil
}

// newActionHub starts a hub whose workflow demo has the steps, after an agent
// with the ID write that changes a file.
func newActionHub(t *testing.T, steps string) *actionHub {
	t.Helper()
	h := &actionHub{root: t.TempDir(), remote: t.TempDir(), dir: t.TempDir(), written: "work", git: gitws.New()}
	hubtest.FailureGit(t, h.remote, "init", "-q", "--bare")
	hubtest.FailureGit(t, h.root, "init", "-q", "-b", "develop")
	hubtest.FailureGit(t, h.root, "commit", "-q", "--allow-empty", "-m", "base")
	hubtest.FailureGit(t, h.root, "branch", "main")
	hubtest.FailureGit(t, h.root, "switch", "-q", "--detach")
	hubtest.FailureGit(t, h.root, "remote", "add", "origin", h.remote)
	h.open(t)
	hubtest.PublishConfig(t, h.Hub, h.config(steps))
	return h
}

// config is the configuration whose workflow demo has the steps.
func (h *actionHub) config(steps string) string {
	return fmt.Sprintf(`{"apiVersion":"goworker/v1","projects":{"repo":{"root":%q,"base_branch":"develop"}},
		"rails":{"git":{"push":"allow"}},
		"profiles":{"dev":{"adapter":"fake","access":"edit"}},
		"tools":[{"name":"tell","kind":"code","language":"go","source":%q,"description":"Tells the channel","outside":true,"timeout":"1s",
			"examples":[{"input":{"to":"a"},"output":{"id":{"is":"any"}}}]}],
		"workflows":{"demo":{"projects":["repo"],"inputs":{"pull":{"type":"string","required":false,"max_bytes":100}},"steps":[
			{"id":"write","type":"agent","profile":"dev","allow_empty":true,"output":{"fields":[{"name":"note","type":"string","required":true,"max_bytes":100},{"name":"total","type":"integer","required":true}]}},
			%s]}}}`, h.root, sendCode, steps)
}

// open starts the hub over its state.
func (h *actionHub) open(t *testing.T) {
	t.Helper()
	db, err := sqlite.Open(filepath.Join(h.dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	h.db = db
	h.Hub = hub.New(hub.Deps{Store: h.db, Workspace: h.git, PullRequests: h, StateDir: h.dir, Specs: hubtest.Adapters(),
		BrokerFactory: func(c workflows.Catalog, a tools.Auditor, _ tasks.Task) *tools.Broker {
			return tools.New(c, map[string]tools.Runner{"code": h}, a)
		},
		NewAgent: func(string, agents.Options) (agents.Agent, error) {
			return hubtest.AgentFunc(func(_ context.Context, step agents.Step, _ func(agents.Event)) (agents.Result, error) {
				h.mu.Lock()
				defer h.mu.Unlock()
				h.runs++
				if h.written != "" {
					if err := os.WriteFile(filepath.Join(step.Workspace, "work"), []byte(h.written), 0o600); err != nil {
						return agents.Result{}, err
					}
				}
				const answer = `{"note":"Hello, Ana.","total":150}`
				return agents.Result{Message: answer, Output: answer}, nil
			}), nil
		},
	})
	hubtest.Quicken(h.Hub)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.Hub.Run(ctx) }()
	h.stop = sync.OnceFunc(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("run hub: %v", err)
		}
		_ = db.Close()
	})
	t.Cleanup(h.stop)
	<-h.Hub.Ready()
}

func (h *actionHub) submit(t *testing.T, inputs string) string {
	t.Helper()
	task, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo", Inputs: json.RawMessage(inputs)})
	if err != nil {
		t.Fatal(err)
	}
	return task.ID
}

// asked waits for the approval after prior and returns it with its action.
func (h *actionHub) asked(t *testing.T, prior string) (tasks.Approval, tasks.Action) {
	t.Helper()
	approval := hubtest.NextApproval(t, h.db, prior)
	var subject tasks.Subject[workflows.StepEvidence]
	if err := json.Unmarshal(approval.Subject, &subject); err != nil || subject.Action == nil {
		t.Fatalf("approval without an action: %s: %v", approval.Subject, err)
	}
	return approval, *subject.Action
}

func (h *actionHub) answer(t *testing.T, approval tasks.Approval, answer tasks.ActionAnswer) {
	t.Helper()
	if _, err := h.AnswerAction(t.Context(), approval.ID, approval.Hash, "", answer); err != nil {
		t.Fatal(err)
	}
}

func (h *actionHub) ended(t *testing.T, id string) tasks.Task {
	t.Helper()
	return hubtest.WaitForStatus(t, h.db, id, tasks.Succeeded)
}

const (
	tellStep = `{"id":"notice","type":"action","action":"tell","with":{"to":{"from":"write.note"}}%s}`
	openStep = `{"id":"pr","type":"action","action":"open_pull_request","with":{"title":{"from":"write.note"}}%s}`
)

// The approval holds exactly what is sent, and a correction replaces it.
func TestActionSendsWhatWasApproved(t *testing.T) {
	for _, tt := range []struct {
		name, data, want string
	}{
		{"as proposed", "", `{"to":"Hello, Ana."}`},
		{"corrected", `{"to":"Hello, Eva."}`, `{"to":"Hello, Eva."}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newActionHub(t, fmt.Sprintf(tellStep, ""))
			id := h.submit(t, `{}`)
			approval, action := h.asked(t, "")
			if string(action.Data) != `{"to":"Hello, Ana."}` || action.Name != "tell" || action.Why != tasks.AskPolicy || action.About != "Tells the channel" {
				t.Fatalf("action = %+v, data %s", action, action.Data)
			}
			if got := h.got(); len(got) != 0 {
				t.Fatalf("sent %q before the approval", got)
			}
			h.answer(t, approval, tasks.ActionAnswer{Data: json.RawMessage(tt.data)})
			if task := h.ended(t, id); task.Reason != "" {
				t.Errorf("reason = %q", task.Reason)
			}
			if got := h.got(); len(got) != 1 || got[0] != tt.want {
				t.Errorf("sent %q, want %s", got, tt.want)
			}
			actionReport := reportedAction(t, h, id)
			if actionReport.StepID != "notice" || actionReport.Name != "tell" || actionReport.Result != "done" || len(actionReport.Attempts) != 1 {
				t.Fatalf("action report = %+v", actionReport)
			}
			attempt := actionReport.Attempts[0]
			if attempt.Data != tt.want || attempt.Corrected != (tt.data != "") || attempt.DecidedBy == nil || attempt.DecidedBy.Kind != tasks.ActorOperator {
				t.Errorf("attempt = %+v", attempt)
			}
		})
	}
}

func TestActionRetriesWithCorrectedData(t *testing.T) {
	t.Parallel()
	h := newActionHub(t, fmt.Sprintf(tellStep, ""))
	h.sending(func(context.Context) error { return errors.New("the channel is closed") })
	id := h.submit(t, `{}`)
	approval, _ := h.asked(t, "")
	const first = `{"to":"Hello, Eva."}`
	const second = `{"to":"Hello, Bea."}`
	for _, attempt := range []struct{ correction, want string }{
		{first, first},
		{"", first},
		{second, second},
		{"", second},
	} {
		h.answer(t, approval, tasks.ActionAnswer{Data: json.RawMessage(attempt.correction)})
		retry, action := h.asked(t, approval.ID)
		if action.Why != tasks.AskFailed || string(action.Data) != attempt.want {
			t.Fatalf("retry shows %s with %q, want %s with %q", action.Data, action.Why, attempt.want, tasks.AskFailed)
		}
		approval = retry
	}
	h.sending(func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() })
	h.answer(t, approval, tasks.ActionAnswer{})
	retry, action := h.asked(t, approval.ID)
	if action.Why != tasks.AskUncertain || string(action.Data) != second {
		t.Fatalf("uncertain retry shows %s with %q", action.Data, action.Why)
	}
	h.sending(nil)
	h.answer(t, retry, tasks.ActionAnswer{})
	h.ended(t, id)
	if got := h.got(); len(got) != 1 || got[0] != second {
		t.Errorf("sent %q, want %s", got, second)
	}
}

func TestActionRefusesWhatItCannotUse(t *testing.T) {
	t.Parallel()
	h := newActionHub(t, fmt.Sprintf(tellStep, ""))
	id := h.submit(t, `{}`)
	approval, _ := h.asked(t, "")
	for _, answer := range []tasks.ActionAnswer{
		{Data: json.RawMessage(`{"to":""}`)}, {Data: json.RawMessage(`{"to":3}`)}, {Data: json.RawMessage(`{"to":"a","more":"b"}`)},
		{Data: json.RawMessage(`[]`)}, {Answer: tasks.AnswerDone}, {Answer: "later"},
	} {
		if _, err := h.AnswerAction(t.Context(), approval.ID, approval.Hash, "", answer); err == nil {
			t.Errorf("answer %+v with data %s was accepted", answer, answer.Data)
		}
	}
	h.answer(t, approval, tasks.ActionAnswer{Answer: tasks.AnswerSkip})
	h.ended(t, id)
	if got := h.got(); len(got) != 0 {
		t.Errorf("sent %q after it was left out", got)
	}
	if actionReport := reportedAction(t, h, id); actionReport.Result != "skipped" || len(actionReport.Attempts) != 0 ||
		actionReport.DecidedBy == nil || actionReport.DecidedBy.Kind != tasks.ActorOperator {
		t.Errorf("skipped action report = %+v", actionReport)
	}
}

func reportedAction(t *testing.T, h *actionHub, id string) client.ReportAction {
	t.Helper()
	report, err := h.Report(t.Context(), id)
	if err != nil || len(report.Actions) != 1 {
		t.Fatalf("report actions = %+v, err = %v", report.Actions, err)
	}
	for _, handoff := range report.Handoffs {
		if handoff.StepID == report.Actions[0].StepID {
			t.Errorf("action also appeared as a handoff: %+v", handoff)
		}
	}
	return report.Actions[0]
}

func TestActionReportRedactsDataAndFailure(t *testing.T) {
	t.Parallel()
	h := newActionHub(t, fmt.Sprintf(tellStep, `,"on_failure":"continue"`))
	h.sending(func(context.Context) error { return errors.New("remote refused Bearer sensitive-value") })
	id := h.submit(t, `{}`)
	approval, _ := h.asked(t, "")
	h.answer(t, approval, tasks.ActionAnswer{Data: json.RawMessage(`{"to":"Bearer sensitive-value"}`)})
	h.ended(t, id)
	action := reportedAction(t, h, id)
	const reason = "tool execution failed: remote refused Bearer [redacted]"
	if action.Result != "failed" || action.Reason != reason || len(action.Attempts) != 1 {
		t.Fatalf("failed action = %+v", action)
	}
	attempt := action.Attempts[0]
	if attempt.Result != "failed" || attempt.Reason != reason || attempt.Data != `{"to":"Bearer [redacted]"}` || !attempt.Corrected {
		t.Errorf("failed attempt = %+v", attempt)
	}
}

func TestActionReportFitsEscapedDataInAuditEvent(t *testing.T) {
	t.Parallel()
	h := newActionHub(t, fmt.Sprintf(tellStep, ""))
	id := h.submit(t, `{}`)
	approval, _ := h.asked(t, "")
	data := json.RawMessage(`{"to":"` + strings.Repeat(`\\`, client.MaxReportExcerptBytes) + `"}`)
	h.answer(t, approval, tasks.ActionAnswer{Data: data})
	h.ended(t, id)
	if got := h.got(); len(got) != 1 || got[0] != string(data) {
		t.Fatal("action did not receive the full approved data")
	}
	action := reportedAction(t, h, id)
	if len(action.Attempts) != 1 || !action.Attempts[0].DataTruncated || !strings.HasPrefix(action.Attempts[0].Data, `{"to":"`) {
		t.Fatalf("action report lacks a shortened input preview: %+v", action)
	}
}

// The handoff of a failure can take almost the whole event.
func TestActionGoesOnAfterALongFailure(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"action", "tool"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			step := fmt.Sprintf(tellStep, `,"on_failure":"continue","approval":"never"`)
			if kind == "tool" {
				step = `{"id":"notice","type":"tool","tool":"tell","with":{"to":{"from":"write.note"}},"on_failure":"continue"}`
			}
			h := newActionHub(t, step+`,{"id":"close","type":"agent","profile":"dev"}`)
			h.sending(func(context.Context) error { return errors.New(strings.Repeat("x", workflows.MaxStoredAnswer-100)) })
			id := h.submit(t, `{}`)
			h.ended(t, id)
			if h.runs != 2 {
				t.Errorf("the agents ran %d times, want 2", h.runs)
			}
			action := reportedAction(t, h, id)
			if action.Result != "failed" || !strings.Contains(action.Reason, "xxx") || len(action.Reason) > client.MaxReportExcerptBytes ||
				len(action.Attempts) != 1 || action.Attempts[0].Reason != action.Reason {
				t.Errorf("action = %+v", action)
			}
		})
	}
}

func TestActionAsksByRule(t *testing.T) {
	for _, tt := range []struct {
		name, limit string
		asks        bool
	}{{"above", "100", true}, {"below", "200", false}} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newActionHub(t, fmt.Sprintf(tellStep, `,"approval":"by_rule","ask_when":{"rules":[{"field":"write.total","is":"greater_than","value":"`+tt.limit+`"}]}`))
			id := h.submit(t, `{}`)
			if tt.asks {
				approval, action := h.asked(t, "")
				if action.Why != tasks.AskRule || action.Detail != "write.total is 150 (greater than 100)" {
					t.Errorf("why = %s, %q", action.Why, action.Detail)
				}
				h.answer(t, approval, tasks.ActionAnswer{})
			}
			h.ended(t, id)
			if got := h.got(); len(got) != 1 {
				t.Errorf("sent %q", got)
			}
		})
	}
}

// A pull request and a notice with its address: when the notice fails, only the
// notice is tried again.
func TestActionsGoOnFromTheOneThatFailed(t *testing.T) {
	t.Parallel()
	h := newActionHub(t, fmt.Sprintf(openStep, "")+`,{"id":"notice","type":"action","action":"tell","with":{"to":{"from":"pr.url"}},"approval":"never"}`)
	h.sending(func(context.Context) error { return errors.New("the channel is closed for Bearer secret-value") })
	id := h.submit(t, `{}`)
	approval, action := h.asked(t, "")
	if want := `{"title":"Hello, Ana.","body":"","into":"develop","draft":false}`; string(action.Data) != want || action.Fixed {
		t.Errorf("data = %s, want %s", action.Data, want)
	}
	if len(action.Next) != 1 || action.Next[0].From["to"] != "pr.url" || action.Next[0].Asks != workflows.AskNever {
		t.Errorf("next = %+v", action.Next)
	}
	h.answer(t, approval, tasks.ActionAnswer{Data: json.RawMessage(`{"title":"Say hello","body":"","into":"develop","draft":true}`)})

	approval, action = h.asked(t, approval.ID)
	if action.Step != "notice" || action.Why != tasks.AskFailed || action.Detail != "tool execution failed: the channel is closed for Bearer [redacted]" {
		t.Fatalf("action = %+v", action)
	}
	if len(action.Done) != 1 || !strings.Contains(string(action.Done[0].Result), "pull/1") {
		t.Errorf("done = %+v", action.Done)
	}
	report, err := h.Report(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Actions) != 2 || !strings.Contains(report.Actions[0].Output, `"url":"https://git.test/o/r/pull/1"`) {
		t.Errorf("report actions = %+v", report.Actions)
	}
	hubtest.FailureGit(t, h.remote, "cat-file", "-e", "goworker/"+id+":work")
	h.sending(nil)
	h.answer(t, approval, tasks.ActionAnswer{})
	task := h.ended(t, id)
	if got := h.got(); len(got) != 1 || got[0] != `{"to":"https://git.test/o/r/pull/1"}` {
		t.Errorf("sent %q", got)
	}
	if len(h.pulls) != 1 || h.pulls[0].Title != "Say hello" || !h.pulls[0].Draft || h.runs != 1 {
		t.Errorf("pull requests = %+v after %d runs", h.pulls, h.runs)
	}
	if task.Delivery == nil || task.Delivery.Branch != "goworker/"+id {
		t.Errorf("delivery = %+v", task.Delivery)
	}
}

func TestOpenPullRequestNeverTwice(t *testing.T) {
	t.Parallel()
	t.Run("the answer got lost", func(t *testing.T) {
		t.Parallel()
		h := newActionHub(t, fmt.Sprintf(openStep, `,"approval":"never"`))
		h.lost = true
		h.ended(t, h.submit(t, `{}`))
		if len(h.pulls) != 1 {
			t.Errorf("pull requests = %+v", h.pulls)
		}
	})
	t.Run("it failed", func(t *testing.T) {
		t.Parallel()
		h := newActionHub(t, fmt.Sprintf(openStep, `,"approval":"never"`))
		h.openErr = errors.New("signed out")
		id := h.submit(t, `{}`)
		approval, action := h.asked(t, "")
		if action.Why != tasks.AskFailed || !strings.Contains(action.Detail, "signed out") {
			t.Fatalf("action = %+v", action)
		}
		h.answer(t, approval, tasks.ActionAnswer{})
		h.ended(t, id)
		if len(h.pulls) != 1 {
			t.Errorf("pull requests = %+v", h.pulls)
		}
		actionReport := reportedAction(t, h, id)
		if actionReport.Result != "done" || len(actionReport.Attempts) != 2 {
			t.Fatalf("retried action report = %+v", actionReport)
		}
		first, second := actionReport.Attempts[0], actionReport.Attempts[1]
		if first.Destination != "develop" || second.Destination != "develop" {
			t.Errorf("destinations = %q and %q, want develop", first.Destination, second.Destination)
		}
		if first.Result != "failed" || !strings.Contains(first.Reason, "signed out") ||
			first.DecidedBy == nil || first.DecidedBy.Kind != tasks.ActorWorkflow ||
			second.Result != "done" || second.DecidedBy == nil || second.DecidedBy.Kind != tasks.ActorOperator {
			t.Errorf("retried attempts = %+v", actionReport.Attempts)
		}
	})
	t.Run("nothing changed", func(t *testing.T) {
		t.Parallel()
		h := newActionHub(t, fmt.Sprintf(openStep, ""))
		h.written = ""
		h.ended(t, h.submit(t, `{}`))
		if len(h.pulls) != 0 {
			t.Errorf("pull requests = %+v", h.pulls)
		}
	})
}

const openNamed = `{"id":"pr","type":"action","action":"open_pull_request","with":{"branch":{"value":%q}}%s}`

// The work gets the chosen name in the remote only, and the next steps and a
// second try find the same pull request.
func TestOpenPullRequestWithABranchName(t *testing.T) {
	t.Parallel()
	h := newActionHub(t, fmt.Sprintf(openNamed, "fix/login", "")+`,{"id":"again","type":"action","action":"open_pull_request","with":{"branch":{"from":"pr.branch"}},"approval":"never"},
		{"id":"ready","type":"action","action":"ready_pull_request","with":{"pull_request":{"from":"pr.url"}},"approval":"never"}`)
	h.openErr = errors.New("signed out")
	id := h.submit(t, `{}`)
	approval, action := h.asked(t, "")
	if action.Target == nil || action.Target.Branch != "fix/login" || !strings.Contains(string(action.Data), `"branch":"fix/login"`) {
		t.Fatalf("data = %s, target %+v", action.Data, action.Target)
	}
	h.answer(t, approval, tasks.ActionAnswer{Data: json.RawMessage(`{"title":"Log in","into":"develop","branch":"fix/login","draft":true}`)})
	// The branch is in the remote already, and it is the one of this task.
	approval, action = h.asked(t, approval.ID)
	if action.Why != tasks.AskFailed || !strings.Contains(action.Detail, "signed out") {
		t.Fatalf("action = %+v", action)
	}
	if !strings.Contains(string(action.Data), `"title":"Log in"`) {
		t.Errorf("data = %s, want the corrected one", action.Data)
	}
	h.answer(t, approval, tasks.ActionAnswer{})
	task := h.ended(t, id)
	if len(h.pulls) != 1 || h.pulls[0].Branch != "fix/login" || h.pulls[0].Draft {
		t.Errorf("pull requests = %+v", h.pulls)
	}
	if got := hubtest.RecoveryGit(t, h.remote, "for-each-ref", "--format=%(refname)"); got != "refs/heads/fix/login" {
		t.Errorf("remote branches = %s", got)
	}
	if task.Delivery == nil || task.Delivery.Branch != "goworker/"+id {
		t.Errorf("delivery = %+v", task.Delivery)
	}
}

// A name that cannot be used pushes nothing, and a person can correct it.
func TestOpenPullRequestRefusesABranchName(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ name, branch, want string }{
		{"not a name", "a..b", "not a branch name"},
		{"protected", "Main", "is protected"},
		{"the target", "develop", "goes into"},
		{"of somebody else", "taken", "branch taken could not be made, choose another name"},
		{"the internal name, of somebody else", "goworker/t_0001", "branch goworker/t_0001 could not be made, choose another name"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newActionHub(t, fmt.Sprintf(openNamed, tt.branch, `,"approval":"never"`))
			// It is behind the work, so a push without force would move it.
			hubtest.FailureGit(t, h.root, "push", "-q", "origin", "develop:refs/heads/taken", "develop:refs/heads/goworker/t_0001")
			before := hubtest.RecoveryGit(t, h.remote, "for-each-ref")
			id := h.submit(t, `{}`)
			approval, action := h.asked(t, "")
			if action.Why != tasks.AskFailed || !strings.Contains(action.Detail, tt.want) {
				t.Fatalf("why = %s, %q, want %q", action.Why, action.Detail, tt.want)
			}
			// A correction is checked as the value of the workflow is.
			h.answer(t, approval, tasks.ActionAnswer{Data: json.RawMessage(`{"title":"Log in","into":"develop","branch":"master"}`)})
			approval, action = h.asked(t, approval.ID)
			if after := hubtest.RecoveryGit(t, h.remote, "for-each-ref"); after != before || len(h.pulls) != 0 || !strings.Contains(action.Detail, "master is protected") || action.Target.Branch != "master" {
				t.Fatalf("remote = %s, pull requests %+v, detail %q", after, h.pulls, action.Detail)
			}
			h.answer(t, approval, tasks.ActionAnswer{Data: json.RawMessage(`{"title":"Log in","into":"develop","branch":"fix/login"}`)})
			h.ended(t, id)
			if len(h.pulls) != 1 || h.pulls[0].Branch != "fix/login" {
				t.Errorf("pull requests = %+v", h.pulls)
			}
		})
	}
}

// The daemon stops after the push, even twice: the next try goes on with the name
// that the person gave, and knows the branch as the one of this task.
func TestOpenPullRequestAfterARestart(t *testing.T) {
	t.Parallel()
	const corrected = `{"title":"Log in","into":"develop","branch":"fix/b"}`
	for _, tt := range []struct {
		name, approval string
		asks           bool
	}{{"asks always", "always", true}, {"asks only after a failure", "never", false}} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newActionHub(t, fmt.Sprintf(openNamed, "fix/a", `,"approval":"`+tt.approval+`"`))
			if !tt.asks {
				// Without this the step pushes fix/a before anybody can correct it.
				hubtest.FailureGit(t, h.root, "push", "-q", "origin", "main:refs/heads/fix/a")
			}
			opened := make(chan struct{})
			h.opened = opened
			id := h.submit(t, `{}`)
			approval, _ := h.asked(t, "")
			h.answer(t, approval, tasks.ActionAnswer{Data: json.RawMessage(corrected)})
			for range 2 {
				<-opened
				h.stop()
				opened = make(chan struct{})
				h.opened = opened
				h.open(t)
				if tt.asks {
					var action tasks.Action
					approval, action = h.asked(t, approval.ID)
					if action.Why != tasks.AskPolicy || action.Target.Branch != "fix/b" || string(action.Data) != corrected {
						t.Fatalf("why = %s, data = %s, target %+v", action.Why, action.Data, action.Target)
					}
					h.answer(t, approval, tasks.ActionAnswer{})
				}
			}
			<-opened
			h.stop()
			h.open(t)
			if tt.asks {
				approval, _ = h.asked(t, approval.ID)
				h.answer(t, approval, tasks.ActionAnswer{})
			}
			h.ended(t, id)
			if len(h.pulls) != 1 || h.pulls[0].Branch != "fix/b" {
				t.Errorf("pull requests = %+v", h.pulls)
			}
			if got := hubtest.RecoveryGit(t, h.remote, "for-each-ref", "--format=%(refname)", "refs/heads/fix/b"); got != "refs/heads/fix/b" {
				t.Errorf("remote branch = %s", got)
			}
			if got := hubtest.RecoveryGit(t, h.remote, "for-each-ref", "--format=%(refname)", "refs/heads/fix/a"); (got == "") != tt.asks {
				t.Errorf("remote branch of the workflow = %q", got)
			}
		})
	}
}

// Somebody makes the branch while the push is on its way. It is not of the task,
// not even on a second try that finds the same commit there.
func TestOpenPullRequestLosesTheBranchToSomebodyElse(t *testing.T) {
	t.Parallel()
	h := newActionHub(t, fmt.Sprintf(openNamed, "fix/login", `,"approval":"never"`))
	hook := filepath.Join(h.remote, "hooks", "update")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\nrm \"$0\"\ngit update-ref \"$1\" \"$3\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	id := h.submit(t, `{}`)
	approval, action := h.asked(t, "")
	if !strings.Contains(action.Detail, "branch fix/login could not be made, choose another name") {
		t.Fatalf("detail = %q", action.Detail)
	}
	h.answer(t, approval, tasks.ActionAnswer{})
	approval, action = h.asked(t, approval.ID)
	if !strings.Contains(action.Detail, "the remote already has it") || len(h.pulls) != 0 {
		t.Fatalf("detail = %q, pull requests %+v", action.Detail, h.pulls)
	}
	h.answer(t, approval, tasks.ActionAnswer{Data: json.RawMessage(`{"title":"Log in","into":"develop","branch":"fix/mine"}`)})
	h.ended(t, id)
	if len(h.pulls) != 1 || h.pulls[0].Branch != "fix/mine" {
		t.Errorf("pull requests = %+v", h.pulls)
	}
}

// Somebody makes the branch with the same commit and the daemon stops before the
// remote answers: the next try does not take the branch as its own, also when it
// moved on meanwhile, and asks whatever the step does after a failure.
func TestOpenPullRequestStopsDuringThePush(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, approval string
		moves          bool
	}{
		{"goes on alone", "never", false},
		{"approved again, moved", "always", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newActionHub(t, fmt.Sprintf(openNamed, "fix/login", `,"approval":"`+tt.approval+`","on_failure":"continue"`))
			hook, pushing := filepath.Join(h.remote, "hooks", "update"), filepath.Join(t.TempDir(), "pushing")
			if err := os.WriteFile(hook, []byte("#!/bin/sh\nrm \"$0\"\ngit update-ref \"$1\" \"$3\"\ntouch '"+pushing+"'\nexec sleep 60\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			id := h.submit(t, `{}`)
			var approval tasks.Approval
			if tt.approval == "always" {
				approval, _ = h.asked(t, "")
				h.answer(t, approval, tasks.ActionAnswer{})
			}
			for deadline := time.Now().Add(hubtest.Wait); ; time.Sleep(5 * time.Millisecond) {
				if _, err := os.Stat(pushing); err == nil {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("the push did not start")
				}
			}
			h.stop()
			if tt.moves {
				next := hubtest.RecoveryGit(t, h.remote, "-c", "user.name=other", "-c", "user.email=other@example.com", "commit-tree", "-p", "fix/login", "-m", "more", "fix/login^{tree}")
				hubtest.RecoveryGit(t, h.remote, "update-ref", "refs/heads/fix/login", next)
			}
			h.open(t)
			if tt.approval == "always" {
				approval, _ = h.asked(t, approval.ID)
				h.answer(t, approval, tasks.ActionAnswer{})
			}
			approval, action := h.asked(t, approval.ID)
			if action.Why != tasks.AskFailed || !strings.Contains(action.Detail, actions.ErrBranchInDoubt.Error()) || len(h.pulls) != 0 {
				t.Fatalf("detail = %q, pull requests %+v", action.Detail, h.pulls)
			}
			h.answer(t, approval, tasks.ActionAnswer{Data: json.RawMessage(`{"title":"Log in","into":"develop","branch":"fix/mine"}`)})
			h.ended(t, id)
			if len(h.pulls) != 1 || h.pulls[0].Branch != "fix/mine" {
				t.Errorf("pull requests = %+v", h.pulls)
			}
		})
	}
}

// The push made the branch and its record got lost: a person decides, whatever the
// step does after a failure.
func TestOpenPullRequestWithoutTheRecord(t *testing.T) {
	t.Parallel()
	h := newActionHub(t, fmt.Sprintf(openNamed, "fix/login", `,"approval":"never","on_failure":"continue"`))
	dsn := url.URL{Scheme: "file", Path: filepath.Join(h.dir, "state.db"), RawQuery: "_pragma=busy_timeout(5000)"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		t.Fatal(err)
	}
	_, triggerErr := db.ExecContext(t.Context(), "CREATE TRIGGER lose_record BEFORE INSERT ON events WHEN NEW.kind = 'branch_pushed' BEGIN SELECT RAISE(ABORT, 'the record got lost'); END")
	if err := errors.Join(triggerErr, db.Close()); err != nil {
		t.Fatal(err)
	}
	id := h.submit(t, `{}`)
	approval, action := h.asked(t, "")
	if action.Why != tasks.AskFailed || !strings.Contains(action.Detail, actions.ErrBranchInDoubt.Error()) || len(h.pulls) != 0 {
		t.Fatalf("why = %s, detail = %q, pull requests %+v", action.Why, action.Detail, h.pulls)
	}
	h.answer(t, approval, tasks.ActionAnswer{Answer: tasks.AnswerSkip})
	h.ended(t, id)
}

// A later step takes the internal branch that an earlier one made without a name.
func TestOpenPullRequestNamesTheBranchOfAnEarlierStep(t *testing.T) {
	t.Parallel()
	h := newActionHub(t, fmt.Sprintf(openStep, `,"approval":"never"`)+`,{"id":"again","type":"action","action":"open_pull_request","with":{"branch":{"from":"pr.branch"}},"approval":"never"}`)
	id := h.submit(t, `{}`)
	h.ended(t, id)
	if len(h.pulls) != 1 || h.pulls[0].Branch != "goworker/"+id {
		t.Errorf("pull requests = %+v", h.pulls)
	}
}

// Nobody knows whether a tool that did not answer acted, so a person says it.
func TestActionInDoubt(t *testing.T) {
	for _, tt := range []struct {
		name, answer string
		want         int
	}{{"it happened", tasks.AnswerDone, 0}, {"try again", tasks.AnswerDo, 1}} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newActionHub(t, fmt.Sprintf(tellStep, `,"approval":"never"`))
			h.sending(func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() })
			id := h.submit(t, `{}`)
			approval, action := h.asked(t, "")
			if action.Why != tasks.AskUncertain || approval.MaxRevisions != 0 {
				t.Fatalf("action = %+v, revisions %d", action, approval.MaxRevisions)
			}
			h.sending(nil)
			h.answer(t, approval, tasks.ActionAnswer{Answer: tt.answer})
			h.ended(t, id)
			if got := h.got(); len(got) != tt.want {
				t.Errorf("sent %q, want %d", got, tt.want)
			}
			actionReport := reportedAction(t, h, id)
			result := "done"
			if tt.answer == tasks.AnswerDone {
				result = "done_by_person"
			}
			if actionReport.Result != result || len(actionReport.Attempts) != 1+tt.want || actionReport.Attempts[0].Result != "uncertain" ||
				actionReport.DecidedBy == nil || actionReport.DecidedBy.Kind != tasks.ActorOperator {
				t.Errorf("uncertain action report = %+v", actionReport)
			}
		})
	}
}

func TestMergeAction(t *testing.T) {
	t.Parallel()
	h := newActionHub(t, `{"id":"land","type":"action","action":"merge","with":{"into":{"value":"main"}},"approval":"never"}`)
	id := h.submit(t, `{}`)
	// The rails protect main, so the step asks although it says never.
	approval, action := h.asked(t, "")
	if action.Why != tasks.AskProtected || !action.Fixed || action.Target == nil || action.Target.Protected != "main" || !action.Target.Untested {
		t.Fatalf("action = %+v, target %+v", action, action.Target)
	}
	_, err := h.AnswerAction(t.Context(), approval.ID, approval.Hash, "", tasks.ActionAnswer{})
	if failure := (*fault.Error)(nil); !errors.As(err, &failure) || failure.Kind != fault.RailBlocked {
		t.Fatalf("without the name of the branch = %v", err)
	}
	h.answer(t, approval, tasks.ActionAnswer{ConfirmProtected: "main"})
	h.ended(t, id)
	hubtest.FailureGit(t, h.root, "cat-file", "-e", "main:work")
	last, err := h.LastDelivery(t.Context(), id)
	if err != nil || last == nil || last.State != client.IntegrationDelivered || last.Actor.Kind != tasks.ActorOperator {
		t.Errorf("delivery = %+v: %v", last, err)
	}
}

func TestMergeActionWithoutAsking(t *testing.T) {
	t.Parallel()
	h := newActionHub(t, `{"id":"land","type":"action","action":"merge","approval":"never"}`)
	id := h.submit(t, `{}`)
	h.ended(t, id)
	hubtest.FailureGit(t, h.root, "cat-file", "-e", "develop:work")
	if last, err := h.LastDelivery(t.Context(), id); err != nil || last == nil || last.Actor.Kind != tasks.ActorWorkflow {
		t.Errorf("delivery = %+v: %v", last, err)
	}
}

// What a person approved is the pull request that they saw.
func TestReadyPullRequestAction(t *testing.T) {
	t.Parallel()
	h := newActionHub(t, `{"id":"ready","type":"action","action":"ready_pull_request","with":{"pull_request":{"from":"input.pull"}}}`)
	h.pulls = []workspaces.PullRequest{{Number: 1, URL: "https://git.test/o/r/pull/1", Title: "Draft", Commit: "one", Draft: true, State: workspaces.PullRequestOpen, Checks: workspaces.ChecksPending}}
	id := h.submit(t, `{"pull":"1"}`)
	approval, action := h.asked(t, "")
	if target := action.Target; target == nil || target.Commit != "one" || target.Before != "draft" || target.After != "ready" {
		t.Fatalf("target = %+v", target)
	}
	h.mu.Lock()
	h.pulls[0].Commit, h.pulls[0].Checks = "two", workspaces.ChecksPassed
	h.mu.Unlock()
	h.answer(t, approval, tasks.ActionAnswer{})
	approval, action = h.asked(t, approval.ID)
	if action.Why != tasks.AskChanged || action.Target.Commit != "two" || !h.pulls[0].Draft {
		t.Fatalf("action = %+v, target %+v", action, action.Target)
	}
	h.answer(t, approval, tasks.ActionAnswer{})
	h.ended(t, id)
	if h.pulls[0].Draft {
		t.Error("the pull request is still a draft")
	}
	// Once it is ready there is nothing to ask.
	h.ended(t, h.submit(t, `{"pull":"1"}`))
}

// A reviewer can send the work back from an action, which then asks again.
func TestActionRequestChanges(t *testing.T) {
	t.Parallel()
	h := newActionHub(t, fmt.Sprintf(tellStep, ""))
	id := h.submit(t, `{}`)
	approval, _ := h.asked(t, "")
	if _, err := h.RequestChanges(t.Context(), approval.ID, approval.Hash, "Be warmer"); err != nil {
		t.Fatal(err)
	}
	approval, _ = h.asked(t, approval.ID)
	if h.runs != 2 || len(h.got()) != 0 {
		t.Errorf("%d runs, sent %q", h.runs, h.got())
	}
	h.answer(t, approval, tasks.ActionAnswer{})
	h.ended(t, id)
	if len(h.got()) != 1 {
		t.Errorf("sent %q", h.got())
	}
}

// A stop in the middle leaves in doubt whether the action happened, and the next
// daemon asks a person instead of doing it again.
func TestActionCutByAStop(t *testing.T) {
	t.Run("same source", func(t *testing.T) {
		t.Parallel()
		testActionCutByAStop(t, false)
	})
	t.Run("changed source", func(t *testing.T) {
		t.Parallel()
		testActionCutByAStop(t, true)
	})
}

func testActionCutByAStop(t *testing.T, changedSource bool) {
	t.Helper()
	started := make(chan struct{}, 1)
	h := &toolHub{dir: t.TempDir(), kind: "code", prompts: map[string]string{}, answer: func(ctx context.Context) ([]byte, error) {
		started <- struct{}{}
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	stop := h.open(t)
	hubtest.PublishConfig(t, h.Hub, fmt.Sprintf(`{"apiVersion":"goworker/v1","projects":{"repo":{"root":%q}},
		"profiles":{"dev":{"adapter":"fake","access":"read_only"}},
		"tools":[{"name":"send","kind":"code","language":"go","source":%q,"description":"Sends","outside":true,"timeout":"30s",
			"examples":[{"input":{"to":"a"},"output":{"id":{"is":"any"}}}]}],
		"workflows":{"demo":{"projects":["repo"],"inputs":{"to":{"type":"string","required":true,"max_bytes":100}},"steps":[
			{"id":"write","type":"agent","profile":"dev"},
			{"id":"tell","type":"action","action":"send","with":{"to":{"from":"input.to"}}}]}}}`, t.TempDir(), sendCode))
	task, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo", Inputs: json.RawMessage(`{"to":"Hello, Ana."}`)})
	if err != nil {
		t.Fatal(err)
	}
	approval := hubtest.NextApproval(t, h.db, "")
	const corrected = `{"to":"Hello, Eva."}`
	if _, err := h.AnswerAction(t.Context(), approval.ID, approval.Hash, "", tasks.ActionAnswer{Data: json.RawMessage(corrected)}); err != nil {
		t.Fatal(err)
	}
	<-started
	stop()
	stop = h.open(t)
	approval = hubtest.NextApproval(t, h.db, approval.ID)
	if !strings.Contains(string(approval.Subject), `"why":"uncertain"`) || !strings.Contains(string(approval.Subject), `"data":`+corrected) {
		t.Fatalf("approval = %s", approval.Subject)
	}
	stop()
	want := corrected
	if changedSource {
		// Change the source underneath the pending approval while the daemon is stopped.
		want = `{"to":"Hello, Bea."}`
		dsn := url.URL{Scheme: "file", Path: filepath.Join(h.dir, "state.db"), RawQuery: "_pragma=busy_timeout(5000)"}
		db, err := sql.Open("sqlite", dsn.String())
		if err != nil {
			t.Fatal(err)
		}
		_, updateErr := db.ExecContext(t.Context(), "UPDATE tasks SET inputs = ? WHERE workflow = 'demo'", want)
		if err := errors.Join(updateErr, db.Close()); err != nil {
			t.Fatalf("update source data: %v", err)
		}
	}
	h.answer = func(context.Context) ([]byte, error) { return []byte(`{"id":"m1"}`), nil }
	h.open(t)
	if _, err := h.AnswerAction(t.Context(), approval.ID, approval.Hash, "", tasks.ActionAnswer{}); err != nil {
		t.Fatal(err)
	}
	if changedSource {
		approval = hubtest.NextApproval(t, h.db, approval.ID)
		if !strings.Contains(string(approval.Subject), `"why":"changed"`) || !strings.Contains(string(approval.Subject), `"data":`+want) {
			t.Fatalf("approval = %s", approval.Subject)
		}
		if got := h.used(); len(got) != 1 {
			t.Fatalf("sent %q before the changed data was approved", got)
		}
		if _, err := h.AnswerAction(t.Context(), approval.ID, approval.Hash, "", tasks.ActionAnswer{}); err != nil {
			t.Fatal(err)
		}
	}
	hubtest.WaitForStatus(t, h.db, task.ID, tasks.Succeeded)
	if got := h.used(); len(got) != 2 || got[0] != corrected || got[1] != want {
		t.Errorf("sent %q, want %s then %s", got, corrected, want)
	}
}

// The work of a task goes into a branch once, whatever asks for it again.
func TestMergeActionTwice(t *testing.T) {
	t.Parallel()
	h := newActionHub(t, `{"id":"land","type":"action","action":"merge","approval":"never"},{"id":"again","type":"action","action":"merge","with":{"into":{"from":"land.into"}},"approval":"never"}`)
	h.ended(t, h.submit(t, `{}`))
	if got := hubtest.RecoveryGit(t, h.root, "rev-list", "--count", "develop"); got != "3" {
		t.Errorf("develop has %s commits", got)
	}
}

// A connection that broke is in doubt, so it asks even if the step goes on when it fails.
func TestActionInDoubtAfterACut(t *testing.T) {
	t.Parallel()
	h := newActionHub(t, fmt.Sprintf(tellStep, `,"approval":"never","on_failure":"continue"`))
	h.sending(func(context.Context) error { return fmt.Errorf("%w: EOF", tools.ErrUncertain) })
	id := h.submit(t, `{}`)
	approval, action := h.asked(t, "")
	if action.Why != tasks.AskUncertain || !strings.Contains(action.Detail, "EOF") {
		t.Fatalf("action = %+v", action)
	}
	h.answer(t, approval, tasks.ActionAnswer{Answer: tasks.AnswerDone})
	h.ended(t, id)
	if got := h.got(); len(got) != 0 {
		t.Errorf("sent %q after a person said that it was done", got)
	}
}

// A push that nobody answers ends by its own limit, and trying it again is safe.
func TestOpenPullRequestWithoutAnAnswer(t *testing.T) {
	t.Parallel()
	// The system accepts the connection, and nobody reads it.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	h := newActionHub(t, fmt.Sprintf(openStep, `,"approval":"never"`))
	h.git.PushTimeout = time.Second
	hubtest.FailureGit(t, h.root, "remote", "set-url", "origin", "git://"+listener.Addr().String()+"/project")
	id := h.submit(t, `{}`)
	_, action := h.asked(t, "")
	if want := "push goworker/" + id + ": the remote origin did not answer in time"; action.Why != tasks.AskFailed || action.Detail != want {
		t.Errorf("action = %+v, want %q", action, want)
	}
}
