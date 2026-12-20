package agents

import (
	"errors"
	"time"

	"github.com/NNull13/GoWorkerAI/internal/platform/process"
)

// ErrUncertain means termination of an agent process group could not be verified.
var ErrUncertain = errors.New("termination could not be verified")

// FromProcess returns err unchanged unless it reports process.ErrUncertain.
// The result then also matches ErrUncertain and keeps the message.
func FromProcess(err error) error {
	if errors.Is(err, process.ErrUncertain) {
		return uncertain{err}
	}
	return err
}

type uncertain struct{ error }

func (u uncertain) Unwrap() error { return u.error }

func (uncertain) Is(target error) bool { return target == ErrUncertain }

// ErrQuota means the provider refused work because a usage limit was reached.
// The hub pauses the task instead of failing it. Use errors.As with
// *QuotaError to read when the limit lifts.
var ErrQuota = errors.New("provider usage limit reached")

// QuotaError reports a provider usage limit. A zero ResumeAt means the
// provider did not say when work may continue.
type QuotaError struct {
	ResumeAt time.Time
	Message  string
}

func (e *QuotaError) Error() string {
	if e.Message == "" {
		return ErrQuota.Error()
	}
	return ErrQuota.Error() + ": " + e.Message
}

// Is makes errors.Is(err, ErrQuota) match.
func (e *QuotaError) Is(target error) bool { return target == ErrQuota }
