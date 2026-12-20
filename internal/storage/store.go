// Package runtime defines use-case ports and shared sentinel errors consumed
// by the daemon runtime and implemented by adapters.
package storage

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/NNull13/GoWorkerAI/internal/domain"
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
	Publish(ctx context.Context, expected string, data []byte) (domain.Revision, error)
	Active(ctx context.Context) (domain.Revision, error)
	Revision(ctx context.Context, id string) (domain.Revision, error)
	Existing(ctx context.Context, key, signature string) (domain.Task, error)
	Submit(ctx context.Context, revision string, request Request) (domain.Task, error)
	Get(ctx context.Context, id string) (domain.Task, error)
	List(ctx context.Context) ([]domain.Task, error)
	Claim(ctx context.Context) (domain.Task, error)
	Advance(ctx context.Context, id, attempt string, evidence json.RawMessage) error
	Finish(ctx context.Context, id, attempt, status, reason string, delivery domain.Delivery) error
	Cancel(ctx context.Context, id string) error
	Recover(ctx context.Context) error
	Resume(ctx context.Context) error
	PauseApproval(ctx context.Context, id, attempt, hash string, subject json.RawMessage, expires time.Time) error
	Approval(ctx context.Context, id string) (domain.Approval, error)
	Approvals(ctx context.Context) ([]domain.Approval, error)
	Decide(ctx context.Context, id, hash string, approve bool, reason string) error
	Supersede(ctx context.Context, id, hash string) error
	Expire(ctx context.Context, now time.Time) error
	Events(ctx context.Context, id string) ([]domain.Event, error)
}
