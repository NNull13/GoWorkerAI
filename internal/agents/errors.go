package agents

import (
	"errors"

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
