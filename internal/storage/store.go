// Package storage defines use-case ports and shared sentinel errors consumed
// by the daemon runtime and implemented by adapters.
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
	Workflow  string          `json:"workflow"`
	Project   string          `json:"project"`
	Inputs    json.RawMessage `json:"inputs"`
	Key       string          `json:"key,omitempty"`
	Signature string          `json:"-"`
}

// Store persists immutable revisions, FIFO tasks, fenced attempts, approvals, and audit events.
type Store interface {
	Publish(ctx context.Context, expected string, data []byte) (tasks.Revision, error)
	Active(ctx context.Context) (tasks.Revision, error)
	Revision(ctx context.Context, id string) (tasks.Revision, error)
	Existing(ctx context.Context, key, signature string) (tasks.Task, error)
	Submit(ctx context.Context, revision string, request Request) (tasks.Task, error)
	Get(ctx context.Context, id string) (tasks.Task, error)
	List(ctx context.Context) ([]tasks.Task, error)
	Claim(ctx context.Context) (tasks.Task, error)
	Advance(ctx context.Context, id, attempt string, evidence json.RawMessage) error
	Finish(ctx context.Context, id, attempt string, status tasks.Status, reason string, delivery tasks.Delivery) error
	Cancel(ctx context.Context, id string) error
	Recover(ctx context.Context) error
	Resume(ctx context.Context) error
	PauseApproval(ctx context.Context, id, attempt, hash string, subject json.RawMessage, expires time.Time) error
	Approval(ctx context.Context, id string) (tasks.Approval, error)
	Approvals(ctx context.Context) ([]tasks.Approval, error)
	Decide(ctx context.Context, id, hash string, decision tasks.Decision, reason string) error
	Supersede(ctx context.Context, id, hash string) error
	Expire(ctx context.Context, now time.Time) error
	Events(ctx context.Context, id string) ([]tasks.Event, error)
}
