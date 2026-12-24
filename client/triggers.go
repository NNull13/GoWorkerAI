package client

import (
	"context"
	"encoding/json"
	"net/http"
	"time"
)

// Trigger reports a configured source, its runtime state and up to 20 audit events.
type Trigger struct {
	ID       string `json:"id"`
	Source   string `json:"source"`
	Project  string `json:"project"`
	Workflow string `json:"workflow"`
	Paused   bool   `json:"paused"`
	Cursor   string `json:"cursor,omitempty"`
	Pending  string `json:"pending,omitempty"`
	Deferred string `json:"deferred,omitempty"`
	// NextAt is the next time of a schedule.
	NextAt       *time.Time `json:"next_at,omitempty"`
	NextPollAt   *time.Time `json:"next_poll_at,omitempty"`
	LastPolledAt *time.Time `json:"last_polled_at,omitempty"`
	LastError    string     `json:"last_error,omitempty"`
	Failures     int        `json:"failures"`
	// Failing says that it stopped working and needs a person. The inbox lists it.
	Failing bool    `json:"failing,omitempty"`
	Events  []Event `json:"events"`
}

// FireTriggerRequest identifies a manual event and supplies its template data.
type FireTriggerRequest struct {
	RequestID string          `json:"request_id"`
	Data      json.RawMessage `json:"data,omitempty"`
}

// TriggerList is the active triggers.
type TriggerList struct {
	Triggers []Trigger `json:"triggers"`
}

// ListTriggers returns active triggers with their recent audit history.
func (c *Client) ListTriggers(ctx context.Context) (TriggerList, error) {
	return call[TriggerList](ctx, c, http.MethodGet, "/triggers", nil, 0)
}

// FireTrigger submits a manual event to a fire trigger.
func (c *Client) FireTrigger(ctx context.Context, id string, req FireTriggerRequest) (Task, error) {
	path, err := resourcePath("triggers", id)
	if err != nil {
		return Task{}, err
	}
	return call[Task](ctx, c, http.MethodPost, path+"/fire", req, MaxSubmitTaskBytes)
}

// StartTriggerRequest chooses what a trigger starts with: an item that
// TryTrigger lists. A schedule takes none.
type StartTriggerRequest struct {
	Item string `json:"item,omitempty"`
}

// StartTrigger starts a task of a trigger now. An item starts one task: when it
// had one already, that task comes back with Deduplicated.
func (c *Client) StartTrigger(ctx context.Context, id string, req StartTriggerRequest) (Task, error) {
	path, err := resourcePath("triggers", id)
	if err != nil {
		return Task{}, err
	}
	return call[Task](ctx, c, http.MethodPost, path+"/start", req, MaxStartTriggerBytes)
}

// TryTriggerRequest asks what a trigger would do. Without Trigger, the
// published trigger with the ID is tried.
type TryTriggerRequest struct {
	ID string `json:"id,omitempty"`
	// Trigger is a definition that need not be published, as the configuration
	// writes it.
	Trigger json.RawMessage `json:"trigger,omitempty"`
	// Password signs in to the mailbox of a mail trigger. It is not kept.
	Password string `json:"password,omitempty"`
}

// TriggerTrial is what a trigger does with the last items of its source,
// newest first, or with the next times of its schedule.
type TriggerTrial struct {
	Items []TriggerTrialItem `json:"items"`
}

// TriggerTrialItem is a commit, an issue, a mail or a time.
type TriggerTrialItem struct {
	Item  string     `json:"item"`
	Title string     `json:"title,omitempty"`
	By    string     `json:"by,omitempty"`
	At    *time.Time `json:"at,omitempty"`
	// Starts says that it starts a task, which gets Inputs. Otherwise Reason is
	// a code that says why not, and Detail explains it when it is not enough.
	Starts bool            `json:"starts"`
	Reason string          `json:"reason,omitempty"`
	Detail string          `json:"detail,omitempty"`
	Inputs json.RawMessage `json:"inputs,omitempty"`
	// TaskID is the task that the published trigger already started with it.
	TaskID string `json:"task_id,omitempty"`
}

// TryTrigger shows what a trigger would do, without starting anything.
func (c *Client) TryTrigger(ctx context.Context, req TryTriggerRequest) (TriggerTrial, error) {
	return call[TriggerTrial](ctx, c, http.MethodPost, "/triggers/try", req, MaxTryTriggerBytes)
}

// TriggerPasswordRequest carries the password of the mailbox of a mail trigger.
type TriggerPasswordRequest struct {
	Password string `json:"password"`
}

// SetTriggerPassword signs in to the mailbox of a mail trigger and, when the
// server accepts it, keeps the password. No call returns it.
func (c *Client) SetTriggerPassword(ctx context.Context, id, password string) (Acceptance, error) {
	path, err := resourcePath("triggers", id)
	if err != nil {
		return Acceptance{}, err
	}
	return call[Acceptance](ctx, c, http.MethodPost, path+"/password", TriggerPasswordRequest{Password: password}, MaxTriggerPasswordBytes)
}

// PauseTrigger durably pauses a trigger.
func (c *Client) PauseTrigger(ctx context.Context, id string) (Acceptance, error) {
	return c.setTriggerPause(ctx, id, "pause")
}

// ResumeTrigger lifts a trigger's runtime pause.
func (c *Client) ResumeTrigger(ctx context.Context, id string) (Acceptance, error) {
	return c.setTriggerPause(ctx, id, "resume")
}

func (c *Client) setTriggerPause(ctx context.Context, id, action string) (Acceptance, error) {
	path, err := resourcePath("triggers", id)
	if err != nil {
		return Acceptance{}, err
	}
	return call[Acceptance](ctx, c, http.MethodPost, path+"/"+action, nil, 0)
}
