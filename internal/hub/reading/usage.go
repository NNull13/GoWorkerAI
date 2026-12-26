package reading

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
)

const (
	defaultUsageDays = 7
	defaultWorkDays  = 30
	maxUsageDays     = 90
)

// UsageDay totals the attempts that started on one UTC day for one profile
// and provider. Token and cost sums cover only attempts that reported them;
// the unknown counts say how many attempts did not.
type UsageDay struct {
	Day                 string
	Profile             string
	Provider            string
	Attempts            int
	UnknownAttempts     int // attempts with no token usage
	UnknownCostAttempts int // attempts with no cost
	TokensIn            int64
	TokensOut           int64
	Cached              int64
	Reasoning           int64
	CostMicroUSD        int64
	Duration            time.Duration
}

// UsageReport lists attempts and their per-day totals.
type UsageReport struct {
	Days     int
	Attempts []storage.AttemptUsage
	Totals   []UsageDay
	Models   []storage.ModelUsage
}

// Usage reports attempts that started within the last days (default 7, at most 90).
func (h *Reader) Usage(ctx context.Context, days int) (UsageReport, error) {
	if days <= 0 {
		days = defaultUsageDays
	}
	days = min(days, maxUsageDays)
	since := h.Now().AddDate(0, 0, -days)
	rows, err := h.Store.UsageSince(ctx, since)
	if err != nil {
		return UsageReport{}, err
	}
	models, err := h.Store.ModelUsageSince(ctx, since)
	if err != nil {
		return UsageReport{}, err
	}
	report := UsageReport{Days: days, Attempts: rows, Totals: []UsageDay{}, Models: models}
	index := map[[3]string]int{}
	for _, row := range rows {
		key := [3]string{row.StartedAt.UTC().Format(time.DateOnly), row.Profile, row.Provider}
		i, ok := index[key]
		if !ok {
			i = len(report.Totals)
			index[key] = i
			report.Totals = append(report.Totals, UsageDay{Day: key[0], Profile: key[1], Provider: key[2]})
		}
		day := &report.Totals[i]
		day.Attempts++
		day.Duration += row.Duration
		if row.TokensIn == nil {
			day.UnknownAttempts++
		} else {
			day.TokensIn += *row.TokensIn
			day.TokensOut += deref(row.TokensOut)
			day.Cached += deref(row.Cached)
			day.Reasoning += deref(row.Reasoning)
		}
		if row.CostMicroUSD == nil {
			day.UnknownCostAttempts++
		} else {
			day.CostMicroUSD += *row.CostMicroUSD
		}
	}
	slices.SortFunc(report.Totals, func(a, b UsageDay) int {
		return cmp.Or(cmp.Compare(a.Day, b.Day), cmp.Compare(a.Profile, b.Profile), cmp.Compare(a.Provider, b.Provider))
	})
	return report, nil
}

func deref(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}
