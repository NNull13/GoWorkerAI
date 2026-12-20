package main

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/client"
)

// eventTaskLimit bounds how many recent tasks get their events fetched on each
// poll. Tasks that have not finished always get theirs.
const eventTaskLimit = 25

// clientBackend serves the desktop view from the live daemon.
type clientBackend struct {
	api *client.Client
	// hint is appended to connection errors so the user can start the daemon by hand.
	hint string
}

func newClientBackend(api *client.Client, hint string) *clientBackend {
	return &clientBackend{api: api, hint: hint}
}

func (b *clientBackend) Snapshot(ctx context.Context) (snapshot, error) {
	tasks, err := b.api.ListTasks(ctx)
	if err != nil {
		return snapshot{}, b.mapError(err)
	}
	approvals, err := b.api.ListApprovals(ctx)
	if err != nil {
		return snapshot{}, b.mapError(err)
	}
	cfg, err := b.api.GetConfig(ctx)
	if err != nil && !errors.Is(err, &client.APIError{Code: "NO_ACTIVE_CONFIG"}) {
		return snapshot{}, b.mapError(err)
	}
	events := make(map[string][]event)
	for _, t := range eventTasks(tasks) {
		evs, err := b.api.TaskEvents(ctx, t.ID)
		if err != nil {
			return snapshot{}, b.mapError(err)
		}
		events[t.ID] = viewEvents(evs)
	}
	return snapshot{
		Mode: "live",
		At:   time.Now().UTC(),
		// The daemon pauses dispatch after recovery marks tasks interrupted.
		Hub:       hub{Paused: slices.ContainsFunc(tasks, isInterrupted), Revision: cfg.ID},
		Tasks:     viewTasks(tasks),
		Events:    events,
		Approvals: viewApprovals(approvals),
	}, nil
}

func isInterrupted(t client.Task) bool { return t.Status == client.TaskInterrupted }

func isFinished(t client.Task) bool {
	switch t.Status {
	case client.TaskSucceeded, client.TaskFailed, client.TaskCancelled, client.TaskInterrupted:
		return true
	}
	return false
}

// eventTasks picks the tasks whose events the view needs: every unfinished
// task plus the most recent finished ones.
func eventTasks(tasks []client.Task) []client.Task {
	var out []client.Task
	recent := 0
	for i := len(tasks) - 1; i >= 0; i-- {
		if !isFinished(tasks[i]) {
			out = append(out, tasks[i])
		} else if recent < eventTaskLimit {
			recent++
			out = append(out, tasks[i])
		}
	}
	return out
}

func (b *clientBackend) DecideApproval(ctx context.Context, d approvalDecision) error {
	reason := strings.TrimSpace(d.Reason)
	if d.Approve && d.Hash == "" {
		return &apiError{status: http.StatusBadRequest, Code: "INVALID_REQUEST", Message: "approving needs the full subject hash"}
	}
	if !d.Approve && reason == "" {
		return &apiError{status: http.StatusBadRequest, Code: "REASON_REQUIRED", Message: "give a reason to reject an approval"}
	}
	_, err := b.api.DecideApproval(ctx, d.ID, client.DecideApprovalRequest{Approve: d.Approve, Hash: d.Hash, Reason: reason})
	return b.mapError(err)
}

func (b *clientBackend) CancelTask(ctx context.Context, id string) error {
	_, err := b.api.CancelTask(ctx, id)
	return b.mapError(err)
}

func (b *clientBackend) ResumeHub(ctx context.Context) error {
	_, err := b.api.Resume(ctx)
	return b.mapError(err)
}

// mapError turns client errors into the apiError the frontend understands.
func (b *clientBackend) mapError(err error) error {
	if err == nil {
		return nil
	}
	var apiErr *client.APIError
	if errors.As(err, &apiErr) {
		return &apiError{status: apiErr.StatusCode, Code: apiErr.Code, Message: apiErr.Message}
	}
	var transport *client.TransportError
	if errors.As(err, &transport) {
		msg := "cannot reach the daemon"
		if b.hint != "" {
			msg += ". " + b.hint
		}
		return &apiError{status: http.StatusServiceUnavailable, Code: "DAEMON_UNAVAILABLE", Message: msg}
	}
	if errors.Is(err, client.ErrInvalidID) {
		return &apiError{status: http.StatusBadRequest, Code: "INVALID_REQUEST", Message: err.Error()}
	}
	return err
}
