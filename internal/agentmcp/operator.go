package agentmcp

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

const (
	operatorServerName   = "goworker-operator"
	operatorReasonLimit  = 300
	operatorEvidenceCap  = 4 << 10
	operatorResultText   = 48 << 10
	operatorDiffText     = 48 << 10
	operatorFeedbackCap  = 8 << 10
	operatorListDefault  = 20
	operatorListMax      = 100
	operatorWaitDefault  = 120
	operatorWaitMax      = 600
	operatorEventsInTask = 10
	operatorUsageMaxDays = 90
	operatorLogTail      = 16 << 10
)

// operatorHumanOnly lists the actions an external coordinator never gets.
var operatorHumanOnly = []string{
	"approve", "reject", "choose", "task_choose", "deliver", "task_deliver", "resolve", "task_resolve", "cancel", "config_apply", "pause", "resume", "autonomy_pause", "autonomy_resume", "recover", "storage_prune", "service", "token_create", "token_revoke",
}

type operatorTool struct {
	def mcpToolDef
	run func(ctx context.Context, c *client.Client, args json.RawMessage) (any, error)
}

// RunOperator serves the operator MCP over stdio, backed by the daemon API.
// It sends instructions to the client when it initializes. It refuses to
// start inside an agent step.
func RunOperator(ctx context.Context, c *client.Client, instructions string, in io.Reader, out io.Writer) error {
	if os.Getenv("GOWORKER_AGENT_TOKEN_FILE") != "" {
		return usage("operator MCP is not available inside agent steps")
	}
	return serve(ctx, in, out, func(ctx context.Context, req mcpRequest) mcpResponse {
		return handleOperator(ctx, c, instructions, req)
	})
}

func handleOperator(ctx context.Context, c *client.Client, instructions string, req mcpRequest) mcpResponse {
	resp := mcpResponse{JSONRPC: "2.0", ID: req.ID}
	switch req.Method {
	case "initialize":
		resp.Result = map[string]any{
			"protocolVersion": agentMCPProtocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]string{"name": operatorServerName, "version": "1"},
			"instructions":    instructions,
		}
	case "tools/list":
		tools := operatorTools()
		defs := make([]mcpToolDef, len(tools))
		for i, t := range tools {
			defs[i] = t.def
		}
		resp.Result = map[string]any{"tools": defs}
	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil || params.Name == "" {
			resp.Result = mcpToolError("invalid tools/call parameters")
			return resp
		}
		resp.Result = callOperatorTool(ctx, c, params.Name, params.Arguments)
	default:
		resp.Error = &mcpRPCError{Code: -32601, Message: "method not found: " + req.Method}
	}
	return resp
}

func callOperatorTool(ctx context.Context, c *client.Client, name string, args json.RawMessage) any {
	if slices.Contains(operatorHumanOnly, strings.ReplaceAll(name, "-", "_")) {
		return mcpToolError(name + " is human-only: a person decides it with the goworker CLI or the desktop app")
	}
	for _, t := range operatorTools() {
		if t.def.Name != name {
			continue
		}
		if len(args) == 0 {
			args = json.RawMessage("{}")
		}
		value, err := t.run(ctx, c, args)
		if err != nil {
			return mcpToolError(err.Error())
		}
		text, err := json.Marshal(value)
		if err != nil {
			return mcpToolError(err.Error())
		}
		return map[string]any{
			"content": []map[string]string{{"type": "text", "text": string(text)}},
			"isError": false,
		}
	}
	return mcpToolError("unknown tool: " + name)
}

