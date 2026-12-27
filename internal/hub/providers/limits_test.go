package providers

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
)

func limitsProbe(context.Context) agents.Connection {
	return agents.Connection{Installed: true, Auth: agents.AuthSignedIn}
}

func limitsRows(t *testing.T, h *Monitor, refresh bool) []client.ProviderLimits {
	t.Helper()
	report, err := h.Limits(t.Context(), refresh)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Providers) != 3 {
		t.Fatalf("providers = %+v", report.Providers)
	}
	return report.Providers
}

func currentLimitsFlight(h *Monitor) chan struct{} {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.limits.flight
}

func waitLimits(t *testing.T, h *Monitor) {
	t.Helper()
	flight := currentLimitsFlight(h)
	if flight == nil {
		return
	}
	select {
	case <-flight:
	case <-time.After(3 * time.Second):
		t.Fatal("limits flight did not finish")
	}
}

func TestLimitsCacheRecovery(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	var age atomic.Int64
	var calls atomic.Int32
	release := make(chan struct{})
	h := &Monitor{
		Now:          func() time.Time { return base.Add(time.Duration(age.Load())) },
		ProbeContext: t.Context(),
		Probes: map[string]func(context.Context) agents.Connection{
			"codex": limitsProbe,
			"claude": func(context.Context) agents.Connection {
				return agents.Connection{Installed: true, Auth: agents.AuthSignedOut}
			},
		},
		LimitReaders: map[string]agents.LimitReader{
			"codex": func(ctx context.Context) (agents.Limits, error) {
				switch calls.Add(1) {
				case 1:
					return agents.Limits{Plan: "plus", Windows: []agents.LimitWindow{
						{Minutes: 300, UsedPercent: 100.4, ResetsAt: base.Add(30 * time.Second)},
						{Minutes: 10080, UsedPercent: 31.26},
						{Group: "other", UsedPercent: -5},
					}}, nil
				case 2:
					select {
					case <-ctx.Done():
					case <-release:
					}
					return agents.Limits{}, errors.New("private error")
				default:
					return agents.Limits{Windows: []agents.LimitWindow{{Minutes: 10080, UsedPercent: 12}}}, nil
				}
			},
			"claude": func(context.Context) (agents.Limits, error) {
				t.Error("signed-out provider was asked for usage")
				return agents.Limits{}, nil
			},
		},
	}
	if calls.Load() != 0 {
		t.Fatal("limits read before any request")
	}
	first := limitsRows(t, h, false)
	if first[0].ID != "codex" || first[0].State != "ok" || first[0].Plan != "plus" ||
		first[1].ID != "claude" || first[1].State != "signed_out" || len(first[1].Windows) != 0 ||
		first[2].ID != "antigravity" || first[2].State != "not_installed" || len(first[2].Windows) != 0 {
		t.Fatalf("providers = %+v", first)
	}
	windows := first[0].Windows
	if len(windows) != 3 || windows[0].UsedPercent != 100 || windows[1].UsedPercent != 31.3 || windows[2].UsedPercent != 0 {
		t.Fatalf("windows = %+v", windows)
	}
	age.Store(int64(29 * time.Second))
	limitsRows(t, h, true)
	if currentLimitsFlight(h) != nil || calls.Load() != 1 {
		t.Fatal("manual refresh bypassed cooldown")
	}
	age.Store(int64(30 * time.Second))
	stale := limitsRows(t, h, true)[0]
	if stale.State != "ok" || len(stale.Windows) != 2 {
		t.Fatalf("stale reading = %+v", stale)
	}
	close(release)
	waitLimits(t, h)
	failed := limitsRows(t, h, false)[0]
	if failed.State != "unreadable" || failed.Plan != "plus" || len(failed.Windows) != 2 || !failed.ReadAt.Equal(*first[0].ReadAt) {
		t.Fatalf("failed reading = %+v", failed)
	}
	age.Store(int64(59 * time.Second))
	limitsRows(t, h, false)
	if currentLimitsFlight(h) != nil || calls.Load() != 2 {
		t.Fatal("failed read retried before cooldown")
	}
	age.Store(int64(60 * time.Second))
	limitsRows(t, h, false)
	waitLimits(t, h)
	recovered := limitsRows(t, h, false)[0]
	if recovered.State != "ok" || len(recovered.Windows) != 1 || recovered.Windows[0].UsedPercent != 12 ||
		!recovered.ReadAt.Equal(base.Add(time.Minute)) {
		t.Fatalf("recovered reading = %+v", recovered)
	}
	age.Store(int64(time.Minute + 5*time.Minute - time.Second))
	limitsRows(t, h, false)
	// The other providers were read earlier, so their readings can be due here.
	waitLimits(t, h)
	if calls.Load() != 3 {
		t.Fatal("good reading expired too soon")
	}
	age.Store(int64(6 * time.Minute))
	limitsRows(t, h, false)
	waitLimits(t, h)
	if calls.Load() != 4 {
		t.Fatal("good reading did not expire")
	}
	h.MarkQuota("codex", "model", errors.New("rate limited"))
	limitsRows(t, h, false)
	waitLimits(t, h)
	if calls.Load() != 5 {
		t.Fatal("provider was not read again after quota refusal")
	}
}

