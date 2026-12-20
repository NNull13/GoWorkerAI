// Package storage defines use-case ports and shared sentinel errors consumed
// by the hub and implemented by adapters.
package storage

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/NNull13/GoWorkerAI/internal/tasks"
)

var (
	// ErrNotFound reports that a requested revision, task, or approval does not exist.
	ErrNotFound = errors.New("not found")
	// ErrConflict reports a stale revision, attempt, approval hash, key mismatch, or invalid transition.
	ErrConflict = errors.New("state conflict")
	// ErrPaused reports that task dispatch is paused until operator recovery completes.
	ErrPaused = errors.New("hub is paused")
	// ErrCancelRequested reports that an active attempt was interrupted by cancellation.
	ErrCancelRequested = errors.New("cancellation requested")
)

// Request describes a validated task admission request.
type Request struct {
	Workflow  string
	Project   string
	Inputs    json.RawMessage
	Key       string
	Signature string
}

// Reader provides configuration, task, and approval queries to the HTTP adapter.
type Reader interface {
	Active(ctx context.Context) (tasks.Revision, error)
	Get(ctx context.Context, id string) (tasks.Task, error)
	List(ctx context.Context) ([]tasks.Task, error)
	Approval(ctx context.Context, id string) (tasks.Approval, error)
	Approvals(ctx context.Context) ([]tasks.Approval, error)
	// Events returns matching audit events in order, or all events when kinds is empty.
	Events(ctx context.Context, id string, kinds ...tasks.EventKind) ([]tasks.Event, error)
}

// Store persists immutable revisions, FIFO tasks, fenced attempts, approvals, and audit events.
type Store interface {
	Reader
	Publish(ctx context.Context, expected string, data []byte) (tasks.Revision, error)
	Revision(ctx context.Context, id string) (tasks.Revision, error)
	Existing(ctx context.Context, key, signature string) (tasks.Task, error)
	Submit(ctx context.Context, revision string, request Request) (tasks.Task, error)
	Claim(ctx context.Context) (tasks.Task, error)
	Advance(ctx context.Context, id, attempt string, evidence json.RawMessage) error
	Finish(ctx context.Context, id, attempt string, status tasks.Status, reason string, delivery tasks.Delivery) error
	Cancel(ctx context.Context, id string) error
	Recover(ctx context.Context) error
	Resume(ctx context.Context) error
	PauseApproval(ctx context.Context, id, attempt, hash string, subject json.RawMessage, expires time.Time) error
	Decide(ctx context.Context, id, hash string, decision tasks.Decision, reason string) (tasks.Approval, error)
	Supersede(ctx context.Context, id, hash string) error
	Expire(ctx context.Context, now time.Time) error
}
