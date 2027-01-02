package app

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/NNull13/GoWorkerAI/desktop/internal/daemon"
	"github.com/NNull13/GoWorkerAI/v2/client"
)

// ClientBackend serves the desktop view from the live daemon.
type ClientBackend struct {
	api    *client.Client
	feed   *liveFeed
	outage daemon.Outage

	catalogMu  sync.Mutex
	cachedRev  string
	cachedForm activeCatalog
}

// NewClientBackend returns a ClientBackend backed by api that reports outage
// while the daemon does not answer.
func NewClientBackend(api *client.Client, outage daemon.Outage) *ClientBackend {
	return &ClientBackend{api: api, feed: newLiveFeed(api), outage: outage}
}

// Notifications returns a notifier that follows the daemon feed and shows
// notices through out. Call it before RunFeed.
func (b *ClientBackend) Notifications(out Notifier) *Notifications {
	notes := NewNotifications(b.api, out, time.Now())
	b.feed.observe = notes.Observe
	return notes
}

// RunFeed polls the daemon event stream until ctx is cancelled.
func (b *ClientBackend) RunFeed(ctx context.Context) {
	b.feed.run(ctx)
}

func (b *ClientBackend) Snapshot(ctx context.Context) (snapshot, error) {
	page, err := b.api.ListTasks(ctx, client.ListTasksOptions{})
	if err != nil {
		return snapshot{}, b.mapError(err)
	}
	approvals, err := b.api.ListApprovals(ctx)
	if err != nil {
		return snapshot{}, b.mapError(err)
	}
	status, err := b.api.Hub(ctx)
	if err != nil {
		return snapshot{}, b.mapError(err)
	}
	var cfg activeCatalog
	if status.Revision != nil {
		cfg, err = b.configForRevision(ctx, *status.Revision)
		if err != nil {
			return snapshot{}, err
		}
	}
	// ListApprovals returns age order. Preserve it for equal expiry times.
	slices.SortStableFunc(approvals.Approvals, func(a, b client.Approval) int { return a.ExpiresAt.Compare(b.ExpiresAt) })
	return snapshot{
		Mode: "live", At: time.Now().UTC(), Hub: status,
		Tasks: viewTasks(page.Tasks), Next: page.Next, Approvals: viewApprovals(approvals.Approvals), Workflows: cfg.Workflows,
	}, nil
}

func (b *ClientBackend) OlderTasks(ctx context.Context, before string) (taskPage, error) {
	page, err := b.api.ListTasks(ctx, client.ListTasksOptions{Before: before})
	if err != nil {
		return taskPage{}, b.mapError(err)
	}
	return taskPage{Tasks: viewTasks(page.Tasks), Next: page.Next}, nil
}

func (b *ClientBackend) Feed(ctx context.Context, after int64) (client.EventsPage, error) {
	page, err := b.feed.read(ctx, after)
	return page, b.mapError(err)
}

func (b *ClientBackend) Task(ctx context.Context, id string) (task, error) {
	value, err := b.api.GetTask(ctx, id)
	return viewTask(value), b.mapError(err)
}

func (b *ClientBackend) Submit(ctx context.Context, req client.SubmitTaskRequest) (task, error) {
	value, err := b.api.SubmitTask(ctx, req)
	return viewTask(value), b.mapError(err)
}

func (b *ClientBackend) DecideApproval(ctx context.Context, d approvalDecision) error {
	reason := strings.TrimSpace(d.Reason)
	if d.Approve && d.Hash == "" {
		return &apiError{status: http.StatusBadRequest, Code: "INVALID_REQUEST", Message: "approving needs the full subject hash"}
	}
	if !d.Approve && reason == "" {
		return &apiError{status: http.StatusBadRequest, Code: "REASON_REQUIRED", Message: "give a reason to reject an approval"}
	}
	decision := client.DecisionReject
	if d.Approve {
		decision = cmp.Or(d.Answer, client.DecisionApprove)
	}
	_, err := b.api.Decide(ctx, d.ID, client.DecisionRequest{Decision: decision, Hash: d.Hash, Reason: reason, Data: d.Data, ConfirmProtected: d.ConfirmProtected})
	return b.mapError(err)
}

const maxFeedbackLength = 8192

func (b *ClientBackend) RequestChanges(ctx context.Context, id, hash, feedback string) error {
	if hash == "" {
		return &apiError{status: http.StatusBadRequest, Code: "INVALID_REQUEST", Message: "requesting changes needs the full subject hash"}
	}
	feedback = strings.TrimSpace(feedback)
	if feedback == "" || len(feedback) > maxFeedbackLength {
		return &apiError{status: http.StatusBadRequest, Code: "FEEDBACK_REQUIRED", Message: "give 1 to 8192 characters of feedback to request changes"}
	}
	_, err := b.api.Decide(ctx, id, client.DecisionRequest{
		Decision: client.DecisionRequestChanges,
		Hash:     hash,
		Feedback: feedback,
	})
	return b.mapError(err)
}

