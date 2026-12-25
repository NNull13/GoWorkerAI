package hub

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

const (
	// AgentTokenFile is the per-attempt token file name inside the task artifacts directory.
	AgentTokenFile = "agent.token"
	// AgentFollowUpLimit is the number of child tasks an agent task may submit
	// when the task.submit definition does not set max_children.
	AgentFollowUpLimit = workflows.DefaultMaxChildren
	// MaxAgentNoteBytes is the maximum UTF-8 size of an agent note payload.
	MaxAgentNoteBytes = 4 << 10
)

// ErrFollowUpLimit reports that a task has already submitted its allowed follow-up tasks.
var ErrFollowUpLimit = storage.ErrFollowUpLimit

// AgentSession identifies the live attempt and profile behind an agent bearer token.
type AgentSession struct {
	TaskID     string
	AttemptID  string
	Profile    string
	Project    string
	invocation *agentInvocation
}

// AgentTool describes a tool granted to an agent profile.
type AgentTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	InputSchema map[string]any `json:"input_schema,omitempty"`
}

// AgentHelpInfo summarizes the calling agent's identity, tools, and CLI commands.
type AgentHelpInfo struct {
	Member   string      `json:"member"`
	TaskID   string      `json:"task_id"`
	Tools    []AgentTool `json:"tools"`
	Commands []string    `json:"commands"`
}

type followUpRecord struct {
	ChildID string `json:"child_id"`
	Source  string `json:"source"`
}

type agentNoteRecord struct {
	Text string `json:"text"`
}

// AgentSession returns the live session matching token, or false when the token is unknown or revoked.
func (h *Hub) AgentSession(token string) (AgentSession, bool) {
	if h == nil || token == "" {
		return AgentSession{}, false
	}
	sum := sha256.Sum256([]byte(token))
	h.sessionsMu.Lock()
	defer h.sessionsMu.Unlock()
	return h.sessions[sum].liveSession()
}

