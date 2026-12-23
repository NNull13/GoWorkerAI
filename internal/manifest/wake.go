package manifest

import (
	"slices"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// MaxWakeBatch bounds the batch window of a wake step.
const MaxWakeBatch = 24 * time.Hour

// StepWake makes an agent step a coordinator that runs in turns: a handoff
// with next "wait" parks the task until its children report.
type StepWake struct {
	// On lists the mailbox kinds that wake the coordinator.
	On []string `json:"on,omitempty" yaml:"on,omitempty"`
	// Batch is how long the oldest waking event waits for others (default 2m).
	Batch string `json:"batch,omitempty" yaml:"batch,omitempty"`
	// MaxWakes bounds the wakes of the step, from 1 to 50 (default 12).
	MaxWakes *int `json:"max_wakes,omitempty" yaml:"max_wakes,omitempty"`
}

func (w StepWake) normalized() StepWake {
	n := StepWake{On: cloneStrings(w.On), Batch: normalizeDuration(w.Batch, workflows.DefaultWakeBatch)}
	if n.On == nil {
		n.On = slices.Clone(workflows.DefaultWakeOn)
	}
	limit := workflows.DefaultMaxWakes
	if w.MaxWakes != nil {
		limit = *w.MaxWakes
	}
	n.MaxWakes = &limit
	return n
}

// validateWake checks a normalized wake block on step s.
func validateWake(errs *Errors, path string, s Step) {
	if s.Type != StepAgent {
		errs.add(CodeInvalidValue, path, "wake is only valid on an agent step")
		return
	}
	w := *s.Wake
	onPath := joinPath(path, "on")
	if len(w.On) == 0 {
		errs.add(CodeRequired, onPath, "wake needs at least one mailbox kind")
	}
	for i, kind := range w.On {
		switch {
		case !slices.Contains(workflows.MailboxKinds, kind):
			errs.add(CodeInvalidValue, indexPath(onPath, i), "unknown mailbox kind %q", kind)
		case slices.Index(w.On, kind) != i:
			errs.add(CodeInvalidValue, indexPath(onPath, i), "mailbox kind %q is listed more than once", kind)
		}
	}
	checkDuration(errs, joinPath(path, "batch"), w.Batch, MaxWakeBatch)
	if w.MaxWakes != nil && (*w.MaxWakes < 1 || *w.MaxWakes > workflows.MaxWakes) {
		errs.add(CodeInvalidValue, joinPath(path, "max_wakes"), "max_wakes must be from 1 to %d", workflows.MaxWakes)
	}
	if s.Output == nil || !slices.ContainsFunc(s.Output.Fields, isWakeNext) {
		errs.add(CodeInvalidValue, joinPath(path, "output"), "wake requires an output field next: a required string with enum [wait, done]")
	}
}

func isWakeNext(f OutputField) bool {
	return f.Name == workflows.WakeNextField && f.Type == InputString && f.Required &&
		len(f.Enum) == 2 && slices.Contains(f.Enum, workflows.WakeNextWait) && slices.Contains(f.Enum, workflows.WakeNextDone)
}

// domain maps a normalized wake block; durations were validated.
func (w StepWake) domain() *workflows.Wake {
	batch, _ := time.ParseDuration(w.Batch)
	return &workflows.Wake{On: cloneStrings(w.On), Batch: batch, MaxWakes: *w.MaxWakes}
}