func (b *ClientBackend) Recovery(ctx context.Context, id string) (client.Recovery, error) {
	rec, err := b.api.Recovery(ctx, id)
	return rec, b.mapError(err)
}

func (b *ClientBackend) Recover(ctx context.Context, id, action string) (client.RecoveryResult, error) {
	switch action {
	case "discard", "keep", "retry":
	default:
		return client.RecoveryResult{}, &apiError{status: http.StatusBadRequest, Code: "INVALID_REQUEST", Message: "unknown recovery action"}
	}
	res, err := b.api.Recover(ctx, id, action)
	return res, b.mapError(err)
}

func (b *ClientBackend) ResumeForce(ctx context.Context) error {
	_, err := b.api.ResumeForce(ctx)
	return b.mapError(err)
}

func (b *ClientBackend) Usage(ctx context.Context, days int) (client.UsageReport, error) {
	report, err := b.api.Usage(ctx, days)
	return report, b.mapError(err)
}

func (b *ClientBackend) TeamWork(ctx context.Context, days int) (client.TeamWork, error) {
	work, err := b.api.TeamWork(ctx, days)
	return work, b.mapError(err)
}

// Limits returns the daemon's provider usage report.
func (b *ClientBackend) Limits(ctx context.Context, refresh bool) (client.LimitsReport, error) {
	report, err := b.api.Limits(ctx, refresh)
	return report, b.mapError(err)
}

// Providers returns the cached provider checks and active quota pauses; it never forces a probe.
func (b *ClientBackend) Providers(ctx context.Context, refresh bool) (client.ProviderReport, error) {
	report, err := b.api.Providers(ctx, refresh)
	return report, b.mapError(err)
}

// TaskEvents returns the full recorded history of one task.
func (b *ClientBackend) TaskEvents(ctx context.Context, id string) ([]client.Event, error) {
	events, err := b.api.TaskEvents(ctx, id)
	return events.Events, b.mapError(err)
}

// Inbox returns what needs the operator, as the daemon computes it for the CLI.
func (b *ClientBackend) Inbox(ctx context.Context) (client.Inbox, error) {
	inbox, err := b.api.Inbox(ctx)
	return inbox, b.mapError(err)
}

func (b *ClientBackend) Team(ctx context.Context) (teamView, error) {
	resp, err := b.api.Team(ctx)
	if err != nil {
		return teamView{}, b.mapError(err)
	}
	return viewTeam(resp), nil
}

func (b *ClientBackend) CancelTask(ctx context.Context, id string) error {
	_, err := b.api.CancelTask(ctx, id)
	return b.mapError(err)
}

// ResolveConflict sends a delivery conflict back to the team.
func (b *ClientBackend) ResolveConflict(ctx context.Context, id string, req client.ResolveConflictRequest) (task, error) {
	value, err := b.api.ResolveConflict(ctx, id, req)
	return viewTask(value), b.mapError(err)
}

// DeliverTask merges the work of a succeeded task into a local branch.
func (b *ClientBackend) DeliverTask(ctx context.Context, id string, req client.DeliverTaskRequest) (client.Integration, error) {
	value, err := b.api.DeliverTask(ctx, id, req)
	return value, b.mapError(err)
}

// RepinTask moves a task held for a repin to the active configuration.
func (b *ClientBackend) RepinTask(ctx context.Context, id string) error {
	_, err := b.api.RepinTask(ctx, id)
	return b.mapError(err)
}

// ChoosePath takes a path at the decision that a task waits on.
func (b *ClientBackend) ChoosePath(ctx context.Context, id string, req client.ChoosePathRequest) error {
	_, err := b.api.ChoosePath(ctx, id, req)
	return b.mapError(err)
}

// AnswerTask answers the question of an agent that a task waits on.
func (b *ClientBackend) AnswerTask(ctx context.Context, id string, req client.AnswerTaskRequest) error {
	_, err := b.api.AnswerTask(ctx, id, req)
	return b.mapError(err)
}

// DecideStart approves or rejects the start of a task that waits for it.
func (b *ClientBackend) DecideStart(ctx context.Context, id string, req client.StartDecisionRequest) error {
	_, err := b.api.DecideStart(ctx, id, req)
	return b.mapError(err)
}

// SetStartApproval turns the approval of the new tasks before they start on or off.
func (b *ClientBackend) SetStartApproval(ctx context.Context, on bool) error {
	_, err := b.api.SetStartApproval(ctx, on)
	return b.mapError(err)
}

