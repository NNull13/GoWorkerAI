package hub

import (
	"cmp"
	"context"
	"errors"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

const (
	// defaultQuotaPause applies when the provider does not say when its limit lifts.
	defaultQuotaPause = 15 * time.Minute

	defaultUsageDays = 7
	defaultWorkDays  = 30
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

// authorityError stops a task before a step whose authority in the active
// revision differs from the task's own revision.
type authorityError struct{ step string }

func (e *authorityError) Error() string {
	return "step " + e.step + " runs with different authority in the active configuration; repin the task to continue"
}

// pauseTask pauses the task until the provider limit lifts, or until the
// operator logs in, repins it or chooses a path. It reports false if the pause
// could not be stored, so the caller can fail the task instead.
func (h *Hub) pauseTask(task tasks.Task, ledger *attemptLedger, cause error) bool {
	resumeAt, reason := h.now().Add(defaultQuotaPause), tasks.PauseRetryWindow
	notice := ledger.quota
	var quota *agents.QuotaError
	var spent *budgetError
	switch {
	case errors.As(cause, &spent):
		resumeAt, reason, notice = spent.resumeAt, tasks.PauseBudget, storage.QuotaNotice{}
	case errors.As(cause, new(*authorityError)):
		resumeAt, reason, notice = time.Time{}, tasks.PauseConfigChanged, storage.QuotaNotice{}
	case errors.Is(cause, agents.ErrLoginRequired):
		resumeAt, reason = time.Time{}, tasks.PauseLoginRequired
	case errors.As(cause, &quota) && quota.ResumeAt.After(h.now()):
		resumeAt, reason = quota.ResumeAt, tasks.PauseProviderLimit
	}
	if notice.Reason == "" {
		notice.Reason = reason
	}
	var open *decisionError
	choosing := errors.As(cause, &open)
	if choosing {
		resumeAt, reason, notice = time.Time{}, tasks.PauseDecisionNeeded, storage.QuotaNotice{}
	}
	session := ledger.sessionToKeep()
	// A pause that waits for the operator, or for every model, keeps the
	// session the attempt was given even if no step used it yet.
	if (resumeAt.IsZero() || spent != nil || len(notice.Exhausted) > 0) && session == "" {
		session = ledger.resume.String()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// The event explains the pause, so it is there when the pause shows.
	if spent != nil {
		if err := h.db.RecordTaskEvent(ctx, task.ID, tasks.Event{Kind: tasks.BudgetExhausted, Step: spent.step, Data: spent.data()}); err != nil {
			log.Printf("record spent budget of task %s: %v", task.ID, err)
		}
	}
	pause := func() error {
		if choosing {
			return h.db.PauseDecision(ctx, task.ID, task.AttemptID, session, open.question)
		}
		return h.db.PauseTask(ctx, task.ID, task.AttemptID, resumeAt, session, reason, notice)
	}
	if err := pause(); err != nil {
		log.Printf("pause task %s (%s): %v", task.ID, reason, err)
		return false
	}
	log.Printf("task %s paused (%s): %v", task.ID, reason, cause)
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
		if err := h.db.ReadyPaused(ctx, task.ID); err != nil {
			log.Printf("resume task %s after login: %v", task.ID, err)
		}
	}
	h.notify.signal()
	return nil
}

// resumeQuota queues paused tasks whose resume time has come. Only a provider
// limit, a retry window or a spent budget has one. The executor checks each step's authority
// before it runs, so a task whose authority changed while it waited pauses
// again for a repin instead of running with permissions nobody reviewed.
func (h *Hub) resumeQuota(ctx context.Context) {
	due, err := h.db.DuePaused(ctx, h.now())
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("list paused tasks: %v", err)
		}
		return
	}
	for _, task := range due {
		if err := h.db.ReadyPaused(ctx, task.ID); err != nil {
			if ctx.Err() == nil {
				log.Printf("resume task %s: %v", task.ID, err)
			}
			continue
		}
		h.notify.signal()
	}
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
