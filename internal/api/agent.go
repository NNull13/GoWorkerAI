package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/sessions"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
)

const (
	maxAgentCallBytes = 64 << 10
	maxAgentTaskBytes = 64 << 10
	maxAgentNoteBytes = (sessions.MaxAgentNoteBytes) + 1024
)

type agentSubmitRequest struct {
	Workflow string `json:"workflow"`
	// Project is optional: the one of the task that launches by default.
	Project  string          `json:"project"`
	Inputs   json.RawMessage `json:"inputs"`
	BaseTask string          `json:"base_task"`
	// Acceptance is optional, one criterion per line.
	Acceptance string `json:"acceptance"`
}

type agentNoteRequest struct {
	Text string `json:"text"`
}

type agentToolCallResponse struct {
	Output    json.RawMessage `json:"output"`
	Truncated bool            `json:"truncated"`
}

type agentTaskResponse struct {
	ID       string `json:"id"`
	Workflow string `json:"workflow"`
	Project  string `json:"project"`
	Status   string `json:"status"`
	Step     int    `json:"step"`
	Source   string `json:"source,omitempty"`
	// WaitsFor is start_approval while a person has not let the task start.
	WaitsFor string `json:"waits_for,omitempty"`
	ParentID string `json:"parent_id,omitempty"`
	// Deduplicated reports that an identical earlier call already queued the task.
	Deduplicated bool `json:"deduplicated,omitempty"`
}

func (s *server) registerAgentRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /agent/v1/help", s.withAgent(s.handleAgentHelp))
	mux.HandleFunc("GET /agent/v1/tools", s.withAgent(s.handleAgentTools))
	mux.HandleFunc("GET /agent/v1/tools/{name}", s.withAgent(s.handleAgentDescribeTool))
	mux.HandleFunc("POST /agent/v1/tools/{name}/call", s.withAgent(s.handleAgentCallTool))
	mux.HandleFunc("POST /agent/v1/tasks", s.withAgent(s.handleAgentSubmitTask))
	mux.HandleFunc("GET /agent/v1/tasks/{id}", s.withAgent(s.handleAgentTaskStatus))
	mux.HandleFunc("POST /agent/v1/notes", s.withAgent(s.handleAgentNote))
	mux.HandleFunc("GET /agent/v1/team", s.withAgent(s.handleAgentTeam))
}

func (s *server) withAgent(next func(http.ResponseWriter, *http.Request, sessions.AgentSession)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token, ok := bearerToken(r.Header.Values("Authorization"))
		if !ok || s.hub == nil {
			problem(w, http.StatusUnauthorized, "UNAUTHORIZED", errors.New("missing or invalid agent bearer token"))
			return
		}
		session, ok := s.hub.AgentSession(token)
		if !ok {
			problem(w, http.StatusUnauthorized, "UNAUTHORIZED", errors.New("unknown or revoked agent bearer token"))
			return
		}
		next(w, r, session)
	}
}

func bearerToken(headers []string) (string, bool) {
	if len(headers) != 1 {
		return "", false
	}
	fields := strings.Fields(headers[0])
	if len(fields) != 2 || !strings.EqualFold(fields[0], "bearer") || fields[1] == "" {
		return "", false
	}
	return fields[1], true
}

func (s *server) handleAgentHelp(w http.ResponseWriter, _ *http.Request, session sessions.AgentSession) {
	info, err := s.hub.AgentHelp(session)
	respondAgent(w, info, err)
}

func (s *server) handleAgentTools(w http.ResponseWriter, r *http.Request, session sessions.AgentSession) {
	list, err := s.hub.AgentTools(session, r.URL.Query().Get("query"))
	respondAgent(w, map[string]any{"tools": list}, err)
}

func (s *server) handleAgentDescribeTool(w http.ResponseWriter, r *http.Request, session sessions.AgentSession) {
	tool, err := s.hub.AgentDescribeTool(r.Context(), session, r.PathValue("name"))
	if errors.Is(err, tools.ErrNotGranted) {
		problem(w, http.StatusNotFound, "TOOL_NOT_FOUND", errors.New("tool not found"))
		return
	}
	respondAgent(w, tool, err)
}

func (s *server) handleAgentCallTool(w http.ResponseWriter, r *http.Request, session sessions.AgentSession) {
	var raw json.RawMessage
	if !decode(w, r, &raw, maxAgentCallBytes) {
		return
	}
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	res, err := s.hub.CallTool(r.Context(), session, r.PathValue("name"), raw)
	if err != nil {
		respondAgent(w, nil, err)
		return
	}
	out := json.RawMessage(res.Output)
	if !json.Valid(out) {
		out, _ = json.Marshal(string(res.Output))
	}
	writeJSON(w, http.StatusOK, agentToolCallResponse{Output: out, Truncated: res.Truncated})
}

func (s *server) handleAgentSubmitTask(w http.ResponseWriter, r *http.Request, session sessions.AgentSession) {
	var req agentSubmitRequest
	if !decode(w, r, &req, maxAgentTaskBytes) {
		return
	}
	task, err := s.hub.AgentSubmitTask(r.Context(), session, sessions.AgentLaunch(req))
	if err != nil {
		respondAgent(w, nil, err)
		return
	}
	writeJSON(w, http.StatusOK, agentTaskResponse{
		ID:           task.ID,
		Workflow:     task.Workflow,
		Project:      task.Project,
		Status:       string(task.Status),
		Step:         task.Step,
		Source:       "agent/" + session.TaskID,
		ParentID:     task.ParentID,
		Deduplicated: task.Deduplicated,
		WaitsFor:     waitsFor(task),
	})
}

func (s *server) handleAgentTaskStatus(w http.ResponseWriter, r *http.Request, session sessions.AgentSession) {
	task, source, err := s.hub.AgentTaskStatus(r.Context(), session, r.PathValue("id"))
	if errors.Is(err, storage.ErrNotFound) {
		problem(w, http.StatusNotFound, "NOT_FOUND", errors.New("task not found"))
		return
	}
	if err != nil {
		respondAgent(w, nil, err)
		return
	}
	writeJSON(w, http.StatusOK, agentTaskResponse{
		ID:       task.ID,
		Workflow: task.WorkflowTitle(),
		Project:  task.Project,
		Status:   string(task.Status),
		Step:     task.Step,
		Source:   source,
		WaitsFor: waitsFor(task),
	})
}

// waitsFor tells an agent why a task that it launched has not started.
func waitsFor(task tasks.Task) string {
	if task.WaitsToStart() {
		return task.Reason
	}
	return ""
}

func (s *server) handleAgentNote(w http.ResponseWriter, r *http.Request, session sessions.AgentSession) {
	var req agentNoteRequest
	if !decode(w, r, &req, maxAgentNoteBytes) {
		return
	}
	if err := s.hub.AgentAddNote(r.Context(), session, req.Text); err != nil {
		respondAgent(w, nil, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"accepted": true})
}

func respondAgent(w http.ResponseWriter, value any, err error) {
	if errors.Is(err, sessions.ErrAgentSession) {
		problem(w, http.StatusUnauthorized, "UNAUTHORIZED", err)
		return
	}
	respond(w, value, err)
}
