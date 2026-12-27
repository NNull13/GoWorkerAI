package workflows

import (
	"maps"

	"github.com/NNull13/GoWorkerAI/v2/internal/triggers"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/finished"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/git"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/github"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/mail"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/schedule"
)

// Trigger is an admission rule in the active catalog.
type Trigger struct {
	Source   string
	Project  string
	Workflow string
	Cron     string
	Timezone string
	CatchUp  string
	Inputs   map[string]string
	Mapping  triggers.Mapping
	Schedule *schedule.Schedule
	GitHub   *github.Issues
	Git      *git.Source
	Mail     *mail.Mailbox
	// PullRequests is the source of a pull_request trigger, and Drafts whether drafts count.
	PullRequests *github.Pulls
	Drafts       bool
	Finished     *finished.Source
	// Sample is a representative request of a webhook trigger.
	Sample *triggers.Item
	// MailConfig is the mailbox of a mail trigger as the manifest writes it.
	MailConfig mail.Config
	// Repository and Label configure a github trigger, and Repository and Branch
	// a pull_request one.
	Repository string
	Label      string
	// Branch configures a git trigger.
	Branch string
	// After and Outcome configure a workflow trigger.
	After      string
	Outcome    string
	Conditions triggers.Conditions
	Limits     TriggerLimits
}

// TriggerLimits caps admissions per trigger. Zero leaves a limit unset.
type TriggerLimits struct {
	MaxPerHour int `json:"max_per_hour,omitempty" yaml:"max_per_hour,omitempty"`
	MaxPerDay  int `json:"max_per_day,omitempty" yaml:"max_per_day,omitempty"`
	MaxOpen    int `json:"max_open,omitempty" yaml:"max_open,omitempty"`
}

// SourceKey identifies what the trigger reads. A change of it starts the
// trigger over, because its cursor means nothing in another place.
func (t Trigger) SourceKey() string {
	switch {
	case t.Schedule != nil:
		return t.Source + "/" + t.Timezone + "/" + t.Cron
	case t.GitHub != nil:
		return t.GitHub.SourceKey()
	case t.PullRequests != nil:
		return t.PullRequests.SourceKey()
	case t.Git != nil:
		return t.Git.SourceKey()
	case t.Mail != nil:
		return t.Mail.SourceKey()
	case t.Finished != nil:
		return t.Finished.SourceKey()
	default:
		return t.Source
	}
}

// ByRequest reports whether someone sends the items of the trigger, so there is
// no source to poll.
func (t Trigger) ByRequest() bool {
	return t.Source == triggers.FireSource || t.Source == triggers.WebhookSource
}

func (t Trigger) Widens(prior Trigger) bool {
	return prior.Source != t.Source || prior.Project != t.Project || prior.Workflow != t.Workflow ||
		prior.Cron != t.Cron || prior.Repository != t.Repository || prior.Label != t.Label || prior.Branch != t.Branch || t.Drafts && !prior.Drafts || prior.After != t.After || prior.Outcome != t.Outcome || !prior.MailConfig.Equal(t.MailConfig) ||
		prior.Timezone != t.Timezone || !maps.Equal(prior.Inputs, t.Inputs) ||
		catchUpRank(t.CatchUp) > catchUpRank(prior.CatchUp) ||
		len(prior.Conditions.Rules) > 0 && !prior.Conditions.Equal(t.Conditions) ||
		limitRaised(prior.Limits.MaxPerHour, t.Limits.MaxPerHour) ||
		limitRaised(prior.Limits.MaxPerDay, t.Limits.MaxPerDay) ||
		limitRaised(prior.Limits.MaxOpen, t.Limits.MaxOpen)
}

func limitRaised(prior, next int) bool {
	return prior > 0 && (next == 0 || next > prior)
}

func catchUpRank(mode string) int {
	switch mode {
	case schedule.Once:
		return 1
	case schedule.All:
		return 2
	default:
		return 0
	}
}

// Who can reach the webhooks of a daemon. Without a reach nothing listens.
const (
	// ReachComputer accepts only what runs on the same computer.
	ReachComputer = "computer"
	// ReachNetwork accepts also the private network of the computer.
	ReachNetwork = "network"
	// ReachOutside accepts what a tunnel of the person brings from a public address.
	ReachOutside = "outside"

	// DefaultWebhookPort is the port of the webhooks when the manifest names none.
	DefaultWebhookPort = 8765
)

// Webhooks says how other programs can reach the webhook triggers.
type Webhooks struct {
	Reach string
	Port  int
	// PublicURL is the address of the tunnel, for ReachOutside.
	PublicURL string
}

// On reports whether the daemon listens for webhooks.
func (w Webhooks) On() bool { return w.Reach != "" }

// Widens reports whether w opens something that prior did not.
func (w Webhooks) Widens(prior Webhooks) bool { return w.On() && w != prior }
