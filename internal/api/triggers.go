package api

import (
	"net/http"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/triggering"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

func (s *server) handleTriggers(w http.ResponseWriter, r *http.Request) {
	items, err := s.hub.Triggers(r.Context())
	respond(w, client.TriggerList{Triggers: wireList(items, func(item triggering.TriggerStatus) client.Trigger {
		state := item.State
		var next *time.Time
		if !item.NextAt.IsZero() {
			next = new(item.NextAt.UTC())
		}
		return client.Trigger{
			ID: state.ID, Source: item.Source, Project: item.Project, Workflow: item.Workflow,
			Paused: state.Paused, Cursor: state.Cursor, Pending: state.Pending, Deferred: state.Deferred, Failures: state.Failures, Failing: item.Failing(),
			NextAt: next, NextPollAt: state.NextPollAt, LastPolledAt: state.LastPolledAt, LastError: state.LastError,
			Events: wireList(item.Events, func(event tasks.Event) client.Event { return wireEvent(event, nil) }),
		}
	})}, err)
}

func (s *server) handleTriggerFire(w http.ResponseWriter, r *http.Request) {
	var req client.FireTriggerRequest
	if !decode(w, r, &req, client.MaxSubmitTaskBytes) {
		return
	}
	task, duplicate, err := s.hub.FireTrigger(r.Context(), r.PathValue("id"), req.RequestID, req.Data)
	result := wireTask(task)
	result.Deduplicated = duplicate
	respond(w, result, err)
}

func (s *server) handleTriggerStart(w http.ResponseWriter, r *http.Request) {
	var req client.StartTriggerRequest
	if !decode(w, r, &req, client.MaxStartTriggerBytes) {
		return
	}
	task, duplicate, err := s.hub.StartTrigger(r.Context(), r.PathValue("id"), req.Item)
	result := wireTask(task)
	result.Deduplicated = duplicate
	respond(w, result, err)
}

func (s *server) handleTriggerTry(w http.ResponseWriter, r *http.Request) {
	var req client.TryTriggerRequest
	if !decode(w, r, &req, client.MaxTryTriggerBytes) {
		return
	}
	items, err := s.hub.TryTrigger(r.Context(), req.ID, req.Trigger, req.Workflow, req.Password)
	respond(w, client.TriggerTrial{Items: wireList(items, func(item triggering.TriggerTrial) client.TriggerTrialItem {
		wire := client.TriggerTrialItem{Item: item.Key, Title: item.Title, By: item.By, Starts: item.Skip == "", Reason: item.Skip, Detail: item.Detail, Inputs: item.Inputs, TaskID: item.TaskID}
		if !item.At.IsZero() {
			wire.At = new(item.At.UTC())
		}
		return wire
	})}, err)
}

func (s *server) handleTriggerPassword(w http.ResponseWriter, r *http.Request) {
	var req client.TriggerPasswordRequest
	if !decode(w, r, &req, client.MaxTriggerPasswordBytes) {
		return
	}
	err := s.hub.SetTriggerPassword(r.Context(), r.PathValue("id"), req.Password)
	respond(w, client.Acceptance{Accepted: err == nil}, err)
}

func (s *server) handleTriggerKey(w http.ResponseWriter, r *http.Request) {
	key, err := s.hub.CreateWebhookKey(r.Context(), r.PathValue("id"))
	respond(w, client.WebhookKey{Key: key}, err)
}

func (s *server) handleWebhooks(w http.ResponseWriter, r *http.Request) {
	if s.webhooks == nil {
		respond(w, client.Webhooks{Addresses: []string{}, Triggers: []client.WebhookTrigger{}}, nil)
		return
	}
	status, err := s.webhooks(r.Context())
	respond(w, status, err)
}

func (s *server) handleTriggerPause(paused bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		err := s.hub.PauseTrigger(r.Context(), r.PathValue("id"), paused)
		respond(w, client.Acceptance{Accepted: err == nil}, err)
	}
}
