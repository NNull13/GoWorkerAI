package providers

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

func TestRecoverQuotaReadsOnlyWaitingProviders(t *testing.T) {
	ctx := t.Context()
	db, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	db.SetClock(clock)
	var reads int
	h := &Monitor{
		Store: db, Now: clock, ProbeContext: ctx,
		Probes: map[string]func(context.Context) agents.Connection{"codex": limitsProbe, "claude": limitsProbe},
		LimitReaders: map[string]agents.LimitReader{
			"codex": func(context.Context) (agents.Limits, error) {
				reads++
				if reads == 1 {
					return agents.Limits{}, errors.New("usage unavailable")
				}
				return agents.Limits{Windows: []agents.LimitWindow{{UsedPercent: 8}}}, nil
			},
			"claude": func(context.Context) (agents.Limits, error) {
				t.Error("read a provider with no waiting task")
				return agents.Limits{}, nil
			},
		},
	}
	check := func(wantReleased bool, wantReads int) {
		t.Helper()
		released, _, err := h.RecoverQuota(ctx, "")
		if err != nil || released != wantReleased || reads != wantReads {
			t.Fatalf("recovered = %t, reads = %d, error = %v", released, reads, err)
		}
	}
	check(false, 0)
	revision, err := db.Publish(ctx, "none", []byte("{}"), storage.DispatchLimits{MaxSlots: 1})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, project := range []string{"one", "two"} {
		_, err := db.Submit(ctx, revision.ID, storage.Request{Project: project, Workflow: "demo", Signature: strings.Repeat("a", 64)})
		if err != nil {
			t.Fatal(err)
		}
		task, err := db.Claim(ctx)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, task.ID)
		deadline := now.Add(time.Hour)
		h.MarkQuota("codex", "model", &agents.QuotaError{ResumeAt: deadline})
		if err := db.PauseTask(ctx, task.ID, task.AttemptID, deadline, "session", tasks.PauseProviderLimit, storage.QuotaNotice{Provider: "codex", Model: "model"}); err != nil {
			t.Fatal(err)
		}
	}
	now = now.Add(time.Second)
	check(false, 1)
	now = now.Add(9 * time.Minute)
	check(false, 1)
	now = now.Add(time.Minute)
	check(true, 2)
	for _, id := range ids {
		task, err := db.Get(ctx, id)
		if err != nil || task.Status != tasks.Ready || task.SessionID != "session" {
			t.Fatalf("released task = %+v, %v", task, err)
		}
	}
	quotas, err := h.QuotaWindows(ctx, now)
	if err != nil || len(quotas) != 0 {
		t.Fatalf("remaining quota windows = %v, %v", quotas, err)
	}
	now = now.Add(10 * time.Minute)
	check(false, 2)
}
