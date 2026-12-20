package hub

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/NNull13/GoWorkerAI/internal/storage"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
	"github.com/NNull13/GoWorkerAI/internal/tools"
	"github.com/NNull13/GoWorkerAI/internal/workflows"
)

const (
	// AgentTokenFile is the per-attempt token file name inside the task artifacts directory.
	AgentTokenFile = "agent.token"
	// AgentFollowUpLimit is the maximum number of follow-up tasks an agent task may submit.
	AgentFollowUpLimit = 3
	// MaxAgentNoteBytes is the maximum UTF-8 size of an agent note payload.
	MaxAgentNoteBytes = 4 << 10
)

// ErrFollowUpLimit reports that a task has already submitted its allowed follow-up tasks.
var ErrFollowUpLimit = storage.ErrFollowUpLimit

// AgentSession identifies the live attempt and profile behind an agent bearer token.
type AgentSession struct {
	TaskID    string
	AttemptID string
	Profile   string
	Project   string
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
func (s *Hub) AgentSession(token string) (AgentSession, bool) {
	if s == nil || token == "" {
		return AgentSession{}, false
	}
	sum := sha256.Sum256([]byte(token))
	s.sessionsMu.Lock()
	defer s.sessionsMu.Unlock()
	sess, ok := s.sessions[sum]
	return sess, ok
}

func (s *Hub) startAgentSession(task tasks.Task, artifactsDir string) (hash [32]byte, tokenFile string, cleanup func(), err error) {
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
	s.sessionsMu.Lock()
	if s.sessions == nil {
		s.sessions = make(map[[32]byte]AgentSession)
	}
	if s.sessionFiles == nil {
		s.sessionFiles = make(map[string]string)
	}
	s.sessions[hash] = AgentSession{
		TaskID:    task.ID,
		AttemptID: task.AttemptID,
		Project:   task.Project,
	}
	s.sessionFiles[task.ID] = tokenFile
	s.sessionsMu.Unlock()
	cleanup = func() {
		s.sessionsMu.Lock()
		delete(s.sessions, hash)
		if s.sessionFiles[task.ID] == tokenFile {
			delete(s.sessionFiles, task.ID)
		}
		s.sessionsMu.Unlock()
		_ = os.Remove(tokenFile)
	}
	return hash, tokenFile, cleanup, nil
}

func (s *Hub) setAgentSessionProfile(taskID, profile string) {
	s.sessionsMu.Lock()
	defer s.sessionsMu.Unlock()
	for hash, sess := range s.sessions {
		if sess.TaskID == taskID {
			sess.Profile = profile
			s.sessions[hash] = sess
		}
	}
}

func (s *Hub) agentTokenFile(taskID string) string {
	s.sessionsMu.Lock()
	defer s.sessionsMu.Unlock()
	return s.sessionFiles[taskID]
}

// ActiveAgentSession returns the live session for the currently running task, if any.
func (s *Hub) ActiveAgentSession() (AgentSession, bool) {
	if s == nil {
		return AgentSession{}, false
	}
	s.sessionsMu.Lock()
	defer s.sessionsMu.Unlock()
	for _, sess := range s.sessions {
		return sess, true
	}
	return AgentSession{}, false
}

// AgentHelp returns the caller's profile, granted tool summaries, and available agent commands.
func (s *Hub) AgentHelp(session AgentSession) (AgentHelpInfo, error) {
	granted, err := s.AgentTools(session, "")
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
			"task submit --workflow W --inputs <json|->",
			"task status <id>",
			"note <text|->",
			"mcp",
			"team",
		},
	}, nil
}

// AgentTools lists tools granted to session.Profile in the active attempt's revision,
// excluding direct MCP servers handled by the agent CLI.
func (s *Hub) AgentTools(session AgentSession, query string) ([]AgentTool, error) {
	catalog, err := s.activeSessionCatalog(session)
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
		out = append(out, AgentTool{Name: def.Name, InputSchema: def.InputSchema})
	}
	return out, nil
}

// AgentDescribeTool returns metadata and input schema for a single granted tool.
func (s *Hub) AgentDescribeTool(session AgentSession, name string) (AgentTool, error) {
	granted, err := s.AgentTools(session, "")
	if err != nil {
		return AgentTool{}, err
	}
	for _, t := range granted {
		if t.Name == name {
			return t, nil
		}
	}
	return AgentTool{}, tools.ErrNotGranted
}

func mcpToolGranted(grants []string, serverName, fullName string) bool {
	return slices.Contains(grants, fullName) || slices.Contains(grants, serverName) || slices.Contains(grants, serverName+".*")
}

func (s *Hub) activeSessionCatalog(session AgentSession) (workflows.Catalog, error) {
	s.brokerMu.Lock()
	active := s.broker
	s.brokerMu.Unlock()
	if active != nil && active.taskID == session.TaskID {
		return active.catalog, nil
	}
	return workflows.Catalog{}, errors.New("task has no active broker")
}

// AgentSubmitTask queues a follow-up task in the same project with source agent/<task_id>.
func (s *Hub) AgentSubmitTask(ctx context.Context, session AgentSession, workflow string, inputs json.RawMessage) (tasks.Task, error) {
	if s.db == nil {
		return tasks.Task{}, errors.New("task store unavailable")
	}
	task, _, err := s.Submit(ctx, storage.Request{
		Workflow:      workflow,
		Project:       session.Project,
		Inputs:        inputs,
		Source:        "agent",
		ParentTaskID:  session.TaskID,
		FollowUpLimit: AgentFollowUpLimit,
	})
	if err != nil {
		return tasks.Task{}, err
	}
	data, err := json.Marshal(followUpRecord{ChildID: task.ID, Source: "agent/" + session.TaskID})
	if err != nil {
		return tasks.Task{}, err
	}
	if err := s.db.RecordAgentEvents(ctx, session.TaskID, session.AttemptID, []tasks.Event{{
		Kind: tasks.AgentFollowUp,
		Data: data,
	}}); err != nil {
		return tasks.Task{}, err
	}
	return task, nil
}

// AgentTaskStatus returns the status of the agent's own task or one of its follow-up tasks.
func (s *Hub) AgentTaskStatus(ctx context.Context, session AgentSession, taskID string) (tasks.Task, string, error) {
	if s.db == nil {
		return tasks.Task{}, "", errors.New("task store unavailable")
	}
	source := ""
	if taskID != session.TaskID {
		followUps, err := s.followUpEvents(ctx, session.TaskID)
		if err != nil {
			return tasks.Task{}, "", err
		}
		found := false
		for _, rec := range followUps {
			if rec.ChildID == taskID {
				found = true
				source = rec.Source
				break
			}
		}
		if !found {
			return tasks.Task{}, "", storage.ErrNotFound
		}
	}
	task, err := s.db.Get(ctx, taskID)
	if err != nil {
		return tasks.Task{}, "", err
	}
	return task, source, nil
}

func (s *Hub) followUpEvents(ctx context.Context, parentID string) ([]followUpRecord, error) {
	events, err := s.db.Events(ctx, parentID, tasks.AgentFollowUp)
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
func (s *Hub) AgentAddNote(ctx context.Context, session AgentSession, text string) error {
	if s.db == nil {
		return errors.New("task store unavailable")
	}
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
	return s.db.RecordAgentEvents(ctx, session.TaskID, session.AttemptID, []tasks.Event{{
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
