package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/client/guide"
)

// A snapshot holds current state. Event history is served by the feed.
type snapshot struct {
	Mode  string           `json:"mode"`
	At    time.Time        `json:"at"`
	Hub   client.HubStatus `json:"hub"`
	Tasks []task           `json:"tasks"`
	// Next is the oldest finished task in Tasks when older ones remain.
	Next      string                  `json:"next,omitempty"`
	Approvals []approval              `json:"approvals"`
	Workflows map[string]workflowForm `json:"workflows"`
}

// taskPage is one page of finished tasks older than a given task, plus every
// unfinished one.
type taskPage struct {
	Tasks []task `json:"tasks"`
	Next  string `json:"next,omitempty"`
}

type task struct {
	ID        string           `json:"id"`
	Seq       int64            `json:"seq"`
	Revision  string           `json:"revision"`
	Workflow  string           `json:"workflow"`
	Project   string           `json:"project"`
	Inputs    json.RawMessage  `json:"inputs"`
	Status    string           `json:"status"`
	Step      int              `json:"step"`
	AttemptID string           `json:"attempt_id,omitempty"`
	Reason    string           `json:"reason,omitempty"`
	ResumeAt  *time.Time       `json:"resume_at,omitempty"`
	Delivery  *client.Delivery `json:"delivery,omitempty"`
	// Integration is set on the detail of one task and, once delivered, in a list.
	Integration  *client.Integration `json:"integration,omitempty"`
	Steps        []client.TaskStep   `json:"steps,omitempty"`
	Deduplicated bool                `json:"deduplicated"`
	Handled      bool                `json:"handled"`
	// Superseded is true for a failure that a newer identical task replaced.
	Superseded bool `json:"superseded,omitempty"`
	// Decisions are the paths that the task took and Question the one that it
	// waits for a person to choose. Only the detail of one task has them.
	Decisions []client.TaskDecision `json:"decisions,omitempty"`
	Question  *client.TaskDecision  `json:"question,omitempty"`
	// AnswerNeeded is the question of an agent that the task waits on, also only
	// in the detail.
	AnswerNeeded *client.AgentQuestion `json:"answer_needed,omitempty"`
	// Source is who admitted the task (operator, agent, or recovery) and
	// ParentID the task that launched it, so the app can nest subtasks.
	Source     string   `json:"source,omitempty"`
	ParentID   string   `json:"parent_id,omitempty"`
	Resolves   string   `json:"resolves,omitempty"`
	ResolvedBy []string `json:"resolved_by,omitempty"`
	// BaseTask is the task whose delivered commit this one starts from.
	BaseTask string `json:"base_task,omitempty"`
	// Acceptance says what must be true for the work to be accepted.
	Acceptance string `json:"acceptance,omitempty"`
}

type approval struct {
	ID           string          `json:"id"`
	TaskID       string          `json:"task_id"`
	AttemptID    string          `json:"attempt_id"`
	Step         int             `json:"step"`
	Hash         string          `json:"hash"`
	Subject      json.RawMessage `json:"subject"`
	State        string          `json:"state"`
	ExpiresAt    time.Time       `json:"expires_at"`
	Revisions    int             `json:"revisions,omitempty"`
	MaxRevisions int             `json:"max_revisions,omitempty"`
	Feedback     string          `json:"feedback,omitempty"`
	// Verdict and Findings are the reviewer's, from the reviewed handoffs.
	Verdict  string `json:"verdict,omitempty"`
	Findings string `json:"findings,omitempty"`
	// Risk is why the risk gate left the approval to a person.
	Risk *client.ApprovalRisk `json:"risk,omitempty"`
	// Action is what approving carries out, or nil when the task only goes on.
	Action *client.ApprovalAction `json:"action,omitempty"`
}

