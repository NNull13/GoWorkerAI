package agents

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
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
// Use errors.As with *QuotaError to read the reset time and scope.
var ErrQuota = errors.New("provider usage limit reached")

// Explicit quota scopes. An empty scope leaves the limit unattributed by the adapter.
const (
	QuotaModel    = "model"
	QuotaProvider = "provider"
)

// QuotaError reports a provider usage limit. A zero ResumeAt means the
// provider did not say when work may continue.
type QuotaError struct {
	ResumeAt time.Time
	Message  string
	Scope    string
}

func (e *QuotaError) Error() string {
	if e.Message == "" {
		return ErrQuota.Error()
	}
	return ErrQuota.Error() + ": " + e.Message
}

// Is makes errors.Is(err, ErrQuota) match.
func (e *QuotaError) Is(target error) bool { return target == ErrQuota }

// ContainsAny reports whether text holds one of the lowercase markers, ignoring case.
func ContainsAny(text string, markers []string) bool {
	lower := strings.ToLower(text)
	return slices.ContainsFunc(markers, func(m string) bool { return strings.Contains(lower, m) })
}

// ErrLoginRequired means the provider CLI is not logged in or its session
// expired or was revoked. Logging in again lets the work continue.
var ErrLoginRequired = errors.New("provider login required")

// LoginRequired returns an error matching ErrLoginRequired that carries the
// provider's message.
func LoginRequired(message string) error {
	if message == "" {
		return ErrLoginRequired
	}
	return fmt.Errorf("%w: %s", ErrLoginRequired, process.Clip(message, 300))
}
