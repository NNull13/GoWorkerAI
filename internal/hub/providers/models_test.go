package providers

import (
	"context"
	"errors"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
)

func TestModelsCache(t *testing.T) {
	t.Parallel()
	now := time.Unix(1000, 0)
	var calls atomic.Int32
	monitor := Monitor{
		Now: func() time.Time { return now },
		ModelReaders: map[string]agents.ModelReader{"codex": func(context.Context) ([]agents.Model, error) {
			n := calls.Add(1)
			if n == 1 {
				return nil, agents.ErrNoModels
			}
			return []agents.Model{{ID: strconv.Itoa(int(n)), Name: "Model"}}, nil
		}},
	}
	for _, tt := range []struct {
		advance time.Duration
		refresh bool
		state   string
		id      string
	}{
		{0, false, "empty", ""},
		{modelFailureTTL - time.Second, false, "empty", ""},
		{time.Second, false, "ok", "2"},
		{modelTTL - time.Second, false, "ok", "2"},
		{time.Second, false, "ok", "3"},
		{0, true, "ok", "4"},
	} {
		now = now.Add(tt.advance)
		got, err := monitor.Models(t.Context(), "codex", tt.refresh)
		if err != nil || len(got.Providers) != 1 {
			t.Fatalf("models = %+v, %v", got, err)
		}
		row := got.Providers[0]
		if row.State != tt.state {
			t.Fatalf("state = %s, want %s", row.State, tt.state)
		}
		if tt.id == "" && len(row.Models) != 0 || tt.id != "" && (len(row.Models) != 1 || row.Models[0].ID != tt.id) {
			t.Fatalf("models = %+v, want %s", row.Models, tt.id)
		}
	}
}

func TestModelsSharesRefreshAfterCanceledCaller(t *testing.T) {
	t.Parallel()
	started := make(chan struct{})
	unblock := make(chan struct{})
	defer close(unblock)
	var calls atomic.Int32
	monitor := Monitor{
		Now: time.Now,
		ModelReaders: map[string]agents.ModelReader{"claude": func(ctx context.Context) ([]agents.Model, error) {
			if calls.Add(1) == 1 {
				close(started)
			}
			select {
			case <-unblock:
				return nil, agents.ErrNoModels
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}},
	}
	ctx, cancel := context.WithCancel(t.Context())
	firstDone := make(chan error, 1)
	go func() {
		_, err := monitor.Models(ctx, "claude", false)
		firstDone <- err
	}()
	<-started
	cancel()
	if err := <-firstDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("first read = %v, want canceled", err)
	}
	if monitor.modelReading("claude", true) != monitor.modelReading("claude", false) || calls.Load() != 1 {
		t.Fatal("refresh started a duplicate read")
	}
}