func objectSchema(required []string, props map[string]any) map[string]any {
	schema := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

func typed(kind, description string) map[string]any {
	return map[string]any{"type": kind, "description": description}
}

func operatorTools() []operatorTool {
	idSchema := objectSchema([]string{"id"}, map[string]any{"id": typed("string", "Task ID.")})
	return []operatorTool{
		{mcpToolDef{Name: "hub_status", Description: "Hub dispatch state and provider connection and quota state, without probing providers.", InputSchema: objectSchema(nil, map[string]any{})}, opHubStatus},
		{mcpToolDef{Name: "inbox", Description: "What needs the operator, in order: pending approvals, open failures, triggers that stopped working, paused tasks (reason says why: provider_limit, retry_window, login_required, config_changed, answer_needed, which task_answer resolves for your own tasks, or decision_needed and start_approval, which a person answers), tasks paused on a spent budget, coordinators out of wakes, and a paused autonomy first. Each item has next_actions, the exact goworker commands that resolve it.", InputSchema: objectSchema(nil, map[string]any{})}, func(ctx context.Context, c *client.Client, _ json.RawMessage) (any, error) {
			return c.Inbox(ctx)
		}},
		{mcpToolDef{Name: "next", Description: "The first inbox item, or null when nothing needs the operator.", InputSchema: objectSchema(nil, map[string]any{})}, opNext},
		{mcpToolDef{Name: "team", Description: "Team roster of the active configuration.", InputSchema: objectSchema(nil, map[string]any{})}, func(ctx context.Context, c *client.Client, _ json.RawMessage) (any, error) {
			return c.Team(ctx)
		}},
		{mcpToolDef{Name: "workflows_list", Description: "What this team can do. Start here. Each workflow has a description, the projects it works on, the inputs that task_submit takes, the fields it returns, whether it changes files, its actions outside, and whether a person has to approve.", InputSchema: objectSchema(nil, map[string]any{})}, func(ctx context.Context, c *client.Client, _ json.RawMessage) (any, error) {
			return c.Workflows(ctx)
		}},
		{mcpToolDef{Name: "triggers_list", Description: "List active triggers and their recent audit events.", InputSchema: objectSchema(nil, map[string]any{})}, func(ctx context.Context, c *client.Client, _ json.RawMessage) (any, error) {
			return c.ListTriggers(ctx)
		}},
		{mcpToolDef{Name: "trigger_run", Description: "Send a manual event to a fire trigger and return the admitted task.", InputSchema: objectSchema([]string{"id", "request_id"}, map[string]any{
			"id":         typed("string", "Fire trigger ID."),
			"request_id": typed("string", "Stable ID for retries of the same event."),
			"data":       typed("object", "Optional event data for input templates."),
		})}, opTriggerRun},
		{mcpToolDef{Name: "task_submit", Description: "Submit a task to a workflow of workflows_list. Returns the task JSON. Then call task_wait with until=attention, and task_result at the end.", InputSchema: objectSchema([]string{"workflow", "project"}, map[string]any{
			"workflow":   typed("string", "Workflow name."),
			"project":    typed("string", "Project ID."),
			"inputs":     typed("object", "Workflow inputs. Defaults to {}."),
			"key":        typed("string", "Optional idempotency key."),
			"base_task":  typed("string", "Optional ID of a succeeded task of the project to start from its delivered commit."),
			"acceptance": typed("string", "Optional acceptance criteria, one per line. The agents get them, and a reviewer checks each one."),
		})}, opTaskSubmit},
		{mcpToolDef{Name: "task_list", Description: "Recent tasks, newest first.", InputSchema: objectSchema(nil, map[string]any{
			"status": typed("string", "Only tasks with this status."),
			"limit":  typed("integer", "Maximum tasks, default 20, at most 100."),
		})}, opTaskList},
		{mcpToolDef{Name: "task_status", Description: "A task with per-step usage and its last 10 events.", InputSchema: idSchema}, opTaskStatus},
		{mcpToolDef{Name: "task_result", Description: "What a task gives back: its answer as data or text, the files it changed, the branch and commit, and what its actions did, such as the url of a pull request. Before the end it has what there is so far. Use task_report only to audit how the work was done.", InputSchema: idSchema}, opTaskResult},
		{mcpToolDef{Name: "task_answer", Description: "Answer the question that a task paused with answer_needed waits on, for a task that you submitted or one below it. The task goes on with the answer. If you do not know it, ask the person you work for; never make it up.", InputSchema: objectSchema([]string{"id", "number", "answer"}, map[string]any{
			"id":     typed("string", "ID of the task that asks, which is answer_task in task_wait."),
			"number": typed("integer", "Number of the question, from answer_needed."),
			"answer": typed("string", "The answer, at most 8 KiB."),
		})}, opTaskAnswer},
		{mcpToolDef{Name: "task_report", Description: "Audit report of a task and the tasks it launched: steps with member, wait, duration and tokens, checks, handoff excerpts, approvals, out-of-scope notes, and totals for the task and its tree.", InputSchema: idSchema}, opTaskReport},
		{mcpToolDef{Name: "task_diff", Description: "The change that a task made so far, as a Git patch, at most 48 KiB at a time. next_offset is set when there is more: pass it as offset to read on. An empty patch means that it changed no file.", InputSchema: objectSchema([]string{"id"}, map[string]any{
			"id":     typed("string", "Task ID."),
			"offset": typed("integer", "Where to start reading, default 0."),
		})}, opTaskDiff},
		{mcpToolDef{Name: "task_logs", Description: "The logs of a task, or with step the end of one log, at most 16 KiB cut at a line start, with truncated set when it was cut. Agent logs are the provider's raw JSON lines.", InputSchema: objectSchema([]string{"id"}, map[string]any{
			"id":     typed("string", "Task ID."),
			"step":   typed("string", "Step ID from the list. Omit it to list the logs."),
			"round":  typed("integer", "Round of the step, default the latest."),
			"repair": typed("integer", "Repair attempt, 0 for the original run, default the latest."),
			"tail":   typed("integer", "Bytes from the end, at most 16384."),
		})}, opTaskLogs},
		{mcpToolDef{Name: "task_wait", Description: "Wait until tasks end, or with until=attention also until one waits for a person (an approval, or a pause that needs one, of the task or of one it launched; a quota pause does not count) or for an answer. Returns each task's id, status, reason and next_actions, and the question in answer_needed when one waits for task_answer; on timeout it returns the current states with timed_out true.", InputSchema: objectSchema([]string{"ids"}, map[string]any{
			"ids":             map[string]any{"type": "array", "items": typed("string", "Task ID."), "description": "Tasks to wait for."},
			"until":           typed("string", "terminal (default) or attention."),
			"any":             typed("boolean", "End when one task meets the condition; default is every task."),
			"timeout_seconds": typed("integer", "Default 120, at most 600."),
		})}, opTaskWait},
		{mcpToolDef{Name: "task_resubmit", Description: "Submit a terminal task again under the current configuration.", InputSchema: idSchema}, opTaskResubmit},
		{mcpToolDef{Name: "task_repin", Description: "Move a task held because a step's authority changed, or paused by a usage limit, to the active configuration and queue it again, keeping its workspace and completed steps.", InputSchema: idSchema}, func(ctx context.Context, c *client.Client, raw json.RawMessage) (any, error) {
			id, err := requireID(raw)
			if err != nil {
				return nil, err
			}
			return c.RepinTask(ctx, id)
		}},
		{mcpToolDef{Name: "approvals_list", Description: "Approvals with their state and hash.", InputSchema: objectSchema(nil, map[string]any{})}, func(ctx context.Context, c *client.Client, _ json.RawMessage) (any, error) {
			return c.ListApprovals(ctx)
		}},
		{mcpToolDef{Name: "approval_show", Description: "An approval with its hash and the step evidence it covers (output and report, each cut at 4 KiB).", InputSchema: objectSchema([]string{"id"}, map[string]any{
			"id": typed("string", "Approval ID, or the ID of a task with a pending approval."),
		})}, opApprovalShow},
		{mcpToolDef{Name: "approval_request_changes", Description: "Ask for changes at an approval gate, by task or by approval id and hash. Approving or rejecting is human-only.", InputSchema: objectSchema([]string{"feedback"}, map[string]any{
			"task":     typed("string", "Task ID with a pending approval; its current hash is used. Use this or id and hash."),
			"id":       typed("string", "Approval ID."),
			"hash":     typed("string", "Full approval hash from approval_show."),
			"feedback": typed("string", "What to change, at most 8 KiB."),
		})}, opRequestChanges},
		{mcpToolDef{Name: "usage", Description: "Token and cost usage over the last days.", InputSchema: objectSchema(nil, map[string]any{
			"days": typed("integer", "1 to 90, default 7."),
		})}, opUsage},
	}
}

func decodeArgs(raw json.RawMessage, dst any) error {
	if err := json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("invalid arguments: %w", err)
	}
	return nil
}

