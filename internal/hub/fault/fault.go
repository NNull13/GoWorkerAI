// Package fault holds the errors of the use cases that a caller can tell apart.
package fault

// ErrorKind identifies use-case failures that require specific handling by callers.
type ErrorKind uint8

// These kinds distinguish validation failures and conflicts at the hub boundary.
const (
	ExpectRequired ErrorKind = iota + 1
	ConfigInvalid
	RevisionConflict
	AuthorityConfirmation
	InputInvalid
	IdempotencyConflict
	NoActiveConfig
	ReasonRequired
	EvidenceChanged
	PolicyChanged
	FeedbackInvalid
	NoteInvalid
	RevisionLimit
	RailBlocked
	DeliveryFailed
)

// Error classifies a use-case failure while preserving its original error.
// For AuthorityConfirmation, Changes lists the changed authority and Stops
// the unfinished tasks the publication would hold for a repin.
type Error struct {
	Kind    ErrorKind
	Err     error
	Changes []string
	Stops   []string
}

func (e *Error) Error() string { return e.Err.Error() }

func (e *Error) Unwrap() error { return e.Err }
