// Package triggers holds what every trigger source shares: the items it gives, their
// conditions and how an item becomes the inputs of a task. Each kind of source has a
// package of its own below it. Nothing here does I/O.
package triggers

import (
	"context"
	"time"
)

// Manifest names of the sources.
const (
	ScheduleSource    = "schedule"
	FireSource        = "fire"
	WorkflowSource    = "workflow"
	GitSource         = "git"
	GitHubSource      = "github"
	PullRequestSource = "pull_request"
	MailSource        = "mail"
	WebhookSource     = "webhook"
)

// Item identifies one source event and the fields exposed to input templates.
type Item struct {
	Key    string
	Fields map[string]any
	// Refused says why the item can start nothing. The trigger passes over it.
	Refused string
	// Title, By and At let a person recognize the item: its subject, who wrote
	// it and when.
	Title, By string
	At        time.Time
}

// MaxRecent is how many items a trial of a source looks at.
const MaxRecent = 10

// Reasons of an item that its source refuses.
const (
	RefusedSender       = "sender_not_allowed"
	RefusedVerification = "sender_not_verified"
	RefusedPullRequest  = "pull_request"
	RefusedClosedIssue  = "issue_closed"
	RefusedActor        = "not_collaborator"
	RefusedAuthor       = "author_not_collaborator"
	RefusedDraft        = "draft"
	RefusedOwnDelivery  = "own_delivery"
)

// Poll reports the next item and, when catch-up passes over missed slots, the
// latest slot it passed over. Without an item, a non-empty Cursor moves the
// cursor past events the source examined and did not accept.
type Poll struct {
	Item    Item
	Skipped string
	Cursor  string
}

// Source discovers the next item after a durable cursor.
type Source interface {
	Poll(ctx context.Context, cursor string, now time.Time) (Poll, error)
	// Resolve rebuilds the pending item of a key that Poll reported after cursor.
	Resolve(ctx context.Context, key, cursor string) (Item, error)
}

// MaxTitle bounds the title of an item in bytes.
const MaxTitle = 512