func opHubStatus(ctx context.Context, c *client.Client, _ json.RawMessage) (any, error) {
	hubStatus, err := c.Hub(ctx)
	if err != nil {
		return nil, err
	}
	providers, err := c.Providers(ctx, false)
	if err != nil {
		return nil, err
	}
	return map[string]any{"hub": hubStatus, "providers": providers}, nil
}

func opTriggerRun(ctx context.Context, c *client.Client, raw json.RawMessage) (any, error) {
	var args struct {
		ID string `json:"id"`
		client.FireTriggerRequest
	}
	if err := decodeArgs(raw, &args); err != nil {
		return nil, err
	}
	if args.ID == "" || args.RequestID == "" {
		return nil, errors.New("id and request_id are required")
	}
	return c.FireTrigger(ctx, args.ID, args.FireTriggerRequest)
}

func opTaskSubmit(ctx context.Context, c *client.Client, raw json.RawMessage) (any, error) {
	var a struct {
		Workflow   string          `json:"workflow"`
		Project    string          `json:"project"`
		Inputs     json.RawMessage `json:"inputs"`
		Key        string          `json:"key"`
		BaseTask   string          `json:"base_task"`
		Acceptance string          `json:"acceptance"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	if a.Workflow == "" || a.Project == "" {
		return nil, errors.New("workflow and project are required")
	}
	return c.SubmitTask(ctx, client.SubmitTaskRequest{Workflow: a.Workflow, Project: a.Project, Inputs: a.Inputs, Key: a.Key, BaseTask: a.BaseTask, Acceptance: a.Acceptance})
}

type taskSummary struct {
	ID       string            `json:"id"`
	Workflow string            `json:"workflow"`
	Summary  string            `json:"summary,omitempty"`
	Status   client.TaskStatus `json:"status"`
	Step     int               `json:"step"`
	Reason   string            `json:"reason,omitempty"`
}

func opTaskList(ctx context.Context, c *client.Client, raw json.RawMessage) (any, error) {
	var a struct {
		Status string `json:"status"`
		Limit  int    `json:"limit"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	if a.Limit <= 0 {
		a.Limit = operatorListDefault
	}
	a.Limit = min(a.Limit, operatorListMax)
	// A page holds every unfinished task and the newest finished ones, so a
	// status filter may need older pages to find enough matches.
	var matches []client.Task
	seen := map[string]bool{}
	before := ""
	for len(matches) < a.Limit {
		page, err := c.ListTasks(ctx, client.ListTasksOptions{Limit: operatorListMax, Before: before})
		if err != nil {
			return nil, err
		}
		for _, t := range page.Tasks {
			if !seen[t.ID] && (a.Status == "" || string(t.Status) == a.Status) {
				matches = append(matches, t)
			}
			seen[t.ID] = true
		}
		if page.Next == "" {
			break
		}
		before = page.Next
	}
	slices.SortFunc(matches, func(x, y client.Task) int { return cmp.Compare(x.Seq, y.Seq) })
	out := make([]taskSummary, 0, a.Limit)
	for i := len(matches) - 1; i >= 0 && len(out) < a.Limit; i-- {
		t := matches[i]
		var in struct {
			Summary string `json:"summary"`
		}
		_ = json.Unmarshal(t.Inputs, &in)
		out = append(out, taskSummary{
			ID: t.ID, Workflow: t.Workflow, Summary: in.Summary, Status: t.Status,
			Step: t.Step, Reason: truncateText(t.Reason, operatorReasonLimit),
		})
	}
	return map[string]any{"tasks": out}, nil
}

func opTaskResult(ctx context.Context, c *client.Client, raw json.RawMessage) (any, error) {
	id, err := requireID(raw)
	if err != nil {
		return nil, err
	}
	result, err := c.TaskResult(ctx, id)
	if err == nil && len(result.Text) > operatorResultText {
		result.Text, result.TextTruncated = truncateText(result.Text, operatorResultText), true
	}
	return result, err
}

func opTaskAnswer(ctx context.Context, c *client.Client, raw json.RawMessage) (any, error) {
	var a struct {
		ID string `json:"id"`
		client.AnswerTaskRequest
	}
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	if a.ID == "" || a.Number < 1 || strings.TrimSpace(a.Answer) == "" {
		return nil, errors.New("id, number and answer are required")
	}
	return c.AnswerTask(ctx, a.ID, a.AnswerTaskRequest)
}

func opTaskReport(ctx context.Context, c *client.Client, raw json.RawMessage) (any, error) {
	id, err := requireID(raw)
	if err != nil {
		return nil, err
	}
	return c.TaskReport(ctx, id)
}

func opTaskDiff(ctx context.Context, c *client.Client, raw json.RawMessage) (any, error) {
	var a struct {
		ID     string `json:"id"`
		Offset int    `json:"offset"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	if a.ID == "" || a.Offset < 0 {
		return nil, errors.New("id is required, and offset must not be negative")
	}
	diff, err := c.TaskDiff(ctx, a.ID, "")
	if err != nil {
		return nil, err
	}
	part := struct {
		Step       string `json:"step"`
		Size       int    `json:"size"`
		Patch      string `json:"patch"`
		NextOffset int    `json:"next_offset,omitempty"`
	}{Step: diff.Step, Size: len(diff.Patch)}
	patch := diff.Patch[min(a.Offset, len(diff.Patch)):]
	if len(patch) > operatorDiffText {
		patch = patch[:operatorDiffText]
		// Whole lines, unless one line is longer than a part.
		if end := bytes.LastIndexByte(patch, '\n'); end >= 0 {
			patch = patch[:end+1]
		}
		part.NextOffset = a.Offset + len(patch)
	}
	part.Patch = string(patch)
	return part, nil
}

func opTaskLogs(ctx context.Context, c *client.Client, raw json.RawMessage) (any, error) {
	var a struct {
		ID     string `json:"id"`
		Step   string `json:"step"`
		Round  int    `json:"round"`
		Repair *int   `json:"repair"`
		Tail   int    `json:"tail"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	if a.ID == "" {
		return nil, errors.New("id is required")
	}
	if a.Step == "" {
		return c.TaskLogs(ctx, a.ID)
	}
	if a.Tail < 1 || a.Tail > operatorLogTail {
		a.Tail = operatorLogTail
	}
	return c.TaskLog(ctx, a.ID, client.TaskLogOptions{Step: a.Step, Round: a.Round, Repair: a.Repair, Tail: a.Tail})
}

func opTaskStatus(ctx context.Context, c *client.Client, raw json.RawMessage) (any, error) {
	id, err := requireID(raw)
	if err != nil {
		return nil, err
	}
	task, err := c.GetTask(ctx, id)
	if err != nil {
		return nil, err
	}
	list, err := c.TaskEvents(ctx, id)
	if err != nil {
		return nil, err
	}
	events := list.Events
	if len(events) > operatorEventsInTask {
		events = events[len(events)-operatorEventsInTask:]
	}
	return map[string]any{"task": task, "events": events}, nil
}

func opTaskWait(ctx context.Context, c *client.Client, raw json.RawMessage) (any, error) {
	var a struct {
		IDs     []string `json:"ids"`
		Until   string   `json:"until"`
		Any     bool     `json:"any"`
		Timeout int      `json:"timeout_seconds"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	if len(a.IDs) == 0 {
		return nil, errors.New("ids is required")
	}
	if a.Until == "" {
		a.Until = string(client.WaitTerminal)
	}
	if !client.WaitUntil(a.Until).Valid() {
		return nil, errors.New("until must be terminal or attention")
	}
	if a.Timeout <= 0 {
		a.Timeout = operatorWaitDefault
	}
	timeout := time.Duration(min(a.Timeout, operatorWaitMax)) * time.Second
	waits, timedOut, err := c.WaitTasks(ctx, a.IDs, client.WaitOptions{Until: client.WaitUntil(a.Until), Any: a.Any, Timeout: timeout})
	if err != nil {
		return nil, err
	}
	return map[string]any{"timed_out": timedOut, "tasks": waits}, nil
}

func opTaskResubmit(ctx context.Context, c *client.Client, raw json.RawMessage) (any, error) {
	id, err := requireID(raw)
	if err != nil {
		return nil, err
	}
	source, err := c.GetTask(ctx, id)
	if err != nil {
		return nil, err
	}
	switch source.Status {
	case client.TaskFailed, client.TaskCancelled, client.TaskInterrupted, client.TaskSucceeded, client.TaskRejected:
	default:
		return nil, fmt.Errorf("task %s is %s; resubmit requires a terminal task", source.ID, source.Status)
	}
	return c.SubmitTask(ctx, client.SubmitTaskRequest{Workflow: source.Workflow, Project: source.Project, Inputs: source.Inputs, BaseTask: source.BaseTask, Acceptance: source.Acceptance})
}

// taskIDPrefix starts the ID of every task, and of nothing else.
const taskIDPrefix = "t_"

func pendingApproval(ctx context.Context, c *client.Client, task string) (client.Approval, error) {
	pending, err := c.ListApprovals(ctx)
	if err != nil {
		return client.Approval{}, err
	}
	i := slices.IndexFunc(pending.Approvals, func(p client.Approval) bool { return p.TaskID == task })
	if i < 0 {
		return client.Approval{}, fmt.Errorf("task %s has no pending approval", task)
	}
	return pending.Approvals[i], nil
}

func opApprovalShow(ctx context.Context, c *client.Client, raw json.RawMessage) (any, error) {
	id, err := requireID(raw)
	if err != nil {
		return nil, err
	}
	var ap client.Approval
	if strings.HasPrefix(id, taskIDPrefix) {
		ap, err = pendingApproval(ctx, c, id)
	} else {
		ap, err = c.GetApproval(ctx, id)
	}
	if err != nil {
		return nil, err
	}
	var subject struct {
		Evidence []struct {
			Step   string `json:"step"`
			Report string `json:"report"`
			Output string `json:"output"`
		} `json:"evidence"`
	}
	if err := json.Unmarshal(ap.Subject, &subject); err != nil {
		return nil, errors.New("could not read the approval subject")
	}
	type evidence struct {
		Step   string `json:"step"`
		Output string `json:"output,omitempty"`
		Report string `json:"report,omitempty"`
	}
	ev := make([]evidence, 0, len(subject.Evidence))
	for _, e := range subject.Evidence {
		ev = append(ev, evidence{Step: e.Step, Output: truncateText(e.Output, operatorEvidenceCap), Report: truncateText(e.Report, operatorEvidenceCap)})
	}
	return map[string]any{
		"id": ap.ID, "task_id": ap.TaskID, "step": ap.Step, "hash": ap.Hash, "state": ap.State,
		"expires_at": ap.ExpiresAt, "revisions": ap.Revisions, "max_revisions": ap.MaxRevisions,
		"feedback": ap.Feedback, "evidence": ev,
	}, nil
}

func opNext(ctx context.Context, c *client.Client, _ json.RawMessage) (any, error) {
	inbox, err := c.Inbox(ctx)
	if err != nil || len(inbox.Items) == 0 {
		return nil, err
	}
	return inbox.Items[0], nil
}

func opRequestChanges(ctx context.Context, c *client.Client, raw json.RawMessage) (any, error) {
	var a struct {
		Task     string `json:"task"`
		ID       string `json:"id"`
		Hash     string `json:"hash"`
		Feedback string `json:"feedback"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	byTask := a.Task != ""
	if byTask == (a.ID != "" || a.Hash != "") || (!byTask && (a.ID == "" || a.Hash == "")) || strings.TrimSpace(a.Feedback) == "" {
		return nil, errors.New("feedback and either task or both id and hash are required")
	}
	if len(a.Feedback) > operatorFeedbackCap {
		return nil, fmt.Errorf("feedback exceeds %d bytes", operatorFeedbackCap)
	}
	if byTask {
		pending, err := pendingApproval(ctx, c, a.Task)
		if err != nil {
			return nil, err
		}
		a.ID, a.Hash = pending.ID, pending.Hash
	}
	return c.Decide(ctx, a.ID, client.DecisionRequest{Decision: client.DecisionRequestChanges, Hash: a.Hash, Feedback: a.Feedback})
}

func opUsage(ctx context.Context, c *client.Client, raw json.RawMessage) (any, error) {
	var a struct {
		Days int `json:"days"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	if a.Days < 0 || a.Days > operatorUsageMaxDays {
		return nil, fmt.Errorf("days must be between 1 and %d", operatorUsageMaxDays)
	}
	return c.Usage(ctx, a.Days)
}

func requireID(raw json.RawMessage) (string, error) {
	var a struct {
		ID string `json:"id"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return "", err
	}
	if a.ID == "" {
		return "", errors.New("id is required")
	}
	return a.ID, nil
}

// truncateText cuts s to at most limit bytes on a rune boundary.
func truncateText(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}
