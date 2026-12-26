package agents

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/clitest"
)

func TestLimitCommandCancelsRunningProcess(t *testing.T) {
	executable := filepath.Join(t.TempDir(), "provider")
	clitest.Write(t, executable, "printf started; exec sleep 30")
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	got, err := LimitCommand(ctx, executable, "test", nil, func([]byte) { cancel() })
	if string(got) != "started" || !errors.Is(err, context.Canceled) {
		t.Fatalf("output %q, error %v", got, err)
	}
}

func TestLimitCommandBounded(t *testing.T) {
	for _, tt := range []struct {
		name, script string
		timeout      time.Duration
		cancel       bool
		wantErr      error
	}{
		{name: "overflow", script: "head -c 65537 /dev/zero"},
		{name: "nonzero", script: "exit 1"},
		{name: "timeout", script: "exec sleep 30", timeout: 100 * time.Millisecond, wantErr: context.DeadlineExceeded},
		{name: "cancel", script: "exit 1", cancel: true, wantErr: context.Canceled},
	} {
		t.Run(tt.name, func(t *testing.T) {
			executable := filepath.Join(t.TempDir(), "provider")
			clitest.Write(t, executable, tt.script)
			ctx := t.Context()
			if tt.timeout != 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, tt.timeout)
				defer cancel()
			}
			if tt.cancel {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			out, err := LimitCommand(ctx, executable, "test", nil, nil)
			if len(out) != 0 || err == nil || tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Fatalf("output length %d, error %v, want %v", len(out), err, tt.wantErr)
			}
		})
	}
}