func (h *Hub) startAgentSession(task tasks.Task, artifactsDir string, catalog workflows.Catalog) (hash [32]byte, tokenFile string, cleanup func(), err error) {
	if err := os.MkdirAll(artifactsDir, 0o700); err != nil {
		return hash, "", nil, fmt.Errorf("create agent artifacts dir: %w", err)
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return hash, "", nil, fmt.Errorf("generate agent token: %w", err)
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	hash = sha256.Sum256([]byte(token))
	tokenFile = filepath.Join(artifactsDir, AgentTokenFile)
	// Remove any leftover file from a previous crashed daemon before creating exclusively.
	if err := os.Remove(tokenFile); err != nil && !errors.Is(err, os.ErrNotExist) {
		return hash, "", nil, fmt.Errorf("remove stale agent token file: %w", err)
	}
	file, err := os.OpenFile(tokenFile, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return hash, "", nil, fmt.Errorf("create agent token file: %w", err)
	}
	if _, err := file.WriteString(token); err != nil {
		_ = file.Close()
		_ = os.Remove(tokenFile)
		return hash, "", nil, fmt.Errorf("write agent token file: %w", err)
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(tokenFile)
		return hash, "", nil, fmt.Errorf("close agent token file: %w", err)
	}
	active := &attemptBroker{
		session:   AgentSession{TaskID: task.ID, AttemptID: task.AttemptID, Project: task.Project},
		tokenFile: tokenFile,
		catalog:   catalog,
	}
	if h.newBroker != nil {
		active.broker = h.newBroker(catalog, brokerAuditor{store: h.db, task: task}, task)
	}
	h.sessionsMu.Lock()
	h.sessions[hash] = active
	h.brokers[task.AttemptID] = active
	h.sessionsMu.Unlock()
	cleanup = func() {
		h.sessionsMu.Lock()
		delete(h.sessions, hash)
		if h.brokers[task.AttemptID] == active {
			delete(h.brokers, task.AttemptID)
		}
		invocation := active.session.invocation
		h.sessionsMu.Unlock()
		invocation.drain()
		_ = os.Remove(tokenFile)
		if active.broker != nil {
			active.broker.Close(task.ID)
		}
	}
	return hash, tokenFile, cleanup, nil
}

type agentInvocation struct {
	ctx        context.Context
	cancel     context.CancelFunc
	operations sync.WaitGroup
}

func (i *agentInvocation) drain() {
	if i != nil {
		i.cancel()
		i.operations.Wait()
	}
}

// bindAgentProfile is owned by the worker. Revocation prevents further leases
// before cancellation and draining begin, including for repeated profile names.
func (h *Hub) bindAgentProfile(ctx context.Context, task tasks.Task, profile string) func() {
	h.sessionsMu.Lock()
	active := h.brokers[task.AttemptID]
	if active == nil || active.session.TaskID != task.ID {
		h.sessionsMu.Unlock()
		return func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	invocation := &agentInvocation{ctx: ctx, cancel: cancel}
	active.session.Profile = profile
	active.session.invocation = invocation
	h.sessionsMu.Unlock()
	return func() {
		h.sessionsMu.Lock()
		active.session.Profile = ""
		active.session.invocation = nil
		h.sessionsMu.Unlock()
		invocation.drain()
	}
}

func (h *Hub) agentTokenFile(task tasks.Task) string {
	h.sessionsMu.Lock()
	defer h.sessionsMu.Unlock()
	if active := h.brokers[task.AttemptID]; active != nil && active.session.TaskID == task.ID {
		return active.tokenFile
	}
	return ""
}

// AgentSessionForAttempt returns the profile currently running in the specified attempt.
func (h *Hub) AgentSessionForAttempt(taskID, attemptID string) (AgentSession, bool) {
	h.sessionsMu.Lock()
	defer h.sessionsMu.Unlock()
	session, ok := h.brokers[attemptID].liveSession()
	if !ok || session.TaskID != taskID {
		return AgentSession{}, false
	}
	return session, true
}

func (b *attemptBroker) liveSession() (AgentSession, bool) {
	if b == nil || b.session.invocation == nil || b.session.invocation.ctx.Err() != nil {
		return AgentSession{}, false
	}
	return b.session, true
}

func (h *Hub) matchingAttempt(session AgentSession) *attemptBroker {
	active := h.brokers[session.AttemptID]
	if live, ok := active.liveSession(); ok && live == session {
		return active
	}
	return nil
}

// ErrAgentSession reports that the calling profile is no longer active.
var ErrAgentSession = errors.New("agent session is no longer active")

func (h *Hub) agentOperation(ctx context.Context, session AgentSession) (context.Context, *attemptBroker, func(), error) {
	h.sessionsMu.Lock()
	active := h.matchingAttempt(session)
	if active == nil {
		h.sessionsMu.Unlock()
		return nil, nil, nil, ErrAgentSession
	}
	invocation := session.invocation
	invocation.operations.Add(1)
	h.sessionsMu.Unlock()
	opCtx, cancel := context.WithCancel(tasks.WithActor(ctx, tasks.Actor{Kind: tasks.ActorAgent, Name: session.TaskID}))
	stop := context.AfterFunc(invocation.ctx, cancel)
	if invocation.ctx.Err() != nil {
		cancel()
	}
	return opCtx, active, func() {
		stop()
		cancel()
		invocation.operations.Done()
	}, nil
}

// AgentHelp returns the caller's profile, granted tool summaries, and available agent commands.
func (h *Hub) AgentHelp(session AgentSession) (AgentHelpInfo, error) {
	granted, err := h.AgentTools(session, "")
	if err != nil {
		return AgentHelpInfo{}, err
	}
	summaries := make([]AgentTool, len(granted))
	for i, t := range granted {
		summaries[i] = AgentTool{Name: t.Name, Description: t.Description}
	}
	return AgentHelpInfo{
		Member: session.Profile,
		TaskID: session.TaskID,
		Tools:  summaries,
		Commands: []string{
			"help",
			"tools [query]",
			"describe <tool>",
			"call <tool> --json <json|->",
			"task submit --workflow W --inputs <json|-> [--project P] [--base TASK] [--acceptance TEXT]",
			"task status <id>",
			"note <text|->",
			"mcp",
			"team",
		},
	}, nil
}

// AgentTools lists tools granted to session.Profile in the active attempt's revision,
// excluding direct MCP servers handled by the agent CLI.
func (h *Hub) AgentTools(session AgentSession, query string) ([]AgentTool, error) {
	catalog, err := h.activeSessionCatalog(session)
	if err != nil {
		return nil, err
	}
	grants := catalog.Profiles[session.Profile].Tools
	needle := strings.ToLower(strings.TrimSpace(query))
	out := []AgentTool{}
	for _, def := range catalog.Tools {
		if def.Kind == "mcp" && def.Mode == "direct" {
			continue
		}
		if def.Kind == "mcp" && len(def.Expose) > 0 {
			for _, exposed := range def.Expose {
				name := def.Name + "." + exposed
				if !mcpToolGranted(grants, def.Name, name) {
					continue
				}
				if needle != "" && !strings.Contains(strings.ToLower(name), needle) {
					continue
				}
				out = append(out, AgentTool{Name: name, InputSchema: def.InputSchema})
			}
			continue
		}
		if !slices.Contains(grants, def.Name) {
			continue
		}
		if needle != "" && !strings.Contains(strings.ToLower(def.Name), needle) {
			continue
		}
		out = append(out, AgentTool{Name: def.Name, Description: toolDescription(def), InputSchema: def.InputSchema})
	}
	return out, nil
}

// toolDescription says what a tool does when its name and schema do not.
func toolDescription(def workflows.Tool) string {
	if def.Kind != "mail" {
		return ""
	}
	return "Sends a plain text mail from " + def.Address + ". It may only go to: " + strings.Join(def.Recipients, ", ")
}

// AgentDescribeTool returns metadata and input schema for a single granted tool.
// The server of an MCP tool describes it.
func (h *Hub) AgentDescribeTool(ctx context.Context, session AgentSession, name string) (AgentTool, error) {
	granted, err := h.AgentTools(session, "")
	if err != nil {
		return AgentTool{}, err
	}
	i := slices.IndexFunc(granted, func(t AgentTool) bool { return t.Name == name })
	if i < 0 {
		return AgentTool{}, tools.ErrNotGranted
	}
	ctx, active, release, err := h.agentOperation(ctx, session)
	if err != nil {
		return AgentTool{}, err
	}
	defer release()
	for _, def := range active.catalog.Tools {
		tool, ok := strings.CutPrefix(name, def.Name+".")
		if !ok || def.Kind != "mcp" || !slices.Contains(def.Expose, tool) || active.broker == nil {
			continue
		}
		infos, err := active.broker.Describe(ctx, session.TaskID, def)
		if err != nil {
			// The agent can still call it, and the call says what fails.
			log.Printf("describe the tools of %s: %v", def.Name, err)
			break
		}
		for _, info := range infos {
			if info.Name == tool {
				granted[i].Description = info.Description
				granted[i].InputSchema = info.InputSchema
			}
		}
	}
	return granted[i], nil
}

func mcpToolGranted(grants []string, serverName, fullName string) bool {
	return slices.Contains(grants, fullName) || slices.Contains(grants, serverName) || slices.Contains(grants, serverName+".*")
}

func (h *Hub) activeSessionCatalog(session AgentSession) (workflows.Catalog, error) {
	h.sessionsMu.Lock()
	defer h.sessionsMu.Unlock()
	if active := h.matchingAttempt(session); active != nil {
		return active.catalog, nil
	}
	return workflows.Catalog{}, ErrAgentSession
}

// AgentLaunch is the task that an agent asks for.
type AgentLaunch struct {
	Workflow string
	// Project is empty for the project of the task that launches.
	Project    string
	Inputs     json.RawMessage
	BaseTask   string
	Acceptance string
}

// AgentSubmitTask queues a child task with source agent/<task_id>, in the same
// project or in another one that the grant lists.
// The calling profile must hold the task.submit grant with workflow listed in
// its definition; otherwise it fails with tools.ErrNotGranted. An identical
// call from the same parent returns the existing child, marked Deduplicated,
// before the child limit of the definition and the rails is counted. A base task must belong to the
// caller's mission: the tasks that descend from the same first one.
func (h *Hub) AgentSubmitTask(ctx context.Context, session AgentSession, launch AgentLaunch) (tasks.Task, error) {
	ctx, active, release, err := h.agentOperation(ctx, session)
	if err != nil {
		return tasks.Task{}, err
	}
	defer release()
	grant, ok := active.catalog.SubmitGrant(session.Profile)
	if !ok || !slices.Contains(grant.Workflows, launch.Workflow) {
		return tasks.Task{}, fmt.Errorf("%w: %s may not submit workflow %q", tools.ErrNotGranted, workflows.TaskSubmitTool, launch.Workflow)
	}
	project := cmp.Or(launch.Project, session.Project)
	if !grant.Reaches(session.Project, project) {
		return tasks.Task{}, fmt.Errorf("%w: %s may not submit to project %q", tools.ErrNotGranted, workflows.TaskSubmitTool, project)
	}
	parent, err := h.db.Get(ctx, session.TaskID)
	if err != nil {
		return tasks.Task{}, err
	}
	if launch.BaseTask != "" {
		if err := h.checkSameMission(ctx, parent, launch.BaseTask); err != nil {
			return tasks.Task{}, err
		}
	}
	_, rails, err := h.taskRails(ctx, parent)
	if err != nil {
		return tasks.Task{}, err
	}
	steps := active.catalog.Workflows[parent.Workflow].Steps
	task, _, err := h.Submit(ctx, storage.Request{
		Workflow:      launch.Workflow,
		Project:       project,
		Inputs:        launch.Inputs,
		Source:        "agent",
		ParentTaskID:  session.TaskID,
		BaseTaskID:    launch.BaseTask,
		Acceptance:    launch.Acceptance,
		FollowUpLimit: rails.Budgets.Children(grant.ChildLimit()),
		// Only a wake step reads its children's mailbox entries.
		Mailbox: parent.Step < len(steps) && steps[parent.Step].Wake != nil,
	})
	if err != nil {
		return tasks.Task{}, err
	}
	if task.ParentID != session.TaskID {
		// The request key belongs to a task launched by someone else.
		return tasks.Task{}, &Error{Kind: IdempotencyConflict, Err: errors.New("request key belongs to another task")}
	}
	// The child is already durable. Persist its lineage before releasing the lease,
	// even when the calling invocation has been cancelled in the meantime.
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if task.Deduplicated {
		// A retried call records the lineage only if the first call could not.
		followUps, err := h.followUpEvents(auditCtx, session.TaskID)
		if err != nil {
			return tasks.Task{}, err
		}
		if slices.ContainsFunc(followUps, func(rec followUpRecord) bool { return rec.ChildID == task.ID }) {
			return task, nil
		}
	}
	data, err := json.Marshal(followUpRecord{ChildID: task.ID, Source: "agent/" + session.TaskID})
	if err != nil {
		return tasks.Task{}, err
	}
	if err := h.db.RecordAgentEvents(auditCtx, session.TaskID, session.AttemptID, []tasks.Event{{
		Kind: tasks.AgentFollowUp,
		Data: data,
	}}); err != nil {
		return tasks.Task{}, err
	}
	return task, nil
}

// AgentTaskStatus returns the status of the agent's own task or one of its child tasks.
func (h *Hub) AgentTaskStatus(ctx context.Context, session AgentSession, taskID string) (tasks.Task, string, error) {
	ctx, _, release, err := h.agentOperation(ctx, session)
	if err != nil {
		return tasks.Task{}, "", err
	}
	defer release()
	task, err := h.db.Get(ctx, taskID)
	if err != nil {
		return tasks.Task{}, "", err
	}
	if taskID == session.TaskID {
		return task, "", nil
	}
	if task.ParentID != session.TaskID || task.Source != "agent" {
		return tasks.Task{}, "", storage.ErrNotFound
	}
	return task, "agent/" + task.ParentID, nil
}

func (h *Hub) followUpEvents(ctx context.Context, parentID string) ([]followUpRecord, error) {
	events, err := h.db.Events(ctx, parentID, tasks.AgentFollowUp)
	if err != nil {
		return nil, err
	}
	out := make([]followUpRecord, 0, len(events))
	for _, ev := range events {
		var rec followUpRecord
		if err := json.Unmarshal(ev.Data, &rec); err == nil && rec.ChildID != "" {
			out = append(out, rec)
		}
	}
	return out, nil
}

// AgentAddNote appends a bounded note event to the agent's task.
func (h *Hub) AgentAddNote(ctx context.Context, session AgentSession, text string) error {
	ctx, _, release, err := h.agentOperation(ctx, session)
	if err != nil {
		return err
	}
	defer release()
	if strings.TrimSpace(text) == "" {
		return &Error{Kind: InputInvalid, Err: errors.New("note text must not be empty")}
	}
	if len(text) > MaxAgentNoteBytes {
		return &Error{Kind: InputInvalid, Err: fmt.Errorf("note text exceeds %d bytes", MaxAgentNoteBytes)}
	}
	data, err := json.Marshal(agentNoteRecord{Text: text})
	if err != nil {
		return err
	}
	if len(data) > storage.MaxAgentEventBytes {
		return &Error{Kind: InputInvalid, Err: fmt.Errorf("note payload exceeds %d bytes", storage.MaxAgentEventBytes)}
	}
	return h.db.RecordAgentEvents(ctx, session.TaskID, session.AttemptID, []tasks.Event{{
		Kind: tasks.AgentNote,
		Data: data,
	}})
}

// agentPreamble is prepended to agent step prompts in the instructions section.
func agentPreamble() string {
	return "GoWorkerAI hub tools are available via `goworker agent`.\n" +
		"Run `goworker agent help` to see your profile, granted tools, and commands.\n" +
		"Use `goworker agent tools` and `goworker agent describe <tool>` to inspect tools.\n" +
		"Use `goworker agent call <tool> --json <json>` to invoke a granted tool.\n" +
		"Use `goworker agent note <text>` to record a note on this task."
}