type approvalDecision struct {
	ID      string `json:"-"`
	Approve bool   `json:"approve"`
	Hash    string `json:"hash"`
	Reason  string `json:"reason,omitempty"`
	// Answer is empty to approve the action, skip to go on without it, or done
	// when it already happened. Data and ConfirmProtected go with the first.
	Answer           client.Decision `json:"answer,omitempty"`
	Data             json.RawMessage `json:"data,omitempty"`
	ConfirmProtected string          `json:"confirm_protected,omitempty"`
}

type requestChangesInput struct {
	Hash     string `json:"hash"`
	Feedback string `json:"feedback"`
}

type apiError struct {
	Changes []string `json:"changes,omitempty"`
	Stops   []string `json:"stops,omitempty"`
	Code    string   `json:"code"`
	Message string   `json:"message"`
	Path    string   `json:"path,omitempty"`
	Command string   `json:"command,omitempty"`
	Log     string   `json:"log,omitempty"`
	status  int
}

func (e *apiError) Error() string {
	return e.Code + ": " + e.Message
}

type configView struct {
	Revision string          `json:"revision"`
	Config   json.RawMessage `json:"config"`
}

type backend interface {
	Config(context.Context) (configView, error)
	PublishConfig(context.Context, client.PublishConfigRequest) (configView, error)
	Snapshot(context.Context) (snapshot, error)
	// OlderTasks returns the finished tasks older than before.
	OlderTasks(ctx context.Context, before string) (taskPage, error)
	Feed(context.Context, int64) (client.EventsPage, error)
	Task(context.Context, string) (task, error)
	Submit(context.Context, client.SubmitTaskRequest) (task, error)
	Approval(context.Context, string) (approvalDetail, error)
	TaskCheck(context.Context, string) (checkResult, error)
	CheckoutCommand(context.Context, string) (string, error)
	DecideApproval(context.Context, approvalDecision) error
	RequestChanges(context.Context, string, string, string) error
	CancelTask(context.Context, string) error
	RepinTask(context.Context, string) error
	// ChoosePath takes a path at the decision that a task waits on.
	ChoosePath(ctx context.Context, id string, req client.ChoosePathRequest) error
	// AnswerTask answers the question of an agent that a task waits on.
	AnswerTask(ctx context.Context, id string, req client.AnswerTaskRequest) error
	// DecideStart approves or rejects the start of a task that waits for it.
	DecideStart(ctx context.Context, id string, req client.StartDecisionRequest) error
	SetStartApproval(ctx context.Context, on bool) error
	// TryDecision gives the path that a decision takes for some values, without a task.
	TryDecision(ctx context.Context, req client.TryDecisionRequest) (client.TaskDecision, error)
	ResolveConflict(ctx context.Context, id string, req client.ResolveConflictRequest) (task, error)
	DeliverTask(ctx context.Context, id string, req client.DeliverTaskRequest) (client.Integration, error)
	CancelTree(context.Context, string) ([]string, error)
	PauseHub(context.Context, string) error
	ResumeHub(context.Context) error
	ResumeForce(context.Context) error
	HandleTask(ctx context.Context, id, note string) error
	RetryTask(ctx context.Context, id string) (task, error)
	PauseAutonomy(context.Context, string) error
	ResumeAutonomy(context.Context) error
	Recovery(context.Context, string) (client.Recovery, error)
	Recover(context.Context, string, string) (client.RecoveryResult, error)
	Usage(context.Context, int) (client.UsageReport, error)
	TeamWork(context.Context, int) (client.TeamWork, error)
	Limits(ctx context.Context, refresh bool) (client.LimitsReport, error)
	Models(ctx context.Context, provider string, refresh bool) (client.ModelsReport, error)
	Providers(ctx context.Context, refresh bool) (client.ProviderReport, error)
	Team(context.Context) (teamView, error)
	Triggers(context.Context) ([]triggerView, error)
	SetTriggerPaused(ctx context.Context, id string, paused bool) error
	SetTriggerPassword(ctx context.Context, id, password string) error
	StartTrigger(ctx context.Context, id string, req client.StartTriggerRequest) (task, error)
	Webhooks(ctx context.Context) (client.Webhooks, error)
	CreateWebhookKey(ctx context.Context, id string) (client.WebhookKey, error)
	TryTrigger(ctx context.Context, req client.TryTriggerRequest) (client.TriggerTrial, error)
	TryTool(ctx context.Context, req client.TryToolRequest) (client.ToolTrial, error)
	Functions(ctx context.Context) (client.FunctionList, error)
	SaveFunction(ctx context.Context, name string, draft client.FunctionDraft) (client.Function, error)
	DiscardFunction(ctx context.Context, name string) error
	CheckFunction(ctx context.Context, name string) (client.FunctionCheck, error)
	TryFunction(ctx context.Context, name string, input json.RawMessage) (client.FunctionOutcome, error)
	PublishFunction(ctx context.Context, name string, confirm bool) (client.Revision, error)
	InstallLanguage(ctx context.Context, name string) error
	Secrets(ctx context.Context) (client.SecretList, error)
	SetSecret(ctx context.Context, name, value string) error
	FireTrigger(ctx context.Context, id string) (task, error)
	TaskReport(context.Context, string) (client.TaskReport, error)
	TaskWork(context.Context, string) (workView, error)
	TaskEvents(context.Context, string) ([]client.Event, error)
	Inbox(context.Context) (client.Inbox, error)
}

