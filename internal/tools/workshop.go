package tools

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/functions"
)

// ErrNoLanguage reports that this computer cannot run a language yet.
var ErrNoLanguage = errors.New("the language is not installed on this computer")

// Workshop builds, checks and runs the functions that a person writes.
type Workshop interface {
	// Check compiles a function and runs its examples.
	Check(context.Context, functions.Function) (CodeReport, error)
	// Try runs a function once for real, for limit at most.
	Try(ctx context.Context, f functions.Function, input json.RawMessage, limit time.Duration) (functions.Outcome, error)
	// Languages says what this computer can run.
	Languages(context.Context) []Language
	// InstallGo downloads Go for the daemon alone.
	InstallGo(context.Context) error
}

// Language is a language of the functions on this computer.
type Language struct {
	Name          string
	Path, Version string
	// Download is the size of what can be downloaded, when Path is empty.
	Download   int64
	Installing bool
}

// CodeReport is what the check of a function found.
type CodeReport struct {
	Problems []functions.Problem
	Examples []ExampleResult
}

// ExampleResult is what one example did.
type ExampleResult struct {
	Passed bool
	// Skipped says that the code cannot be rehearsed, so the example did not run.
	Skipped bool
	// Invalid says why the example itself cannot run.
	Invalid error
	Outcome functions.Outcome
	Wrong   []functions.Mismatch
}

// Passes reports whether the function can be used.
func (r CodeReport) Passes() bool {
	if len(r.Problems) > 0 || len(r.Examples) == 0 {
		return false
	}
	for _, example := range r.Examples {
		if !example.Passed && !example.Skipped {
			return false
		}
	}
	return true
}
