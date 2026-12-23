package hub

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
)

func TestProvidersCache(t *testing.T) {
	db := openTestStore(t)
	clock := &testClock{now: time.Now().UTC()}
	var calls atomic.Int32
	h := New(Deps{Store: db, Now: clock.Now, ProviderProbes: map[string]func(context.Context) agents.Connection{"codex": func(context.Context) agents.Connection {
		calls.Add(1)
		return agents.Connection{Installed: true, Auth: agents.AuthSignedIn}
	}}})
	for _, refresh := range []bool{false, false, true} {
		r, err := h.Providers(t.Context(), refresh)
		if err != nil {
			t.Fatal(err)
		}
		if len(r.Providers) != 4 || r.Providers[0].ID != "codex" || r.Providers[1].ID != "claude" || r.Providers[2].ID != "antigravity" || r.Providers[3].ID != "fake" || !r.Providers[3].Installed || *r.Providers[3].Version != "built-in" {
			t.Fatalf("rows: %+v", r)
		}
	}
	if calls.Load() != 1 {
		t.Fatal(calls.Load())
	}
	clock.Advance(5 * time.Second)
	if _, err := h.Providers(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	clock.Advance(time.Minute)
	if _, err := h.Providers(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 3 {
		t.Fatal(calls.Load())
	}
}

func TestProvidersCanceledWaiter(t *testing.T) {
	db := openTestStore(t)
	started := make(chan struct{})
	release := make(chan struct{})
	h := New(Deps{Store: db, ProviderProbes: map[string]func(context.Context) agents.Connection{"codex": func(context.Context) agents.Connection {
		close(started)
		<-release
		return agents.Connection{Auth: agents.AuthUnknown}
	}}})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { _, err := h.Providers(ctx, false); done <- err }()
	<-started
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	close(release)
	if _, err := h.Providers(t.Context(), false); err != nil {
		t.Fatal(err)
	}
}

type observedContext struct {
	context.Context
	once    sync.Once
	waiting chan struct{}
}

func (c *observedContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waiting) })
	return c.Context.Done()
}

func TestProvidersSingleFlight(t *testing.T) {
	db := openTestStore(t)
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	h := New(Deps{Store: db, ProviderProbes: map[string]func(context.Context) agents.Connection{"codex": func(context.Context) agents.Connection {
		calls.Add(1)
		close(started)
		<-release
		return agents.Connection{Auth: agents.AuthUnknown}
	}}})
	results := make(chan error, 2)
	go func() { _, err := h.Providers(t.Context(), false); results <- err }()
	<-started
	waiter := &observedContext{Context: t.Context(), waiting: make(chan struct{})}
	go func() { _, err := h.Providers(waiter, true); results <- err }()
	<-waiter.waiting
	close(release)
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 1 {
		t.Fatal(calls.Load())
	}
}

func TestProvidersShutdown(t *testing.T) {
	db := openTestStore(t)
	ctx, cancel := context.WithCancel(t.Context())
	started := make(chan struct{})
	h := New(Deps{Store: db, ProbeContext: ctx, ProviderProbes: map[string]func(context.Context) agents.Connection{"codex": func(ctx context.Context) agents.Connection {
		close(started)
		<-ctx.Done()
		return agents.Connection{Auth: agents.AuthUnknown}
	}}})
	done := make(chan error, 1)
	go func() { _, err := h.Providers(t.Context(), false); done <- err }()
	<-started
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

type quotaStore struct {
	storage.Store
	rows []storage.ProviderQuota
	err  error
}

// ActiveProviderQuotas returns the rows that renew after now, like the store.
func (s *quotaStore) ActiveProviderQuotas(_ context.Context, now time.Time) ([]storage.ProviderQuota, error) {
	if s.err != nil {
		return nil, s.err
	}
	var active []storage.ProviderQuota
	for _, q := range s.rows {
		if q.RenewsAt.After(now) {
			active = append(active, q)
		}
	}
	return active, nil
}

func TestProvidersQuotaFresh(t *testing.T) {
	db := &quotaStore{Store: openTestStore(t)}
	now := time.Now().UTC()
	h := New(Deps{Store: db})
	db.rows = []storage.ProviderQuota{{Provider: "codex", ExhaustedAt: now, RenewsAt: now.Add(time.Hour), Reason: "provider_limit"}}
	r, err := h.Providers(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	q := r.Providers[0].Quota
	if q.State != "exhausted" || q.Reason != "provider_limit" || !q.RenewsAt.Equal(now.Add(time.Hour)) {
		t.Fatalf("%+v", q)
	}
	db.rows = nil
	r, err = h.Providers(t.Context(), false)
	if err != nil || r.Providers[0].Quota.State != "available" {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestProviderQuotaWithNamedModelsAndADefaultModelPause(t *testing.T) {
	now := time.Now().UTC()
	db := &quotaStore{Store: openTestStore(t), rows: []storage.ProviderQuota{
		{Provider: "fake", ExhaustedAt: now, RenewsAt: now.Add(time.Hour), Reason: "provider_limit"},
	}}
	h := New(Deps{Store: db, Specs: testAdapters(), Now: func() time.Time { return now }})
	cfg := strings.Replace(runConfig, `"adapter":"fake"`, twoModelRun, 1)
	publishConfig(t, h, cfg)
	for _, test := range []struct {
		scope string
		want  string
	}{{agents.QuotaModel, "exhausted"}, {agents.QuotaProvider, "exhausted"}} {
		h.markModelQuota("fake", "a", &agents.QuotaError{Scope: test.scope, ResumeAt: now.Add(time.Hour)})
		report, err := h.Providers(t.Context(), false)
		if err != nil {
			t.Fatal(err)
		}
		provider := report.Providers[3]
		if len(provider.Models) != 2 || provider.Quota.State != test.want ||
			provider.Models[0].State != "exhausted" || provider.Models[1].State != test.want {
			t.Fatalf("scope %q: provider = %+v", test.scope, provider)
		}
	}
}