// Native is what only the system can do for the window. A nil function is not available.
type Native struct {
	CopyText func(string) bool
	// ChooseFolders shows the folder dialog. It returns no path when the person cancels.
	ChooseFolders func() ([]string, error)
	// ChooseFile asks where to save a file with a suggested name. It returns "" when the person cancels.
	ChooseFile func(name string) (string, error)
	// Install says where GoWorkerAI is on this computer, for the guide that agents get.
	Install func() guide.Install
}

// NewAssetHandler returns the HTTP handler serving the desktop assets and JSON API.
func NewAssetHandler(assets http.Handler, data backend, native Native) http.Handler {
	mux := http.NewServeMux()
	handleProjects(mux, native.ChooseFolders)
	handleClone(mux)
	handleFiles(mux, native.ChooseFile)
	handleGuide(mux, native)
	handleConfig(mux, data)
	handleTaskViews(mux, data, native.CopyText)
	handleApprovals(mux, data)
	handleReports(mux, data)
	handleTriggers(mux, data)
	handleTools(mux, data)
	handleTaskActions(mux, data)
	handleHub(mux, data)
	mux.Handle("/", assets)
	return mux
}

// OwnPageOnly refuses the changes that the page of another site asks for, and keeps this one
// out of its frames. A build for the browser needs it: any site that the person visits can send
// requests to this computer, and the handler acts with the rights of the operator.
func OwnPageOnly(next http.Handler) http.Handler {
	protection := http.NewCrossOriginProtection()
	protection.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusForbidden, apiError{Code: "FORBIDDEN_ORIGIN", Message: "only the page of GoWorkerAI can do this"})
	}))
	own := protection.Handler(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Frame-Options", "DENY")
		own.ServeHTTP(w, r)
	})
}

// handleConfig registers the routes that read and publish the configuration.
func handleConfig(mux *http.ServeMux, data backend) {
	mux.HandleFunc("GET /config", func(w http.ResponseWriter, r *http.Request) {
		v, err := data.Config(r.Context())
		writeResult(w, v, err)
	})
	mux.HandleFunc("POST /config", func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, client.MaxPublishConfigBytes)
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		var req client.PublishConfigRequest
		err := dec.Decode(&req)
		if err == nil {
			var extra any
			err = dec.Decode(&extra)
			if errors.Is(err, io.EOF) {
				err = nil
			} else if err == nil {
				err = errors.New("expected a single JSON request")
			}
		}
		if err != nil {
			if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
				writeJSON(w, http.StatusRequestEntityTooLarge, apiError{Code: "TOO_LARGE", Message: err.Error()})
			} else {
				writeJSON(w, http.StatusBadRequest, apiError{Code: "BAD_REQUEST", Message: err.Error()})
			}
			return
		}
		raw := bytes.TrimSpace(req.Config)
		if len(raw) == 0 || raw[0] != '{' {
			writeJSON(w, http.StatusBadRequest, apiError{Code: "BAD_REQUEST", Message: "config must be an object"})
			return
		}
		v, err := data.PublishConfig(r.Context(), req)
		writeResult(w, v, err)
	})
	mux.HandleFunc("/config", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	})
}

