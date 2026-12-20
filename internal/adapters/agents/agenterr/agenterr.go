// Package agenterr translates platform errors into the runtime errors that
// agent adapters report.
package agenterr

import (
	"errors"

	"github.com/NNull13/GoWorkerAI/internal/platform/process"
	"github.com/NNull13/GoWorkerAI/internal/runtime"
)

// FromProcess returns err unchanged unless it reports process.ErrUncertain.
// The result then also matches runtime.ErrUncertain and keeps the message.
func FromProcess(err error) error {
	if errors.Is(err, process.ErrUncertain) {
		return uncertain{err}
	}
	return err
}

type uncertain struct{ error }

func (u uncertain) Unwrap() error { return u.error }

func (uncertain) Is(target error) bool { return target == runtime.ErrUncertain }