func TestLimitsFirstFlightAndCanceledCaller(t *testing.T) {
	t.Parallel()
	started := make(chan string, 2)
	release := make(chan struct{})
	var calls atomic.Int32
	h := &Monitor{
		Now:          time.Now,
		ProbeContext: t.Context(),
		Probes:       map[string]func(context.Context) agents.Connection{"codex": limitsProbe, "antigravity": limitsProbe},
		LimitReaders: make(map[string]agents.LimitReader),
	}
	for _, id := range []string{"codex", "antigravity"} {
		h.LimitReaders[id] = func(ctx context.Context) (agents.Limits, error) {
			calls.Add(1)
			select {
			case started <- id:
			case <-ctx.Done():
				return agents.Limits{}, ctx.Err()
			}
			select {
			case <-release:
				return agents.Limits{}, nil
			case <-ctx.Done():
				return agents.Limits{}, ctx.Err()
			}
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	canceled := make(chan error, 1)
	go func() { _, err := h.Limits(ctx, false); canceled <- err }()
	for range 2 {
		select {
		case <-started:
		case <-time.After(3 * time.Second):
			t.Fatal("providers did not start in parallel")
		}
	}
	next := make(chan error, 2)
	for _, refresh := range []bool{false, true} {
		go func() { _, err := h.Limits(t.Context(), refresh); next <- err }()
	}
	cancel()
	if err := <-canceled; !errors.Is(err, context.Canceled) {
		t.Fatalf("first request error = %v", err)
	}
	close(release)
	for range 2 {
		if err := <-next; err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 2 {
		t.Fatalf("readers called %d times", calls.Load())
	}
}

func TestLimitsRefusalDuringFlight(t *testing.T) {
	t.Parallel()
	started, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	h := &Monitor{
		Now:          time.Now,
		ProbeContext: t.Context(),
		Probes:       map[string]func(context.Context) agents.Connection{"codex": limitsProbe},
		LimitReaders: map[string]agents.LimitReader{"codex": func(ctx context.Context) (agents.Limits, error) {
			if calls.Add(1) == 1 {
				close(started)
				select {
				case <-ctx.Done():
					return agents.Limits{}, ctx.Err()
				case <-release:
				}
			}
			return agents.Limits{}, nil
		}},
	}
	first := make(chan client.LimitsReport, 1)
	go func() { report, _ := h.Limits(t.Context(), false); first <- report }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("reader did not start")
	}
	h.MarkQuota("codex", "", errors.New("rate limited"))
	close(release)
	if got := <-first; len(got.Providers) != 3 || got.Providers[0].ReadAt != nil {
		t.Fatalf("published a reading that started before the refusal: %+v", got)
	}
	limitsRows(t, h, false)
	waitLimits(t, h)
	if got := limitsRows(t, h, false)[0]; got.State != "ok" || calls.Load() != 2 {
		t.Fatalf("after refresh: %+v (%d calls)", got, calls.Load())
	}
}

func TestLimitsDaemonShutdown(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started, stopped := make(chan struct{}), make(chan struct{})
	h := &Monitor{
		Now:          time.Now,
		ProbeContext: ctx,
		Probes:       map[string]func(context.Context) agents.Connection{"codex": limitsProbe},
		LimitReaders: map[string]agents.LimitReader{"codex": func(ctx context.Context) (agents.Limits, error) {
			close(started)
			<-ctx.Done()
			close(stopped)
			return agents.Limits{}, ctx.Err()
		}},
	}
	first := make(chan client.LimitsReport, 1)
	go func() { report, _ := h.Limits(t.Context(), false); first <- report }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("reader did not start")
	}
	cancel()
	select {
	case got := <-first:
		if len(got.Providers) != 3 || got.Providers[0].State != "unreadable" || got.Providers[0].ReadAt != nil {
			t.Fatalf("limits during shutdown = %+v", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("limits request did not finish")
	}
	select {
	case <-stopped:
	case <-time.After(3 * time.Second):
		t.Fatal("daemon shutdown did not cancel reader")
	}
}

func TestLimitsUnsafeClaudeStaysDisabled(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	base := time.Now()
	var age atomic.Int64
	h := &Monitor{
		Now:    func() time.Time { return base.Add(time.Duration(age.Load())) },
		Probes: map[string]func(context.Context) agents.Connection{"claude": limitsProbe},
		LimitReaders: map[string]agents.LimitReader{"claude": func(context.Context) (agents.Limits, error) {
			calls.Add(1)
			return agents.Limits{}, agents.ErrUnsafeLimits
		}},
	}
	for range 2 {
		got := limitsRows(t, h, true)[1]
		if got.State != "unsupported" || got.ReadAt != nil || len(got.Windows) != 0 {
			t.Fatalf("claude = %+v", got)
		}
		age.Add(int64(time.Hour))
		h.MarkQuota("claude", "", errors.New("rate limited"))
		waitLimits(t, h)
	}
	if calls.Load() != 1 {
		t.Fatalf("claude called %d times", calls.Load())
	}
}

func TestQuotaReadingRequiresFreshUsageInEveryGroup(t *testing.T) {
	for _, tt := range []struct {
		name    string
		windows []agents.LimitWindow
		err     error
		old     bool
		room    bool
	}{
		{name: "empty"},
		{name: "unreadable", err: errors.New("unreadable")},
		{name: "unsupported", err: agents.ErrLimitsUnsupported},
		{name: "old", windows: []agents.LimitWindow{{UsedPercent: 8}}, old: true},
		{name: "full", windows: []agents.LimitWindow{{UsedPercent: 100}}},
		{name: "one group full", windows: []agents.LimitWindow{{Group: "a", UsedPercent: 8}, {Group: "b", UsedPercent: 100}}},
		{name: "every group has room", windows: []agents.LimitWindow{{Group: "a", UsedPercent: 8}, {Group: "b", UsedPercent: 99.99}}, room: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
			refusedAt := now.Add(-time.Second)
			if tt.old {
				refusedAt = now
			}
			h := &Monitor{
				Now: func() time.Time { return now }, ProbeContext: t.Context(),
				Probes: map[string]func(context.Context) agents.Connection{"antigravity": limitsProbe},
				LimitReaders: map[string]agents.LimitReader{
					"antigravity": func(context.Context) (agents.Limits, error) {
						return agents.Limits{Windows: tt.windows}, tt.err
					},
				},
			}
			reading, room, err := h.quotaReading(t.Context(), "antigravity", refusedAt, false)
			got := room && reading.ReadAt.After(refusedAt)
			if err != nil || got != tt.room {
				t.Fatalf("reading = %+v, room = %t, error = %v", reading, got, err)
			}
		})
	}
}

func TestQuotaReadingHonorsCancellation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	h := &Monitor{}
	if _, _, err := h.quotaReading(ctx, "codex", time.Time{}, false); !errors.Is(err, context.Canceled) {
		t.Fatalf("quota reading error = %v", err)
	}
}