// handleTaskViews registers the routes that list, launch and describe tasks.
func handleTaskViews(mux *http.ServeMux, data backend, copyText func(string) bool) {
	mux.HandleFunc("GET /snapshot.json", func(w http.ResponseWriter, r *http.Request) {
		view, err := data.Snapshot(r.Context())
		if err != nil {
			writeResult(w, nil, err)
			return
		}
		writeJSON(w, http.StatusOK, view)
	})
	mux.HandleFunc("GET /tasks", func(w http.ResponseWriter, r *http.Request) {
		page, err := data.OlderTasks(r.Context(), r.URL.Query().Get("before"))
		writeResult(w, page, err)
	})
	mux.HandleFunc("/snapshot.json", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	})
	mux.HandleFunc("GET /api/feed", func(w http.ResponseWriter, r *http.Request) {
		after, err := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
		if err != nil || after < 0 {
			writeResult(w, nil, &apiError{status: http.StatusBadRequest, Code: "INVALID_REQUEST", Message: "after must be a nonnegative sequence"})
			return
		}
		page, err := data.Feed(r.Context(), after)
		writeResult(w, page, err)
	})
	mux.HandleFunc("POST /tasks", func(w http.ResponseWriter, r *http.Request) {
		var request client.SubmitTaskRequest
		if !decodeJSON(w, r, &request, client.MaxSubmitTaskBytes) {
			return
		}
		value, err := data.Submit(r.Context(), request)
		writeResult(w, value, err)
	})
	mux.HandleFunc("GET /tasks/{id}", func(w http.ResponseWriter, r *http.Request) {
		value, err := data.Task(r.Context(), r.PathValue("id"))
		writeResult(w, value, err)
	})
	mux.HandleFunc("GET /approvals/{id}", func(w http.ResponseWriter, r *http.Request) {
		detail, err := data.Approval(r.Context(), r.PathValue("id"))
		writeResult(w, detail, err)
	})
	mux.HandleFunc("GET /tasks/{id}/report", func(w http.ResponseWriter, r *http.Request) {
		report, err := data.TaskReport(r.Context(), r.PathValue("id"))
		writeResult(w, report, err)
	})
	mux.HandleFunc("GET /tasks/{id}/work", func(w http.ResponseWriter, r *http.Request) {
		work, err := data.TaskWork(r.Context(), r.PathValue("id"))
		writeResult(w, work, err)
	})
	mux.HandleFunc("GET /tasks/{id}/events", func(w http.ResponseWriter, r *http.Request) {
		events, err := data.TaskEvents(r.Context(), r.PathValue("id"))
		writeResult(w, events, err)
	})
	mux.HandleFunc("GET /inbox", func(w http.ResponseWriter, r *http.Request) {
		inbox, err := data.Inbox(r.Context())
		writeResult(w, inbox, err)
	})
	mux.HandleFunc("GET /tasks/{id}/check", func(w http.ResponseWriter, r *http.Request) {
		check, err := data.TaskCheck(r.Context(), r.PathValue("id"))
		writeResult(w, check, err)
	})
	mux.HandleFunc("POST /tasks/{id}/copy-checkout", func(w http.ResponseWriter, r *http.Request) {
		command, err := data.CheckoutCommand(r.Context(), r.PathValue("id"))
		if err == nil && (copyText == nil || !copyText(command)) {
			err = &apiError{status: http.StatusInternalServerError, Code: "CLIPBOARD_UNAVAILABLE", Message: "could not copy the checkout command"}
		}
		writeResult(w, map[string]bool{"copied": err == nil}, err)
	})
}

