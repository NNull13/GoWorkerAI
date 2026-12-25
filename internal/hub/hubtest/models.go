package hubtest

import (
	"context"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
)

type QuotaStore struct {
	storage.Store
	Rows []storage.ProviderQuota
	Err  error
}

// ActiveProviderQuotas returns the rows that renew after now, like the store.
func (s *QuotaStore) ActiveProviderQuotas(_ context.Context, now time.Time) ([]storage.ProviderQuota, error) {
	if s.Err != nil {
		return nil, s.Err
	}
	var active []storage.ProviderQuota
	for _, q := range s.Rows {
		if q.RenewsAt.After(now) {
			active = append(active, q)
		}
	}
	return active, nil
}

const TwoModelRun = `"adapter":"fake","models":["a","b"],"access":"edit"`
