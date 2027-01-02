package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// MaxEventWait is the longest the daemon waits for a new event.
const MaxEventWait = 60 * time.Second

// Events reads the feed after a global sequence, optionally waiting for new events.
func (c *Client) Events(ctx context.Context, after int64, opts EventsOptions) (EventsPage, error) {
	query := url.Values{"after": {strconv.FormatInt(after, 10)}}
	if opts.Limit != 0 {
		query.Set("limit", strconv.Itoa(opts.Limit))
	}
	if opts.Wait != 0 {
		query.Set("wait", opts.Wait.String())
	}
	if opts.Task != "" {
		query.Set("task", opts.Task)
	}
	httpClient := *c.http
	if opts.Wait > 0 {
		httpClient.Timeout = max(httpClient.Timeout, min(opts.Wait, MaxEventWait)+5*time.Second)
	}
	return call[EventsPage](ctx, &Client{http: &httpClient, tokenPath: c.tokenPath}, http.MethodGet, "/events?"+query.Encode(), nil, 0)
}

// Hub returns the daemon's current dispatch state.
func (c *Client) Hub(ctx context.Context) (HubStatus, error) {
	return call[HubStatus](ctx, c, http.MethodGet, "/hub", nil, 0)
}

// GetConfig returns the active configuration revision.
func (c *Client) GetConfig(ctx context.Context) (Revision, error) {
	return call[Revision](ctx, c, http.MethodGet, "/config", nil, 0)
}

// DoctorConfig returns the active configuration and daemon-side project checks.
func (c *Client) DoctorConfig(ctx context.Context) (ConfigDoctor, error) {
	return call[ConfigDoctor](ctx, c, http.MethodGet, "/config/doctor", nil, 0)
}

// PublishConfig publishes a configuration if the expected revision matches.
func (c *Client) PublishConfig(ctx context.Context, req PublishConfigRequest) (Revision, error) {
	return call[Revision](ctx, c, http.MethodPost, "/config", req, MaxPublishConfigBytes)
}

// PreviewConfig compares a configuration with the active one and publishes nothing.
func (c *Client) PreviewConfig(ctx context.Context, req PreviewConfigRequest) (ConfigPreview, error) {
	return call[ConfigPreview](ctx, c, http.MethodPost, "/config/preview", req, MaxPublishConfigBytes)
}

// ListTasks returns every unfinished task and a page of finished ones in
// ascending sequence order, with clipped inputs. Use GetTask for full inputs.
func (c *Client) ListTasks(ctx context.Context, opts ListTasksOptions) (TaskPage, error) {
	query := url.Values{}
	if opts.Limit != 0 {
		query.Set("limit", strconv.Itoa(opts.Limit))
	}
	if opts.Before != "" {
		query.Set("before", opts.Before)
	}
	path := "/tasks"
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	return call[TaskPage](ctx, c, http.MethodGet, path, nil, 0)
}

// SubmitTask submits a task and returns it after the daemon commits it.
func (c *Client) SubmitTask(ctx context.Context, req SubmitTaskRequest) (Task, error) {
	if len(req.Inputs) == 0 {
		req.Inputs = json.RawMessage("{}")
	}
	return call[Task](ctx, c, http.MethodPost, "/tasks", req, MaxSubmitTaskBytes)
}

// GetTask returns the task with the specified ID.
func (c *Client) GetTask(ctx context.Context, id string) (Task, error) {
	path, err := resourcePath("tasks", id)
	if err != nil {
		return Task{}, err
	}
	return call[Task](ctx, c, http.MethodGet, path, nil, 0)
}

// TaskEvents returns the events of a task in sequence order.
func (c *Client) TaskEvents(ctx context.Context, id string) (EventList, error) {
	path, err := resourcePath("tasks", id)
	if err != nil {
		return EventList{}, err
	}
	return call[EventList](ctx, c, http.MethodGet, path+"/events", nil, 0)
}

// TaskDiff returns the diff of a task with the given snapshot, or the latest
// that a step stored when snapshot is empty.
func (c *Client) TaskDiff(ctx context.Context, id, snapshot string) (TaskDiff, error) {
	path, err := resourcePath("tasks", id)
	if err != nil {
		return TaskDiff{}, err
	}
	path += "/diff"
	if snapshot != "" {
		path += "?" + url.Values{"snapshot": {snapshot}}.Encode()
	}
	return call[TaskDiff](ctx, c, http.MethodGet, path, nil, 0)
}