// handleApprovals registers the routes that decide an approval or recover a task.
func handleApprovals(mux *http.ServeMux, data backend) {
	mux.HandleFunc("POST /approvals/{id}", func(w http.ResponseWriter, r *http.Request) {
		var decision approvalDecision
		if !decodeJSON(w, r, &decision, client.MaxDecideApprovalBytes) {
			return
		}
		decision.ID = r.PathValue("id")
		err := data.DecideApproval(r.Context(), decision)
		writeResult(w, map[string]bool{"accepted": err == nil}, err)
	})
	mux.HandleFunc("POST /approvals/{id}/request-changes", func(w http.ResponseWriter, r *http.Request) {
		var req requestChangesInput
		if !decodeJSON(w, r, &req, 32<<10) {
			return
		}
		err := data.RequestChanges(r.Context(), r.PathValue("id"), req.Hash, req.Feedback)
		writeResult(w, map[string]bool{"accepted": err == nil}, err)
	})
	mux.HandleFunc("GET /tasks/{id}/recovery", func(w http.ResponseWriter, r *http.Request) {
		rec, err := data.Recovery(r.Context(), r.PathValue("id"))
		writeResult(w, rec, err)
	})
	mux.HandleFunc("POST /tasks/{id}/recovery/{action}", func(w http.ResponseWriter, r *http.Request) {
		res, err := data.Recover(r.Context(), r.PathValue("id"), r.PathValue("action"))
		writeResult(w, res, err)
	})
}

// queryDays reads the optional days parameter. Zero means the daemon default.
func queryDays(r *http.Request) (int, error) {
	raw := r.URL.Query().Get("days")
	if raw == "" {
		return 0, nil
	}
	days, err := strconv.Atoi(raw)
	if err != nil || days < 0 || days > 90 {
		return 0, &apiError{status: http.StatusBadRequest, Code: "INVALID_REQUEST", Message: "days must be between 0 and 90"}
	}
	return days, nil
}

// handleReports registers the routes about usage, providers and the team.
func handleReports(mux *http.ServeMux, data backend) {
	mux.HandleFunc("GET /usage", func(w http.ResponseWriter, r *http.Request) {
		days, err := queryDays(r)
		if err != nil {
			writeResult(w, nil, err)
			return
		}
		report, err := data.Usage(r.Context(), days)
		writeResult(w, report, err)
	})
	mux.HandleFunc("GET /team/work", func(w http.ResponseWriter, r *http.Request) {
		days, err := queryDays(r)
		if err != nil {
			writeResult(w, nil, err)
			return
		}
		work, err := data.TeamWork(r.Context(), days)
		writeResult(w, work, err)
	})
	mux.HandleFunc("GET /limits", func(w http.ResponseWriter, r *http.Request) {
		report, err := data.Limits(r.Context(), r.URL.Query().Get("refresh") == "1")
		writeResult(w, report, err)
	})
	mux.HandleFunc("GET /models/{provider}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		report, err := data.Models(r.Context(), r.PathValue("provider"), r.URL.Query().Get("refresh") == "1")
		writeResult(w, report, err)
	})
	mux.HandleFunc("GET /providers", func(w http.ResponseWriter, r *http.Request) {
		report, err := data.Providers(r.Context(), r.URL.Query().Get("refresh") == "1")
		writeResult(w, report, err)
	})
	mux.HandleFunc("GET /team", func(w http.ResponseWriter, r *http.Request) {
		view, err := data.Team(r.Context())
		writeResult(w, view, err)
	})
}

