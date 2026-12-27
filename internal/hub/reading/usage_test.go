package reading

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
)

type usageStore struct {
	storage.Store
	attemptSince, modelSince time.Time
}

func (s *usageStore) UsageSince(_ context.Context, since time.Time) ([]storage.AttemptUsage, error) {
	s.attemptSince = since
	return []storage.AttemptUsage{}, nil
}

func (s *usageStore) ModelUsageSince(ctx context.Context, since time.Time) ([]storage.ModelUsage, error) {
	s.modelSince = since
	return []storage.ModelUsage{{Model: "model", Attempts: 1}}, ctx.Err()
}

func TestUsageSharesDayLimitWithModels(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		days int
		want int
	}{
		{name: "default", days: 0, want: 7},
		{name: "today", days: 1, want: 1},
		{name: "capped", days: 120, want: 90},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			now := time.Date(2026, 12, 20, 9, 30, 0, 0, time.UTC)
			store := &usageStore{}
			reader := &Reader{Store: store, Now: func() time.Time { return now }}
			wantSince := now.AddDate(0, 0, -tt.want)
			report, err := reader.Usage(t.Context(), tt.days)
			if err != nil || report.Days != tt.want || len(report.Models) != 1 {
				t.Fatalf("usage = %+v, %v", report, err)
			}
			if !store.attemptSince.Equal(wantSince) || !store.modelSince.Equal(wantSince) {
				t.Errorf("cutoffs = %v and %v, want %v", store.attemptSince, store.modelSince, wantSince)
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			report, err = reader.Usage(ctx, tt.days)
			if !errors.Is(err, context.Canceled) || report.Days != 0 || report.Models != nil {
				t.Errorf("cancelled model read returned partial data: %+v, %v", report, err)
			}
		})
	}
}