// TaskLogs lists the logs of a task in the order they were written.
func (c *Client) TaskLogs(ctx context.Context, id string) (TaskLogList, error) {
	path, err := resourcePath("tasks", id)
	if err != nil {
		return TaskLogList{}, err
	}
	return call[TaskLogList](ctx, c, http.MethodGet, path+"/logs", nil, 0)
}

// TaskLog reads the end of one log of a task.
func (c *Client) TaskLog(ctx context.Context, id string, opts TaskLogOptions) (TaskLogText, error) {
	path, err := resourcePath("tasks", id)
	if err != nil {
		return TaskLogText{}, err
	}
	query := url.Values{"step": {opts.Step}}
	if opts.Round != 0 {
		query.Set("round", strconv.Itoa(opts.Round))
	}
	if opts.Repair != nil {
		query.Set("repair", strconv.Itoa(*opts.Repair))
	}
	if opts.Tail != 0 {
		query.Set("tail", strconv.Itoa(opts.Tail))
	}
	return call[TaskLogText](ctx, c, http.MethodGet, path+"/logs?"+query.Encode(), nil, 0)
}

// CancelTask requests cancellation of a task.
func (c *Client) CancelTask(ctx context.Context, id string) (Acceptance, error) {
	path, err := resourcePath("tasks", id)
	if err != nil {
		return Acceptance{}, err
	}
	return call[Acceptance](ctx, c, http.MethodPost, path+"/cancel", nil, 0)
}

// RepinTask moves a task held for a repin, or paused by a usage limit, to the
// active configuration and queues it again.
func (c *Client) RepinTask(ctx context.Context, id string) (Task, error) {
	path, err := resourcePath("tasks", id)
	if err != nil {
		return Task{}, err
	}
	return call[Task](ctx, c, http.MethodPost, path+"/repin", nil, 0)
}

// ChoosePath takes a path at the decision that a paused task waits on, and
// queues the task again. Only a person may choose.
func (c *Client) ChoosePath(ctx context.Context, id string, req ChoosePathRequest) (Task, error) {
	path, err := resourcePath("tasks", id)
	if err != nil {
		return Task{}, err
	}
	return call[Task](ctx, c, http.MethodPost, path+"/path", req, MaxChoosePathBytes)
}

// AnswerTask answers the question that a paused task waits on, and queues the
// task again. A scoped token can answer for the tasks that it submitted and the
// ones that they launched.
func (c *Client) AnswerTask(ctx context.Context, id string, req AnswerTaskRequest) (Task, error) {
	path, err := resourcePath("tasks", id)
	if err != nil {
		return Task{}, err
	}
	return call[Task](ctx, c, http.MethodPost, path+"/answer", req, MaxAnswerTaskBytes)
}

// DecideStart approves or rejects the start of a task paused for
// [PauseStartApproval]. Only a person may decide.
func (c *Client) DecideStart(ctx context.Context, id string, req StartDecisionRequest) (Task, error) {
	path, err := resourcePath("tasks", id)
	if err != nil {
		return Task{}, err
	}
	return call[Task](ctx, c, http.MethodPost, path+"/start", req, MaxStartDecisionBytes)
}

// SetStartApproval turns the start approval on or off. While it is on, the new
// tasks of agents, triggers and tokens wait until a person approves their
// start. Tasks that already wait go on waiting when it is turned off.
func (c *Client) SetStartApproval(ctx context.Context, on bool) (StartApproval, error) {
	return call[StartApproval](ctx, c, http.MethodPost, "/start-approval", StartApproval{On: on}, MaxStartDecisionBytes)
}

// TryDecision returns the path that a decision step gives for some values, with
// the rules it read. It runs no agent and stores nothing. The path is empty when
// a person would have to choose.
func (c *Client) TryDecision(ctx context.Context, req TryDecisionRequest) (TaskDecision, error) {
	return call[TaskDecision](ctx, c, http.MethodPost, "/decisions/try", req, MaxTryDecisionBytes)
}

// CancelTaskTree requests cancellation of a task and its non-terminal descendants.
func (c *Client) CancelTaskTree(ctx context.Context, id string) (Acceptance, error) {
	path, err := resourcePath("tasks", id)
	if err != nil {
		return Acceptance{}, err
	}
	return call[Acceptance](ctx, c, http.MethodPost, path+"/cancel?tree=true", nil, 0)
}

// HandleTask marks a failed, interrupted, or cancelled task handled
// with a required note of up to [MaxHandledNoteBytes] bytes.
func (c *Client) HandleTask(ctx context.Context, id, note string) (Acceptance, error) {
	path, err := resourcePath("tasks", id)
	if err != nil {
		return Acceptance{}, err
	}
	return call[Acceptance](ctx, c, http.MethodPost, path+"/handle", HandleTaskRequest{Note: note}, MaxHandleTaskBytes)
}