// handleTools registers the routes that connect what the team uses outside the project.
func handleTools(mux *http.ServeMux, data backend) {
	mux.HandleFunc("POST /tools/try", func(w http.ResponseWriter, r *http.Request) {
		var req client.TryToolRequest
		if !decodeJSON(w, r, &req, client.MaxTryToolBytes) {
			return
		}
		trial, err := data.TryTool(r.Context(), req)
		writeResult(w, trial, err)
	})
	mux.HandleFunc("GET /functions", func(w http.ResponseWriter, r *http.Request) {
		list, err := data.Functions(r.Context())
		writeResult(w, list, err)
	})
	mux.HandleFunc("POST /functions/{name}", func(w http.ResponseWriter, r *http.Request) {
		var draft client.FunctionDraft
		if !decodeJSON(w, r, &draft, client.MaxFunctionBytes) {
			return
		}
		f, err := data.SaveFunction(r.Context(), r.PathValue("name"), draft)
		writeResult(w, f, err)
	})
	mux.HandleFunc("POST /functions/{name}/discard", func(w http.ResponseWriter, r *http.Request) {
		err := data.DiscardFunction(r.Context(), r.PathValue("name"))
		writeResult(w, map[string]bool{"accepted": err == nil}, err)
	})
	mux.HandleFunc("POST /functions/{name}/check", func(w http.ResponseWriter, r *http.Request) {
		check, err := data.CheckFunction(r.Context(), r.PathValue("name"))
		writeResult(w, check, err)
	})
	mux.HandleFunc("POST /functions/{name}/try", func(w http.ResponseWriter, r *http.Request) {
		var req client.TryFunctionRequest
		if !decodeJSON(w, r, &req, client.MaxFunctionBytes) {
			return
		}
		outcome, err := data.TryFunction(r.Context(), r.PathValue("name"), req.Input)
		writeResult(w, outcome, err)
	})
	mux.HandleFunc("POST /functions/{name}/publish", func(w http.ResponseWriter, r *http.Request) {
		var req client.PublishFunctionRequest
		if !decodeJSON(w, r, &req, client.MaxFunctionBytes) {
			return
		}
		revision, err := data.PublishFunction(r.Context(), r.PathValue("name"), req.Confirm)
		writeResult(w, revision, err)
	})
	mux.HandleFunc("POST /languages/{name}/install", func(w http.ResponseWriter, r *http.Request) {
		err := data.InstallLanguage(r.Context(), r.PathValue("name"))
		writeResult(w, map[string]bool{"accepted": err == nil}, err)
	})
	mux.HandleFunc("GET /secrets", func(w http.ResponseWriter, r *http.Request) {
		list, err := data.Secrets(r.Context())
		writeResult(w, list, err)
	})
	mux.HandleFunc("POST /secrets/{name}", func(w http.ResponseWriter, r *http.Request) {
		var req client.SecretRequest
		if !decodeJSON(w, r, &req, client.MaxSecretBytes) {
			return
		}
		err := data.SetSecret(r.Context(), r.PathValue("name"), req.Value)
		writeResult(w, map[string]bool{"accepted": err == nil}, err)
	})
}

