package app

import (
	"context"
	"strconv"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

// triggerView is what the Flows tab shows about a configured trigger: where
// its tasks come from, whether it is paused, and what it did last.
type triggerView struct {
	ID        string         `json:"id"`
	Source    string         `json:"source"`
	Project   string         `json:"project"`
	Workflow  string         `json:"workflow"`
	Paused    bool           `json:"paused"`
	Deferred  string         `json:"deferred,omitempty"`
	NextAt    *time.Time     `json:"next_at,omitempty"`
	LastError string         `json:"last_error,omitempty"`
	Failures  int            `json:"failures"`
	Events    []client.Event `json:"events"`
}

func viewTriggers(list []client.Trigger) []triggerView {
	views := make([]triggerView, 0, len(list))
	for _, trigger := range list {
		events := trigger.Events
		if events == nil {
			events = []client.Event{}
		}
		views = append(views, triggerView{
			ID: trigger.ID, Source: trigger.Source, Project: trigger.Project, Workflow: trigger.Workflow,
			Paused: trigger.Paused, Deferred: trigger.Deferred, NextAt: trigger.NextAt,
			LastError: trigger.LastError, Failures: trigger.Failures, Events: events,
		})
	}
	return views
}

func (b *ClientBackend) Triggers(ctx context.Context) ([]triggerView, error) {
	list, err := b.api.ListTriggers(ctx)
	if err != nil {
		return nil, b.mapError(err)
	}
	return viewTriggers(list.Triggers), nil
}

func (b *ClientBackend) SetTriggerPaused(ctx context.Context, id string, paused bool) error {
	var err error
	if paused {
		_, err = b.api.PauseTrigger(ctx, id)
	} else {
		_, err = b.api.ResumeTrigger(ctx, id)
	}
	return b.mapError(err)
}

// TryTrigger shows what a trigger would do, without starting anything.
func (b *ClientBackend) TryTrigger(ctx context.Context, req client.TryTriggerRequest) (client.TriggerTrial, error) {
	trial, err := b.api.TryTrigger(ctx, req)
	return trial, b.mapError(err)
}

// StartTrigger starts a task of a trigger now, with the item that the person
// chose or, for a schedule, at this minute.
func (b *ClientBackend) StartTrigger(ctx context.Context, id string, req client.StartTriggerRequest) (task, error) {
	t, err := b.api.StartTrigger(ctx, id, req)
	if err != nil {
		return task{}, b.mapError(err)
	}
	return viewTask(t), nil
}

// Webhooks returns how other programs can reach the webhook triggers.
func (b *ClientBackend) Webhooks(ctx context.Context) (client.Webhooks, error) {
	status, err := b.api.Webhooks(ctx)
	return status, b.mapError(err)
}

// CreateWebhookKey gives a webhook trigger a new key, which ends the one it had.
func (b *ClientBackend) CreateWebhookKey(ctx context.Context, id string) (client.WebhookKey, error) {
	key, err := b.api.CreateWebhookKey(ctx, id)
	return key, b.mapError(err)
}

// SetTriggerPassword signs in to the mailbox of a mail trigger and keeps the
// password when the server accepts it.
func (b *ClientBackend) SetTriggerPassword(ctx context.Context, id, password string) error {
	_, err := b.api.SetTriggerPassword(ctx, id, password)
	return b.mapError(err)
}

// FireTrigger runs a fire trigger once with a fresh request ID, so each press
// of Run now admits one task.
func (b *ClientBackend) FireTrigger(ctx context.Context, id string) (task, error) {
	requestID := "desktop-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	t, err := b.api.FireTrigger(ctx, id, client.FireTriggerRequest{RequestID: requestID})
	if err != nil {
		return task{}, b.mapError(err)
	}
	return viewTask(t), nil
}
