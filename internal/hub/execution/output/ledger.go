package output

import (
	"cmp"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
)

// SessionRef is a provider session tagged with the profile that produced it.
// It is stored as "<profile>:<id>" for a single model and
// "<profile>/<model>:<id>" for multiple models.
type SessionRef struct{ Profile, ID string }

func (r SessionRef) String() string {
	if r.ID == "" {
		return ""
	}
	return r.Profile + ":" + r.ID
}

// ParseSession reads what SessionRef.String wrote.
func ParseSession(s string) SessionRef {
	i := strings.IndexByte(s, ':')
	// Legacy session IDs can contain colons. In a model-qualified ref the
	// slash precedes the delimiter, and a model name can contain colons.
	if i > 0 && strings.Contains(s[:i], "/") {
		i = strings.LastIndexByte(s, ':')
	}
	if i <= 0 || i == len(s)-1 {
		return SessionRef{}
	}
	return SessionRef{Profile: s[:i], ID: s[i+1:]}
}

// Revision checkpoints also bind the provider session to the seat that held it.
func RevisionSession(checkpoint, profile, seat string) string {
	ref := ParseSession(checkpoint)
	assigned, id, ok := strings.Cut(ref.ID, ":")
	if !ok || ref.Profile != profile || assigned != seat {
		return ""
	}
	return id
}

// Ledger collects pending per-step usage rows and the provider session
// an attempt can continue from. Steps run one at a time, so it needs no locking.
type Ledger struct {
	Step    *agents.Usage       // last usage reported during the running step
	Pending []storage.StepUsage // agent step usage waiting for Advance, Finish, or direct flush
	Resume  SessionRef          // session handed to the first agent step of a resumed attempt
	taken   SessionRef
	session SessionRef // latest session reported by the provider
	Profile string
	Quota   storage.QuotaNotice
	Fresh   bool
}

// observe keeps the provider session and the running step's cumulative usage.
func (l *Ledger) observe(event agents.Event) {
	switch event.Kind {
	case agents.EventSession:
		if !l.Fresh && event.SessionID != "" {
			l.session = SessionRef{l.Profile, event.SessionID}
		}
	case agents.EventUsage:
		usage := event.Usage
		l.Step = &usage
	}
}

// TakeSession returns a matching session once, retaining mismatches for later steps.
func (l *Ledger) TakeSession(key string) string {
	if l.Resume.Profile != key || l.Resume.ID == "" {
		return ""
	}
	session := l.Resume
	l.taken, l.Resume = session, SessionRef{}
	return session.ID
}

// DiscardProfileSessions forgets prior conversations when a profile switches
// models. A resume reference for a different profile remains available.
func (l *Ledger) DiscardProfileSessions(profile string) {
	for _, ref := range []*SessionRef{&l.Resume, &l.taken, &l.session} {
		if ref.Profile == profile || strings.HasPrefix(ref.Profile, profile+"/") {
			*ref = SessionRef{}
		}
	}
}

// EndStep captures one finished agent step as a StepUsage row. The adapter's
// result wins over streamed usage when it knows the numbers.
func (l *Ledger) EndStep(result agents.Result, step int, stepID, member, profile, provider, model, effort string, started time.Time, duration time.Duration) storage.StepUsage {
	usage := result.Usage
	if !usage.Known && l.Step != nil {
		usage = *l.Step
	}
	l.Step = nil
	if result.SessionID != "" && !l.Fresh {
		l.session = SessionRef{cmp.Or(l.Profile, profile), result.SessionID}
	}
	row := storage.StepUsage{
		Step: step, StepID: stepID, Member: cmp.Or(member, profile), Profile: profile, Provider: provider, Model: model, Effort: effort,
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
	l.Pending = append(l.Pending, row)
	return row
}

// DropLastPending forgets the newest usage row after the store committed it.
func (l *Ledger) DropLastPending() {
	if n := len(l.Pending); n > 0 {
		l.Pending = l.Pending[:n-1]
	}
}

// TakePendingUsage returns and clears buffered agent step usage rows.
func (l *Ledger) TakePendingUsage() []storage.StepUsage {
	if len(l.Pending) == 0 {
		return nil
	}
	rows := l.Pending
	l.Pending = nil
	return rows
}

// SessionToKeep is the provider session a paused task continues from.
func (l *Ledger) SessionToKeep() string {
	if l.session.ID != "" {
		return l.session.String()
	}
	return l.taken.String()
}