// handleTriggers registers the routes of the triggers and their webhooks.
func handleTriggers(mux *http.ServeMux, data backend) {
	mux.HandleFunc("GET /triggers", func(w http.ResponseWriter, r *http.Request) {
		list, err := data.Triggers(r.Context())
		writeResult(w, list, err)
	})
	mux.HandleFunc("POST /triggers/try", func(w http.ResponseWriter, r *http.Request) {
		var req client.TryTriggerRequest
		if !decodeJSON(w, r, &req, client.MaxTryTriggerBytes) {
			return
		}
		trial, err := data.TryTrigger(r.Context(), req)
		writeResult(w, trial, err)
	})
	mux.HandleFunc("POST /triggers/{id}/pause", func(w http.ResponseWriter, r *http.Request) {
		err := data.SetTriggerPaused(r.Context(), r.PathValue("id"), true)
		writeResult(w, map[string]bool{"accepted": err == nil}, err)
	})
	mux.HandleFunc("POST /triggers/{id}/resume", func(w http.ResponseWriter, r *http.Request) {
		err := data.SetTriggerPaused(r.Context(), r.PathValue("id"), false)
		writeResult(w, map[string]bool{"accepted": err == nil}, err)
	})
	mux.HandleFunc("POST /triggers/{id}/password", func(w http.ResponseWriter, r *http.Request) {
		var req client.TriggerPasswordRequest
		if !decodeJSON(w, r, &req, client.MaxTriggerPasswordBytes) {
			return
		}
		err := data.SetTriggerPassword(r.Context(), r.PathValue("id"), req.Password)
		writeResult(w, map[string]bool{"accepted": err == nil}, err)
	})
	mux.HandleFunc("GET /webhooks", func(w http.ResponseWriter, r *http.Request) {
		status, err := data.Webhooks(r.Context())
		writeResult(w, status, err)
	})
	mux.HandleFunc("POST /triggers/{id}/key", func(w http.ResponseWriter, r *http.Request) {
		key, err := data.CreateWebhookKey(r.Context(), r.PathValue("id"))
		writeResult(w, key, err)
	})
	mux.HandleFunc("POST /triggers/{id}/start", func(w http.ResponseWriter, r *http.Request) {
		var req client.StartTriggerRequest
		if !decodeJSON(w, r, &req, client.MaxStartTriggerBytes) {
			return
		}
		t, err := data.StartTrigger(r.Context(), r.PathValue("id"), req)
		writeResult(w, t, err)
	})
	mux.HandleFunc("POST /triggers/{id}/fire", func(w http.ResponseWriter, r *http.Request) {
		t, err := data.FireTrigger(r.Context(), r.PathValue("id"))
		writeResult(w, t, err)
	})
}

// handleTaskActions registers the routes that change a task.
func handleTaskActions(mux *http.ServeMux, data backend) {
	mux.HandleFunc("POST /tasks/{id}/cancel", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("tree") == "true" {
			cancelled, err := data.CancelTree(r.Context(), r.PathValue("id"))
			writeResult(w, map[string]any{"accepted": err == nil, "cancelled": cancelled}, err)
			return
		}
		err := data.CancelTask(r.Context(), r.PathValue("id"))
		writeResult(w, map[string]bool{"accepted": err == nil}, err)
	})
	mux.HandleFunc("POST /tasks/{id}/repin", func(w http.ResponseWriter, r *http.Request) {
		err := data.RepinTask(r.Context(), r.PathValue("id"))
		writeResult(w, map[string]bool{"accepted": err == nil}, err)
	})
	mux.HandleFunc("POST /tasks/{id}/path", func(w http.ResponseWriter, r *http.Request) {
		var req client.ChoosePathRequest
		if !decodeJSON(w, r, &req, client.MaxChoosePathBytes) {
			return
		}
		err := data.ChoosePath(r.Context(), r.PathValue("id"), req)
		writeResult(w, map[string]bool{"accepted": err == nil}, err)
	})
	mux.HandleFunc("POST /tasks/{id}/answer", func(w http.ResponseWriter, r *http.Request) {
		var req client.AnswerTaskRequest
		if !decodeJSON(w, r, &req, client.MaxAnswerTaskBytes) {
			return
		}
		err := data.AnswerTask(r.Context(), r.PathValue("id"), req)
		writeResult(w, map[string]bool{"accepted": err == nil}, err)
	})
	mux.HandleFunc("POST /tasks/{id}/start", func(w http.ResponseWriter, r *http.Request) {
		var req client.StartDecisionRequest
		if !decodeJSON(w, r, &req, client.MaxStartDecisionBytes) {
			return
		}
		err := data.DecideStart(r.Context(), r.PathValue("id"), req)
		writeResult(w, map[string]bool{"accepted": err == nil}, err)
	})
	mux.HandleFunc("POST /decisions/try", func(w http.ResponseWriter, r *http.Request) {
		var req client.TryDecisionRequest
		if !decodeJSON(w, r, &req, client.MaxTryDecisionBytes) {
			return
		}
		value, err := data.TryDecision(r.Context(), req)
		writeResult(w, value, err)
	})
	mux.HandleFunc("POST /tasks/{id}/resolve", func(w http.ResponseWriter, r *http.Request) {
		var req client.ResolveConflictRequest
		if !decodeJSON(w, r, &req, client.MaxResolveConflictBytes) {
			return
		}
		value, err := data.ResolveConflict(r.Context(), r.PathValue("id"), req)
		writeResult(w, value, err)
	})
	mux.HandleFunc("POST /tasks/{id}/deliver", func(w http.ResponseWriter, r *http.Request) {
		var req client.DeliverTaskRequest
		if !decodeJSON(w, r, &req, client.MaxDeliverTaskBytes) {
			return
		}
		value, err := data.DeliverTask(r.Context(), r.PathValue("id"), req)
		writeResult(w, value, err)
	})
	mux.HandleFunc("POST /tasks/{id}/handle", func(w http.ResponseWriter, r *http.Request) {
		var req client.HandleTaskRequest
		if !decodeJSON(w, r, &req, client.MaxHandleTaskBytes) {
			return
		}
		err := data.HandleTask(r.Context(), r.PathValue("id"), req.Note)
		writeResult(w, map[string]bool{"accepted": err == nil}, err)
	})
	mux.HandleFunc("POST /tasks/{id}/retry", func(w http.ResponseWriter, r *http.Request) {
		value, err := data.RetryTask(r.Context(), r.PathValue("id"))
		writeResult(w, value, err)
	})
}