// DeliverTask merges the work of a succeeded task into a local branch and
// returns the result; repeating it returns the recorded delivery. The daemon
// may run the project check first, so the request has no timeout of its own:
// cancelling ctx stops the delivery before the branch moves.
func (c *Client) DeliverTask(ctx context.Context, id string, req DeliverTaskRequest) (Integration, error) {
	path, err := resourcePath("tasks", id)
	if err != nil {
		return Integration{}, err
	}
	httpClient := *c.http
	httpClient.Timeout = 0
	return call[Integration](ctx, &Client{http: &httpClient, tokenPath: c.tokenPath}, http.MethodPost, path+"/deliver", req, MaxDeliverTaskBytes)
}

// ResolveConflict returns the conflicts of a task's delivery to the team: it
// queues a task of the same workflow that resolves them and returns it.
// Repeating it returns that task, with Deduplicated set.
func (c *Client) ResolveConflict(ctx context.Context, id string, req ResolveConflictRequest) (Task, error) {
	path, err := resourcePath("tasks", id)
	if err != nil {
		return Task{}, err
	}
	return call[Task](ctx, c, http.MethodPost, path+"/resolve", req, MaxResolveConflictBytes)
}

// ListApprovals returns pending approvals.
func (c *Client) ListApprovals(ctx context.Context) (ApprovalList, error) {
	return call[ApprovalList](ctx, c, http.MethodGet, "/approvals", nil, 0)
}

// GetApproval returns an approval and its subject.
func (c *Client) GetApproval(ctx context.Context, id string) (Approval, error) {
	path, err := resourcePath("approvals", id)
	if err != nil {
		return Approval{}, err
	}
	return call[Approval](ctx, c, http.MethodGet, path, nil, 0)
}

// Decide submits an approve, reject, or request_changes decision for an
// approval. Requesting changes needs feedback and runs the reviewed step again.
func (c *Client) Decide(ctx context.Context, id string, req DecisionRequest) (Acceptance, error) {
	path, err := resourcePath("approvals", id)
	if err != nil {
		return Acceptance{}, err
	}
	return call[Acceptance](ctx, c, http.MethodPost, path, req, MaxDecideApprovalBytes)
}

// Shutdown asks the daemon to stop as it does on SIGTERM: running tasks are
// interrupted and their work is kept. The daemon answers first, so the socket
// can still answer for a moment after Shutdown returns.
func (c *Client) Shutdown(ctx context.Context) (Acceptance, error) {
	return call[Acceptance](ctx, c, http.MethodPost, "/shutdown", nil, 0)
}

// Pause stops the daemon from dispatching new work until Resume. Tasks
// already running finish. reason is optional and at most 200 bytes.
func (c *Client) Pause(ctx context.Context, reason string) (PauseResult, error) {
	path := "/pause"
	if reason != "" {
		path += "?reason=" + url.QueryEscape(reason)
	}
	return call[PauseResult](ctx, c, http.MethodPost, path, nil, 0)
}

// Resume unpauses the daemon after recovery.
func (c *Client) Resume(ctx context.Context) (ResumeResult, error) {
	return call[ResumeResult](ctx, c, http.MethodPost, "/resume", nil, 0)
}

// PauseAutonomy turns the autonomy kill switch on: no automatic approvals,
// coordinator wakes or trigger admissions until ResumeAutonomy. reason is
// optional and at most 200 bytes.
func (c *Client) PauseAutonomy(ctx context.Context, reason string) (AutonomyResult, error) {
	path := "/autonomy/pause"
	if reason != "" {
		path += "?reason=" + url.QueryEscape(reason)
	}
	return call[AutonomyResult](ctx, c, http.MethodPost, path, nil, 0)
}

// ResumeAutonomy turns the autonomy kill switch off.
func (c *Client) ResumeAutonomy(ctx context.Context) (AutonomyResult, error) {
	return call[AutonomyResult](ctx, c, http.MethodPost, "/autonomy/resume", nil, 0)
}

// Usage reports what attempts consumed over the last days days. Zero uses the
// daemon default of 7; the daemon allows at most 90.
func (c *Client) Usage(ctx context.Context, days int) (UsageReport, error) {
	return call[UsageReport](ctx, c, http.MethodGet, "/usage"+daysQuery(days), nil, 0)
}

// TeamWork reports what each member did in the tasks that ended in the last
// days days. Zero uses the daemon default of 30; the daemon allows at most 90.
func (c *Client) TeamWork(ctx context.Context, days int) (TeamWork, error) {
	return call[TeamWork](ctx, c, http.MethodGet, "/team/work"+daysQuery(days), nil, 0)
}