// TryDecision gives the path that a decision takes for some values, without a task.
func (b *ClientBackend) TryDecision(ctx context.Context, req client.TryDecisionRequest) (client.TaskDecision, error) {
	value, err := b.api.TryDecision(ctx, req)
	return value, b.mapError(err)
}

// CancelTree cancels a task and the non-terminal tasks it launched.
func (b *ClientBackend) CancelTree(ctx context.Context, id string) ([]string, error) {
	result, err := b.api.CancelTaskTree(ctx, id)
	return result.Cancelled, b.mapError(err)
}

// PauseHub stops the daemon from starting new work until it is resumed.
func (b *ClientBackend) PauseHub(ctx context.Context, reason string) error {
	_, err := b.api.Pause(ctx, reason)
	return b.mapError(err)
}

func (b *ClientBackend) ResumeHub(ctx context.Context) error {
	_, err := b.api.Resume(ctx)
	return b.mapError(err)
}

// HandleTask marks a failed, cancelled or interrupted task as handled, or
// dismisses a failed delivery, with a note.
func (b *ClientBackend) HandleTask(ctx context.Context, id, note string) error {
	_, err := b.api.HandleTask(ctx, id, note)
	return b.mapError(err)
}

// RetryTask submits the work of an ended task again. The key makes a second
// click return the same new task.
func (b *ClientBackend) RetryTask(ctx context.Context, id string) (task, error) {
	source, err := b.api.GetTask(ctx, id)
	if err != nil {
		return task{}, b.mapError(err)
	}
	return b.Submit(ctx, client.SubmitTaskRequest{
		Workflow: source.Workflow, Project: source.Project, Inputs: source.Inputs, BaseTask: source.BaseTask, Acceptance: source.Acceptance, Key: "retry-" + source.ID,
	})
}

// PauseAutonomy turns the autonomy kill switch on.
func (b *ClientBackend) PauseAutonomy(ctx context.Context, reason string) error {
	_, err := b.api.PauseAutonomy(ctx, reason)
	return b.mapError(err)
}

// ResumeAutonomy turns the autonomy kill switch off.
func (b *ClientBackend) ResumeAutonomy(ctx context.Context) error {
	_, err := b.api.ResumeAutonomy(ctx)
	return b.mapError(err)
}

// mapError turns client errors into the apiError the frontend understands.
func (b *ClientBackend) mapError(err error) error {
	if err == nil {
		return nil
	}
	var apiErr *client.APIError
	if errors.As(err, &apiErr) {
		return &apiError{status: apiErr.StatusCode, Code: apiErr.Code, Message: apiErr.Message, Path: validationPath(apiErr), Changes: apiErr.Changes, Stops: apiErr.Stops}
	}
	var transport *client.TransportError
	if errors.As(err, &transport) {
		return &apiError{
			status: http.StatusServiceUnavailable, Code: b.outage.Code, Message: b.outage.Message,
			Command: b.outage.Command, Log: b.outage.Log,
		}
	}
	if errors.Is(err, client.ErrInvalidID) || errors.Is(err, client.ErrRequestTooLarge) {
		return &apiError{status: http.StatusBadRequest, Code: "INVALID_REQUEST", Message: err.Error()}
	}
	return err
}

// Config returns the active configuration, or an empty view when none is published.
func (b *ClientBackend) Config(ctx context.Context) (configView, error) {
	rev, err := b.api.GetConfig(ctx)
	// The daemon answers 404 NOT_FOUND when no revision is active yet.
	if errors.Is(err, &client.APIError{StatusCode: http.StatusNotFound, Code: "NOT_FOUND"}) || errors.Is(err, &client.APIError{Code: "NO_ACTIVE_CONFIG"}) {
		return configView{}, nil
	}
	if err != nil {
		return configView{}, b.mapError(err)
	}
	return configView{Revision: rev.ID, Config: rev.Data}, nil
}

// PublishConfig publishes a configuration, forwarding the authority confirmation unchanged.
func (b *ClientBackend) PublishConfig(ctx context.Context, req client.PublishConfigRequest) (configView, error) {
	rev, err := b.api.PublishConfig(ctx, req)
	if err != nil {
		return configView{}, b.mapError(err)
	}
	return configView{Revision: rev.ID, Config: rev.Data}, nil
}

// Models returns the installed provider CLI's catalog, as read by the daemon.
func (b *ClientBackend) Models(ctx context.Context, provider string, refresh bool) (client.ModelsReport, error) {
	report, err := b.api.Models(ctx, provider, refresh)
	return report, b.mapError(err)
}
