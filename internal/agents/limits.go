package agents

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
)

// Limits contains the usage windows reported by a provider.
type Limits struct {
	Plan    string
	Windows []LimitWindow
}

// LimitWindow describes one provider usage window.
type LimitWindow struct {
	Group       string
	Minutes     int
	UsedPercent float64
	ResetsAt    time.Time
}

// LimitReader reads usage from an installed provider without starting a model.
type LimitReader func(context.Context) (Limits, error)

// ErrLimitsUnsupported means the installed CLI does not support a safe usage check.
var ErrLimitsUnsupported = errors.New("provider limits unsupported")

// ErrUnsafeLimits means the CLI did not confirm that its usage command ran locally.
var ErrUnsafeLimits = errors.New("provider usage was not confirmed local")

// LimitCommand runs a local usage command with the same isolation as a connection probe.
// The optional stdout callback only sees bytes within the output limit.
func LimitCommand(ctx context.Context, executable, provider string, stdin io.Reader, stdout func([]byte), args ...string) ([]byte, error) {
	path, err := exec.LookPath(executable)
	if err != nil {
		return nil, fmt.Errorf("find provider executable: %w", err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("find provider home: %w", err)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	out := &limitOutput{onWrite: stdout, cancel: cancel}
	spec := providerProbe{provider: provider, path: path, home: home}.spec(args)
	spec.StdinReader, spec.Stdout = stdin, out
	outcome, err := process.Run(ctx, spec)
	out.mu.Lock()
	defer out.mu.Unlock()
	out.onWrite = nil
	if out.overflow {
		return nil, errors.New("provider usage output exceeded its limit")
	}
	if err = errors.Join(err, outcome.Err(), ctx.Err()); err != nil {
		return bytes.Clone(out.buf.Bytes()), fmt.Errorf("read provider usage: %w", err)
	}
	if code := outcome.ExitCode(); code != 0 {
		return bytes.Clone(out.buf.Bytes()), fmt.Errorf("provider usage exited with status %d", code)
	}
	return bytes.Clone(out.buf.Bytes()), nil
}

type limitOutput struct {
	mu       sync.Mutex
	buf      bytes.Buffer
	overflow bool
	onWrite  func([]byte)
	cancel   context.CancelFunc
}

func (o *limitOutput) Write(b []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	const capacity = 64 << 10
	if len(b) > capacity-o.buf.Len() {
		o.overflow = true
		o.cancel()
	}
	if !o.overflow {
		_, _ = o.buf.Write(b)
		if o.onWrite != nil {
			o.onWrite(b)
		}
	}
	return len(b), nil
}