func daysQuery(days int) string {
	if days == 0 {
		return ""
	}
	return "?" + url.Values{"days": {strconv.Itoa(days)}}.Encode()
}

// StorageStats reports artifact disk usage under the daemon's state directory.
func (c *Client) StorageStats(ctx context.Context) (StorageStats, error) {
	return call[StorageStats](ctx, c, http.MethodGet, "/storage", nil, 0)
}

// PruneStorage removes eligible artifact files according to req.
func (c *Client) PruneStorage(ctx context.Context, req PruneRequest) (PruneResult, error) {
	return call[PruneResult](ctx, c, http.MethodPost, "/storage/prune", req, MaxPruneRequestBytes)
}

// Recovery inspects an interrupted task.
func (c *Client) Recovery(ctx context.Context, id string) (Recovery, error) {
	path, err := resourcePath("tasks", id)
	if err != nil {
		return Recovery{}, err
	}
	return call[Recovery](ctx, c, http.MethodGet, path+"/recovery", nil, 0)
}

// Recover applies discard, keep, or retry to an interrupted task.
func (c *Client) Recover(ctx context.Context, id, action string) (RecoveryResult, error) {
	path, err := resourcePath("tasks", id)
	if err != nil {
		return RecoveryResult{}, err
	}
	switch action {
	case "discard", "keep", "retry":
	default:
		return RecoveryResult{}, fmt.Errorf("unknown recovery action %q", action)
	}
	return call[RecoveryResult](ctx, c, http.MethodPost, path+"/recovery/"+action, nil, 0)
}

// ResumeForce resumes dispatch even if interrupted tasks remain unresolved.
func (c *Client) ResumeForce(ctx context.Context) (ResumeResult, error) {
	return call[ResumeResult](ctx, c, http.MethodPost, "/resume?force=true", nil, 0)
}

// Team returns the operator team roster derived from the active configuration.
func (c *Client) Team(ctx context.Context) (TeamResponse, error) {
	return call[TeamResponse](ctx, c, http.MethodGet, "/team", nil, 0)
}

// Workflows lists the workflows of the active configuration: what each one is
// for, what it asks for and what it gives back.
func (c *Client) Workflows(ctx context.Context) (WorkflowList, error) {
	return call[WorkflowList](ctx, c, http.MethodGet, "/workflows", nil, 0)
}

// TaskResult returns what a task gives back: its answer, the files that it
// changed, where its work is, and what its actions did.
func (c *Client) TaskResult(ctx context.Context, id string) (TaskResult, error) {
	path, err := resourcePath("tasks", id)
	if err != nil {
		return TaskResult{}, err
	}
	return call[TaskResult](ctx, c, http.MethodGet, path+"/result", nil, 0)
}

// Limits returns subscription usage read by the daemon from the provider CLIs.
func (c *Client) Limits(ctx context.Context, refresh bool) (LimitsReport, error) {
	path := "/limits"
	if refresh {
		path += "?refresh=1"
	}
	// Allow the daemon's full 12-second reading budget and HTTP overhead.
	httpClient := *c.http
	httpClient.Timeout = 15 * time.Second
	return call[LimitsReport](ctx, &Client{http: &httpClient, tokenPath: c.tokenPath}, http.MethodGet, path, nil, 0)
}

// Providers returns connection checks and active quota pauses.
func (c *Client) Providers(ctx context.Context, refresh bool) (ProviderReport, error) {
	path := "/providers"
	if refresh {
		path += "?refresh=1"
	}
	return call[ProviderReport](ctx, c, http.MethodGet, path, nil, 0)
}

// TaskReport returns the audit report of a task and the tasks it launched.
func (c *Client) TaskReport(ctx context.Context, id string) (TaskReport, error) {
	path, err := resourcePath("tasks", id)
	if err != nil {
		return TaskReport{}, err
	}
	return call[TaskReport](ctx, c, http.MethodGet, path+"/report", nil, 0)
}

// Models returns the CLI catalogs for a provider or for all real providers if
// provider is empty. Refresh bypasses cached readings.
func (c *Client) Models(ctx context.Context, provider string, refresh bool) (ModelsReport, error) {
	path := "/models"
	if provider != "" {
		var err error
		path, err = resourcePath("models", provider)
		if err != nil {
			return ModelsReport{}, err
		}
	}
	if refresh {
		path += "?refresh=1"
	}
	return call[ModelsReport](ctx, c, http.MethodGet, path, nil, 0)
}
