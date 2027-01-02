package agents

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
)

// Model is an entry from a provider CLI's model catalog.
type Model struct {
	ID, Name, Description string
	ReasoningLevels       []ReasoningLevel
	DefaultReasoningLevel string
}

// ReasoningLevel describes one reasoning setting advertised for a model.
type ReasoningLevel struct {
	Effort, Description string
}

// ModelReader reads model metadata without submitting a prompt.
type ModelReader func(context.Context) ([]Model, error)

// ModelTimeout bounds one catalog command: agy takes over four seconds on a busy
// Raspberry Pi.
const ModelTimeout = 15 * time.Second

const maxModelOutput = 2 << 20

// These errors identify discovery failures without exposing provider output.
var (
	ErrModelCLIAbsent = errors.New("provider cli is not installed")
	ErrModelCommand   = errors.New("provider cli could not list models")
	ErrModelOutput    = errors.New("invalid model catalog")
	ErrModelTooLarge  = errors.New("model catalog is too large")
	ErrNoModels       = errors.New("provider cli listed no models")
)

// ModelCommand runs a fixed discovery command from home. Only bounded stdout
// reaches the parser. Raw output and process errors must stay out of reports.
func ModelCommand(ctx context.Context, executable, provider, stdin string, reply func([]byte) bool, args ...string) ([]byte, error) {
	path, err := exec.LookPath(executable)
	if err != nil {
		return nil, ErrModelCLIAbsent
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, ErrModelCommand
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	out := &modelOutput{Bounded: process.Bounded{Limit: maxModelOutput}, cancel: cancel}
	spec := (providerProbe{path: path, provider: provider, home: home}).spec(args)
	spec.Timeout, spec.Stdout = ModelTimeout, out
	if reply != nil {
		// Keep the Claude control session open until the reply. EOF can
		// otherwise end the session before initialize is processed.
		input, writer, pipeErr := os.Pipe()
		if pipeErr != nil {
			return nil, ErrModelCommand
		}
		defer func() { _ = input.Close(); _ = writer.Close() }()
		if _, writeErr := writer.WriteString(stdin); writeErr != nil {
			return nil, ErrModelCommand
		}
		spec.StdinReader = input
		out.lines = process.NewLines(func(line []byte, tooLong bool) {
			if !tooLong && reply(line) {
				_ = writer.Close()
			}
		})
	}
	result, runErr := process.Run(ctx, spec)
	if commandErr := errors.Join(runErr, result.Err()); commandErr != nil {
		if errors.Is(commandErr, context.Canceled) && !errors.Is(commandErr, process.ErrUncertain) && out.Truncated() {
			return nil, ErrModelTooLarge
		}
		if errors.Is(commandErr, context.DeadlineExceeded) {
			return nil, context.DeadlineExceeded
		}
		return nil, ErrModelCommand
	}
	if out.Truncated() {
		return nil, ErrModelTooLarge
	}
	if result.ExitCode() != 0 {
		return nil, ErrModelCommand
	}
	return out.Bytes(), nil
}

type modelOutput struct {
	process.Bounded
	cancel context.CancelFunc
	lines  *process.Lines
}

func (o *modelOutput) Write(p []byte) (int, error) {
	n, err := o.Bounded.Write(p)
	if o.Truncated() {
		o.cancel()
	} else if o.lines != nil {
		o.lines.Write(p)
	}
	return n, err
}

// ValidateModels checks saved IDs and display names, keeping the provider's
// order and the first occurrence of every ID.
func ValidateModels(models []Model) ([]Model, error) {
	if len(models) == 0 {
		return nil, ErrNoModels
	}
	seen := make(map[string]bool, len(models))
	valid := models[:0]
	for _, model := range models {
		if !validModelLabel(model.ID, 256) || !validModelLabel(model.Name, 512) ||
			strings.HasPrefix(model.ID, "-") || strings.IndexFunc(model.ID, unicode.IsSpace) >= 0 {
			return nil, ErrModelOutput
		}
		if !seen[model.ID] {
			valid = append(valid, model)
			seen[model.ID] = true
		}
	}
	return valid, nil
}

func validModelLabel(value string, limit int) bool {
	return value != "" && len(value) <= limit && utf8.ValidString(value) && strings.TrimSpace(value) == value &&
		strings.IndexFunc(value, func(r rune) bool { return unicode.IsControl(r) || unicode.In(r, unicode.Cf) }) < 0
}
