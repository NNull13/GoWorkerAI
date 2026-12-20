package hub

import (
	"cmp"
	"context"
	"errors"
	"log"
	"slices"
	"time"

	"github.com/NNull13/GoWorkerAI/internal/agents"
	"github.com/NNull13/GoWorkerAI/internal/storage"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
	"github.com/NNull13/GoWorkerAI/internal/workflows"
)

const (
	// defaultQuotaPause applies when the provider does not say when its limit lifts.
	defaultQuotaPause = 15 * time.Minute
	// ReasonPolicyChanged ends a paused task whose authority changed before it could resume.
	ReasonPolicyChanged = "policy_changed"

	defaultUsageDays = 7
	maxUsageDays     = 90
)

// attemptLedger collects what one attempt consumed and the provider session
// it can continue from. Steps run one at a time, so it needs no locking.
type attemptLedger struct {
	started  time.Time
	profile  string
	provider string
	total    agents.Usage
	step     *agents.Usage // last usage reported during the running step
	resume   string        // session handed to the first agent step of a resumed attempt
	taken    string
	session  string // latest session reported by the provider
}

// observe keeps the provider session and the running step's cumulative usage.
func (l *attemptLedger) observe(event agents.Event) {
	switch event.Kind {
	case agents.EventSession:
		l.session = event.SessionID
	case agents.EventUsage:
		usage := event.Usage
		l.step = &usage
	}
}

// takeSession returns the session to continue, once.
func (l *attemptLedger) takeSession() string {
	session := l.resume
	if session != "" {
		l.taken, l.resume = session, ""
	}
	return session
}

// endStep folds the finished step into the attempt total. The adapter's result
// wins over streamed usage when it knows the numbers.
func (l *attemptLedger) endStep(result agents.Result, profile, provider string) {
	usage := result.Usage
	if !usage.Known && l.step != nil {
		usage = *l.step
	}
	l.step = nil
	if result.SessionID != "" {
		l.session = result.SessionID
	}
	l.profile, l.provider = profile, provider
	if !usage.Known {
		return
	}
	l.total.Known = true
	l.total.TokensIn += usage.TokensIn
	l.total.TokensOut += usage.TokensOut
	l.total.Cached += usage.Cached
	l.total.Reasoning += usage.Reasoning
	if usage.Cost.Known {
		l.total.Cost.Known = true
		l.total.Cost.MicroUSD += usage.Cost.MicroUSD
	}
}

// sessionToKeep is the provider session a paused task continues from.
func (l *attemptLedger) sessionToKeep() string { return cmp.Or(l.session, l.taken) }

func (s *Hub) recordUsage(task tasks.Task, ledger *attemptLedger) {
	row := storage.AttemptUsage{
		TaskID: task.ID, Profile: ledger.profile, Provider: ledger.provider,
		StartedAt: ledger.started, Duration: s.now().Sub(ledger.started),
	}
	if u := ledger.total; u.Known {
		row.TokensIn, row.TokensOut, row.Cached, row.Reasoning = &u.TokensIn, &u.TokensOut, &u.Cached, &u.Reasoning
		if u.Cost.Known {
			row.CostMicroUSD = &u.Cost.MicroUSD
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.db.RecordUsage(ctx, task.ID, task.AttemptID, row); err != nil {
		log.Printf("record usage for task %s: %v", task.ID, err)
	}
}

// pauseQuota holds the task until the provider limit lifts. It reports false
// if the pause could not be stored, so the caller can fail the task instead.
func (s *Hub) pauseQuota(task tasks.Task, ledger *attemptLedger, cause error) bool {
	resumeAt := s.now().Add(defaultQuotaPause)
	var quota *agents.QuotaError
	if errors.As(cause, &quota) && !quota.ResumeAt.IsZero() {
		resumeAt = quota.ResumeAt
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.db.PauseQuota(ctx, task.ID, task.AttemptID, resumeAt, ledger.sessionToKeep(), cause.Error()); err != nil {
		log.Printf("pause task %s for usage limit: %v", task.ID, err)
		return false
	}
	return true
}

// resumeQuota queues paused tasks whose limit has lifted. A task whose
// authority changed while it waited ends failed instead of running with
// permissions nobody reviewed.
func (s *Hub) resumeQuota(ctx context.Context) {
	due, err := s.db.DuePaused(ctx, s.now())
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("list paused tasks: %v", err)
		}
		return
	}
	for _, task := range due {
		if err := s.resumePaused(ctx, task); err != nil && ctx.Err() == nil {
			log.Printf("resume task %s: %v", task.ID, err)
		}
	}
}

func (s *Hub) resumePaused(ctx context.Context, task tasks.Task) error {
	// Hold the policy lock so a publication cannot slip between check and decision.
	s.policy.Lock()
	defer s.policy.Unlock()
	revision, err := s.db.Revision(ctx, task.Revision)
	if err != nil {
		return err
	}
	cfg, err := s.catalog(revision)
	if err != nil {
		return err
	}
	pinned, _ := workflows.Authority(cfg, task.Project, task.Workflow)
	ok, err := s.policyMatches(ctx, task, pinned)
	if err != nil {
		return err
	}
	if !ok {
		err = s.db.FailPaused(ctx, task.ID, ReasonPolicyChanged)
	} else {
		err = s.db.Requeue(ctx, task.ID)
	}
	if err == nil {
		s.notify.signal()
	}
	return err
}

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
}

// Usage reports attempts that started in the last days days (default 7, at most 90).
func (s *Hub) Usage(ctx context.Context, days int) (UsageReport, error) {
	if days <= 0 {
		days = defaultUsageDays
	}
	days = min(days, maxUsageDays)
	rows, err := s.db.UsageSince(ctx, s.now().AddDate(0, 0, -days))
	if err != nil {
		return UsageReport{}, err
	}
	report := UsageReport{Days: days, Attempts: rows, Totals: []UsageDay{}}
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