// handleHub registers the routes that pause and resume work.
func handleHub(mux *http.ServeMux, data backend) {
	mux.HandleFunc("POST /start-approval", func(w http.ResponseWriter, r *http.Request) {
		var req client.StartApproval
		if !decodeJSON(w, r, &req, client.MaxStartDecisionBytes) {
			return
		}
		writeResult(w, req, data.SetStartApproval(r.Context(), req.On))
	})
	mux.HandleFunc("POST /autonomy/pause", func(w http.ResponseWriter, r *http.Request) {
		err := data.PauseAutonomy(r.Context(), r.URL.Query().Get("reason"))
		writeResult(w, map[string]bool{"paused": err == nil}, err)
	})
	mux.HandleFunc("POST /autonomy/resume", func(w http.ResponseWriter, r *http.Request) {
		err := data.ResumeAutonomy(r.Context())
		writeResult(w, map[string]bool{"resumed": err == nil}, err)
	})
	mux.HandleFunc("POST /pause", func(w http.ResponseWriter, r *http.Request) {
		err := data.PauseHub(r.Context(), r.URL.Query().Get("reason"))
		writeResult(w, map[string]bool{"paused": err == nil}, err)
	})
	mux.HandleFunc("POST /resume", func(w http.ResponseWriter, r *http.Request) {
		var err error
		if r.URL.Query().Get("force") == "true" {
			err = data.ResumeForce(r.Context())
		} else {
			err = data.ResumeHub(r.Context())
		}
		writeResult(w, map[string]bool{"resumed": err == nil}, err)
	})
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any, limit int64) bool {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	err := dec.Decode(dst)
	if err == nil {
		if err = dec.Decode(new(any)); errors.Is(err, io.EOF) {
			return true
		}
		err = errors.New("expected a single JSON request")
	}
	writeJSON(w, http.StatusBadRequest, apiError{Code: "INVALID_REQUEST", Message: err.Error()})
	return false
}

func writeResult(w http.ResponseWriter, value any, err error) {
	if err == nil {
		writeJSON(w, http.StatusOK, value)
		return
	}
	if apiErr, ok := errors.AsType[*apiError](err); ok {
		status := apiErr.status
		if status == 0 {
			status = http.StatusInternalServerError
		}
		writeJSON(w, status, apiErr)
		return
	}
	writeJSON(w, http.StatusInternalServerError, apiError{Code: "INTERNAL", Message: err.Error()})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	body, err := json.Marshal(value)
	if err != nil {
		http.Error(w, "invalid json", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}
