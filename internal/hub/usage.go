package hub

import (
	"cmp"
	"context"
	"errors"
	"log"
	"slices"
	"strings"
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

// attemptLedger collects pending per-step usage rows and the provider session
// an attempt can continue from. Steps run one at a time, so it needs no locking.
type attemptLedger struct {
	step    *agents.Usage       // last usage reported during the running step
	pending []storage.StepUsage // agent step usage waiting for Advance, Finish, or direct flush
	resume  sessionRef          // session handed to the first agent step of a resumed attempt
	taken   sessionRef
	session sessionRef // latest session reported by the provider
	profile string
	quota   storage.QuotaNotice
	fresh   bool
}

// observe keeps the provider session and the running step's cumulative usage.
func (l *attemptLedger) observe(event agents.Event) {
	switch event.Kind {
	case agents.EventSession:
		if !l.fresh && event.SessionID != "" {
			l.session = sessionRef{l.profile, event.SessionID}
		}
	case agents.EventUsage:
		usage := event.Usage
		l.step = &usage
	}
}

// takeSession returns a matching session once, retaining mismatches for later steps.
func (l *attemptLedger) takeSession(key string) string {
	if l.resume.profile != key || l.resume.id == "" {
		return ""
	}
	session := l.resume
	l.taken, l.resume = session, sessionRef{}
	return session.id
}

// discardProfileSessions forgets prior conversations when a profile switches
// models. A resume reference for a different profile remains available.
func (l *attemptLedger) discardProfileSessions(profile string) {
	for _, ref := range []*sessionRef{&l.resume, &l.taken, &l.session} {
		if ref.profile == profile || strings.HasPrefix(ref.profile, profile+"/") {
			*ref = sessionRef{}
		}
	}
}

// endStep captures one finished agent step as a StepUsage row. The adapter's
// result wins over streamed usage when it knows the numbers.
func (l *attemptLedger) endStep(result agents.Result, step int, stepID, member, profile, provider, model string, started time.Time, duration time.Duration) storage.StepUsage {
	usage := result.Usage
	if !usage.Known && l.step != nil {
		usage = *l.step
	}
	l.step = nil
	if result.SessionID != "" && !l.fresh {
		l.session = sessionRef{cmp.Or(l.profile, profile), result.SessionID}
	}
	row := storage.StepUsage{
		Step: step, StepID: stepID, Member: cmp.Or(member, profile), Profile: profile, Provider: provider, Model: model,
		StartedAt: started, Duration: duration,
	}
	if usage.Known {
		tokensIn, tokensOut, cached, reasoning := usage.TokensIn, usage.TokensOut, usage.Cached, usage.Reasoning
		row.TokensIn, row.TokensOut, row.Reasoning = &tokensIn, &tokensOut, &reasoning
		if !usage.CacheUnknown {
			row.Cached = &cached
		}
		if usage.Cost.Known {
			cost := usage.Cost.MicroUSD
			row.CostMicroUSD = &cost
		}
	}
	l.pending = append(l.pending, row)
	return row
}

// dropLastPending forgets the newest usage row after the store committed it.
func (l *attemptLedger) dropLastPending() {
	if n := len(l.pending); n > 0 {
		l.pending = l.pending[:n-1]
	}
}

// takePendingUsage returns and clears buffered agent step usage rows.
func (l *attemptLedger) takePendingUsage() []storage.StepUsage {
	if len(l.pending) == 0 {
		return nil
	}
	rows := l.pending
	l.pending = nil
	return rows
}

// sessionToKeep is the provider session a paused task continues from.
func (l *attemptLedger) sessionToKeep() string {
	if l.session.id != "" {
		return l.session.String()
	}
	return l.taken.String()
}

func (h *Hub) recordPendingUsage(task tasks.Task, ledger *attemptLedger) {
	rows := ledger.takePendingUsage()
	if len(rows) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, row := range rows {
		if err := h.db.RecordStepUsage(ctx, task.ID, task.AttemptID, row); err != nil {
			log.Printf("record step usage for task %s step %s: %v", task.ID, row.StepID, err)
		}
	}
}

// pauseQuota holds the task until the provider limit lifts. It reports false
// if the pause could not be stored, so the caller can fail the task instead.
func (h *Hub) pauseQuota(task tasks.Task, ledger *attemptLedger, cause error) bool {
	resumeAt := h.now().Add(defaultQuotaPause)
	reason := "retry_window"
	stored := cause.Error()
	var quota *agents.QuotaError
	switch {
	case errors.Is(cause, agents.ErrLoginRequired):
		// Only the operator can fix a login, so the pause has no resume time.
		resumeAt, reason, stored = time.Time{}, tasks.ReasonLoginRequired, tasks.ReasonLoginRequired
	case errors.As(cause, &quota) && !quota.ResumeAt.IsZero():
		resumeAt = quota.ResumeAt
		reason = "provider_limit"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	notice := ledger.quota
	if notice.Reason == "" {
		notice.Reason = reason
	}
	session := ledger.sessionToKeep()
	if len(notice.Exhausted) > 0 && session == "" {
		session = ledger.resume.String()
	}
	if err := h.db.PauseQuota(ctx, task.ID, task.AttemptID, resumeAt, session, stored, notice); err != nil {
		log.Printf("pause task %s for usage limit: %v", task.ID, err)
		return false
	}
	return true
}

// resumeLoginPaused queues the tasks that wait for a provider login. The
// operator runs it with goworker resume after logging in; a task that fails
// again for the same reason pauses again.
func (h *Hub) resumeLoginPaused(ctx context.Context) error {
	waiting, err := h.db.LoginPaused(ctx)
	if err != nil {
		return err
	}
	for _, task := range waiting {
		if err := h.resumePaused(ctx, task); err != nil {
			log.Printf("resume task %s after login: %v", task.ID, err)
		}
	}
	return nil
}

// resumeQuota queues paused tasks whose limit has lifted. A task whose
// authority changed while it waited ends failed instead of running with
// permissions nobody reviewed.
func (h *Hub) resumeQuota(ctx context.Context) {
	due, err := h.db.DuePaused(ctx, h.now())
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("list paused tasks: %v", err)
		}
		return
	}
	for _, task := range due {
		if err := h.resumePaused(ctx, task); err != nil && ctx.Err() == nil {
			log.Printf("resume task %s: %v", task.ID, err)
		}
	}
}

func (h *Hub) resumePaused(ctx context.Context, task tasks.Task) error {
	// Hold the policy lock so a publication cannot slip between check and decision.
	h.policy.Lock()
	defer h.policy.Unlock()
	revision, err := h.db.Revision(ctx, task.Revision)
	if err != nil {
		return err
	}
	cfg, err := h.catalog(revision)
	if err != nil {
		return err
	}
	pinned, _ := workflows.Authority(cfg, task.Project, task.Workflow)
	ok, err := h.policyMatches(ctx, task, pinned)
	if err != nil {
		return err
	}
	if !ok {
		err = h.db.FailPaused(ctx, task.ID, ReasonPolicyChanged)
	} else {
		err = h.db.ReadyQuota(ctx, task.ID)
	}
	if err == nil {
		h.notify.signal()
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

// Usage reports attempts that started within the last days (default 7, at most 90).
func (h *Hub) Usage(ctx context.Context, days int) (UsageReport, error) {
	if days <= 0 {
		days = defaultUsageDays
	}
	days = min(days, maxUsageDays)
	rows, err := h.db.UsageSince(ctx, h.now().AddDate(0, 0, -days))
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
